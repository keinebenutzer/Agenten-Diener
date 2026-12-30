package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/store"
	"agenten-diener/internal/supervisor"
	"agenten-diener/internal/ulid"
	"agenten-diener/internal/worker"
)

// fakeBackend ist ein Supervisor-Stub, der Cancel-Aufrufe zaehlt und Wait
// bis zum Cancel blockiert — damit der Cancel-Test einen echten
// "laufenden" Job hat.
type fakeBackend struct {
	mu          sync.Mutex
	startCalls  int
	cancelCalls int
	released    chan struct{}
	closeOnce   sync.Once
}

func (f *fakeBackend) Name() string { return "fake" }

func (f *fakeBackend) Available() (bool, string) { return true, "" }

func (f *fakeBackend) Start(id string, spec supervisor.ExecSpec) (*supervisor.Handle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	return &supervisor.Handle{ExecID: id, Backend: "fake", PGID: 999}, nil
}

func (f *fakeBackend) Wait(h *supervisor.Handle) (int, error) {
	<-f.released
	return 137, nil
}

func (f *fakeBackend) Cancel(h *supervisor.Handle) supervisor.CleanupStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelCalls++
	f.closeOnce.Do(func() { close(f.released) })
	return supervisor.Unverified
}

func (f *fakeBackend) Cleanup(h *supervisor.Handle) supervisor.CleanupStatus {
	return supervisor.Unverified
}

func (f *fakeBackend) cancels() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancelCalls
}

// sha256hex ist der SHA-256-Hex, mit dem auth.Middleware Token gegen
// agents.token_hash vergleicht.
func sha256hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type testEnv struct {
	st      *store.Store
	reg     *registry.Registry
	w       *worker.Worker
	a       *API
	sup     *fakeBackend
	j       *journal.Journal
	base    string
	handler http.Handler
}

// newTestEnv baut Store, Registry (eine Test-Faehigkeit), Worker mit
// Fake-Supervisor und API in einem Temp-Verzeichnis. Es gibt drei Agenten:
// agent-1/token-1, agent-2/token-2 (mit Pubkey) und agent-inaktiv.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	base := t.TempDir()

	st, err := store.Open(filepath.Join(base, "diener.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	agents := []struct {
		id     string
		token  string
		active bool
	}{
		{"agent-1", "token-1", true},
		{"agent-2", "token-2", true},
		{"agent-inaktiv", "token-inaktiv", false},
	}
	for _, a := range agents {
		if err := st.AddAgent(&store.Agent{
			AgentID:   a.id,
			AgentType: "test",
			TokenHash: sha256hex(a.token),
			Active:    a.active,
		}); err != nil {
			t.Fatalf("AddAgent %s: %v", a.id, err)
		}
	}
	pubkey := strings.Repeat("ab", 32)
	if err := st.SetAgentPubkey("agent-2", pubkey); err != nil {
		t.Fatalf("SetAgentPubkey: %v", err)
	}

	// Test-Faehigkeit: Validate verlangt ein cmd-Feld; Handle startet
	// ueber den Supervisor und wartet — im Cancel-Test bis zum Kill.
	reg := registry.New()
	if err := reg.Register(&registry.Capability{
		Name:       "testcap",
		SchemaJSON: `{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}`,
		Validate: func(raw json.RawMessage) error {
			var p struct {
				Cmd string `json:"cmd"`
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&p); err != nil {
				return fmt.Errorf("payload ungueltig: %w", err)
			}
			if p.Cmd == "" {
				return errors.New("cmd ist leer")
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			h, err := run.Sup.Start("exec-test", supervisor.ExecSpec{Argv: []string{"true"}})
			if err != nil {
				return nil, fmt.Errorf("Start: %w", err)
			}
			code, err := run.Sup.Wait(h)
			if err != nil {
				return nil, fmt.Errorf("Wait: %w", err)
			}
			return &registry.Result{ExitCode: code, Cleanup: run.Sup.Cleanup(h), LogPath: "test.log"}, nil
		},
	}); err != nil {
		t.Fatalf("Register testcap: %v", err)
	}

	sup := &fakeBackend{released: make(chan struct{})}
	j := journal.New(filepath.Join(base, "journal.jsonl"))
	w := worker.New(st, reg, sup, j, registry.RunCtx{Home: base, AllowedRoots: []string{base}, LogDir: filepath.Join(base, "logs")}, 1)
	a := New(st, reg, w, j, "test-version", "fake", "fake backend fur api-tests")

	return &testEnv{st: st, reg: reg, w: w, a: a, sup: sup, j: j, base: base, handler: a.Handler()}
}

// doReq schickt eine JSON-Anfrage an die API; token leer => ohne Header.
func doReq(t *testing.T, env *testEnv, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body == nil {
		rdr = bytes.NewReader(nil)
	} else {
		switch b := body.(type) {
		case string:
			rdr = bytes.NewReader([]byte(b))
		default:
			out, err := json.Marshal(b)
			if err != nil {
				t.Fatalf("body serialisieren: %v", err)
			}
			rdr = bytes.NewReader(out)
		}
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Diener-Token", token)
	}
	rr := httptest.NewRecorder()
	env.handler.ServeHTTP(rr, req)
	return rr
}

// postJob reicht einen gueltigen Job ein und liefert die job_id zurueck.
func postJob(t *testing.T, env *testEnv, token string, body map[string]any) (int, string) {
	t.Helper()
	rr := doReq(t, env, http.MethodPost, "/api/v1/jobs", token, body)
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("Antwort ist kein JSON (%d): %s", rr.Code, rr.Body.String())
	}
	id, _ := out["job_id"].(string)
	return rr.Code, id
}

func decodeJSON(t *testing.T, rr *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rr.Body.Bytes(), v); err != nil {
		t.Fatalf("Antwort kein JSON (%d): %s", rr.Code, rr.Body.String())
	}
}

func waitFor(t *testing.T, why string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("Bedingung nicht erfuel lt: %s", why)
}

// TestAuthRequired: alle /api/v1-Routen brauchen ein Token (401 ohne,
// 401 mit unbekanntem oder inaktivem Token); /health ist frei und zeigt
// Version, Uptime, Backend und backend_reason.
func TestAuthRequired(t *testing.T) {
	env := newTestEnv(t)

	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/capabilities"},
		{http.MethodGet, "/api/v1/agents"},
		{http.MethodGet, "/api/v1/jobs"},
		{http.MethodGet, "/api/v1/jobs/01GEHTNICHVORHAN"},
		{http.MethodPost, "/api/v1/jobs"},
		{http.MethodPost, "/api/v1/jobs/01GEHTNICHVORHAN/cancel"},
		{http.MethodGet, "/api/v1/journal"},
	} {
		rr := doReq(t, env, r.method, r.path, "", nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s ohne Token: Status %d, gewollt 401 (Body: %s)", r.method, r.path, rr.Code, rr.Body.String())
		}
	}

	rr := doReq(t, env, http.MethodGet, "/api/v1/jobs", "kein-gueltiges-token", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("unbekanntes Token: Status %d, gewollt 401", rr.Code)
	}
	rr = doReq(t, env, http.MethodGet, "/api/v1/jobs", "token-inaktiv", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("inaktives Token: Status %d, gewollt 401", rr.Code)
	}

	// /health ist frei.
	rr = doReq(t, env, http.MethodGet, "/health", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("/health: Status %d, gewollt 200", rr.Code)
	}
	var health map[string]any
	decodeJSON(t, rr, &health)
	if health["status"] != "ok" {
		t.Errorf("health.status = %v, gewollt ok", health["status"])
	}
	if health["version"] != "test-version" {
		t.Errorf("health.version = %v, gewollt test-version", health["version"])
	}
	if _, istZahl := health["uptime_sec"]; !istZahl {
		t.Errorf("health.uptime_sec fehlt: %v", health)
	}
	if health["backend"] != "fake" {
		t.Errorf("health.backend = %v, gewollt fake", health["backend"])
	}
	br, _ := health["backend_reason"].(string)
	if br == "" {
		t.Errorf("health.backend_reason ist leer — Grund muss laut dastehen")
	}

	// Mit Token klappt es: /capabilities liefert Name + Schema.
	rr = doReq(t, env, http.MethodGet, "/api/v1/capabilities", "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("/capabilities mit Token: Status %d, gewollt 200 (%s)", rr.Code, rr.Body.String())
	}
	var caps []struct {
		Name   string         `json:"name"`
		Schema map[string]any `json:"schema"`
	}
	decodeJSON(t, rr, &caps)
	if len(caps) != 1 || caps[0].Name != "testcap" {
		t.Fatalf("/capabilities = %v, gewollt [testcap]", caps)
	}
	if caps[0].Schema["type"] != "object" {
		t.Errorf("schema = %v, gewollt eingebettetes JSON-Objekt", caps[0].Schema)
	}
}

// TestPostHappy: gueltiger POST -> 201 mit ULID, Job liegt als queued im
// Store, origin wird gespeichert.
func TestPostHappy(t *testing.T) {
	env := newTestEnv(t)

	rr := doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-1", map[string]any{
		"capability": "testcap",
		"request_id": "rq-1",
		"client_ref": "chat-4711",
		"origin":     map[string]any{"project": "alpha"},
		"payload":    map[string]any{"cmd": "ls"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("Status %d, gewollt 201 — Body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		JobID string `json:"job_id"`
	}
	decodeJSON(t, rr, &out)
	if !ulid.Validate(out.JobID) {
		t.Errorf("job_id %q ist keine gueltige ULID", out.JobID)
	}

	rec, err := env.st.Get(out.JobID)
	if err != nil {
		t.Fatalf("Job aus Store lesen: %v", err)
	}
	if rec.State != "queued" {
		t.Errorf("State = %q, gewollt queued", rec.State)
	}
	if rec.AgentID != "agent-1" {
		t.Errorf("AgentID = %q, gewollt agent-1", rec.AgentID)
	}
	if rec.RequestID != "rq-1" || rec.ClientRef != "chat-4711" || rec.Capability != "testcap" {
		t.Errorf("Record-Felder falsch: %+v", rec)
	}
	if !strings.Contains(rec.OriginJSON, `"project":"alpha"`) {
		t.Errorf("OriginJSON = %q, soll project alpha tragen", rec.OriginJSON)
	}

	// Schema-/Validierungsfehler: 400 mit Grund.
	rr = doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-1", map[string]any{
		"capability": "testcap",
		"request_id": "rq-bad",
		"payload":    map[string]any{"cmd": ""},
	})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("leeres cmd: Status %d, gewollt 400", rr.Code)
	}
	rr = doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-1", map[string]any{
		"capability": "gibt-es-nicht",
		"request_id": "rq-keine",
		"payload":    map[string]any{"cmd": "ls"},
	})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("unbekannte capability: Status %d, gewollt 400", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "gibt-es-nicht") {
		t.Errorf("Fehler nennt die Faehigkeit nicht: %s", rr.Body.String())
	}
}

// TestIdempotentReplay: gleicher (agent_id, request_id) + gleicher
// Payload -> 200 mit derselben job_id und existed=true; im Store liegt
// genau eine Zeile.
func TestIdempotentReplay(t *testing.T) {
	env := newTestEnv(t)
	body := map[string]any{
		"capability": "testcap",
		"request_id": "rq-dup",
		"payload":    map[string]any{"cmd": "ls"},
	}

	code1, id1 := postJob(t, env, "token-1", body)
	if code1 != http.StatusCreated {
		t.Fatalf("erster POST: Status %d, gewollt 201", code1)
	}
	rr := doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-1", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("zweiter POST: Status %d, gewollt 200", rr.Code)
	}
	var out struct {
		JobID   string `json:"job_id"`
		Existed bool   `json:"existed"`
	}
	decodeJSON(t, rr, &out)
	if out.JobID != id1 {
		t.Errorf("job_id %q != erste job_id %q", out.JobID, id1)
	}
	if !out.Existed {
		t.Errorf("existed = false, gewollt true")
	}

	jobs, err := env.st.List(store.ListFilter{AgentID: "agent-1"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 1 {
		t.Errorf("Store hat %d Zeilen, gewollt genau 1", len(jobs))
	}
}

// TestConflict: gleicher (agent_id, request_id), anderer Payload -> 409;
// die erste Zeile bleibt unangetastet.
func TestConflict(t *testing.T) {
	env := newTestEnv(t)
	_, id1 := postJob(t, env, "token-1", map[string]any{
		"capability": "testcap",
		"request_id": "rq-konflikt",
		"payload":    map[string]any{"cmd": "ls"},
	})
	rr := doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-1", map[string]any{
		"capability": "testcap",
		"request_id": "rq-konflikt",
		"payload":    map[string]any{"cmd": "pwd"},
	})
	if rr.Code != http.StatusConflict {
		t.Fatalf("Status %d, gewollt 409 — Body: %s", rr.Code, rr.Body.String())
	}
	rec, err := env.st.Get(id1)
	if err != nil {
		t.Fatalf("erste Zeile lesen: %v", err)
	}
	if !strings.Contains(rec.PayloadJSON, "ls") {
		t.Errorf("erste Zeile wurde geaendert: %s", rec.PayloadJSON)
	}
}

// TestIdentityMismatch: agent_id im Body != Token-Identitaet -> 400, die
// beide Identitaeten nennt. Fehlt agent_id, wird die Token-Identitaet
// gesetzt; eigene agent_id im Body ist ausdruecklich erlaubt.
func TestIdentityMismatch(t *testing.T) {
	env := newTestEnv(t)

	rr := doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-1", map[string]any{
		"capability": "testcap",
		"agent_id":   "agent-2",
		"request_id": "rq-fremd",
		"payload":    map[string]any{"cmd": "ls"},
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("fremde agent_id: Status %d, gewollt 400 — Body: %s", rr.Code, rr.Body.String())
	}
	text := rr.Body.String()
	if !strings.Contains(text, "agent-2") || !strings.Contains(text, "agent-1") {
		t.Errorf("Fehler muss beide Identitaeten nennen: %s", text)
	}

	// Eigene agent_id im Body: akzeptiert, Identitaet bleibt die eigene.
	rr = doReq(t, env, http.MethodPost, "/api/v1/jobs", "token-2", map[string]any{
		"capability": "testcap",
		"agent_id":   "agent-2",
		"request_id": "rq-eigen",
		"payload":    map[string]any{"cmd": "ls"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("eigene agent_id: Status %d, gewollt 201 — Body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		JobID string `json:"job_id"`
	}
	decodeJSON(t, rr, &out)
	rec, err := env.st.Get(out.JobID)
	if err != nil {
		t.Fatalf("Job lesen: %v", err)
	}
	if rec.AgentID != "agent-2" {
		t.Errorf("AgentID = %q, gewollt agent-2", rec.AgentID)
	}
}

// TestFilterAgentAndProject: GET /jobs filtert nach agent_id, project,
// status, limit und after_seq (queue_seq-Cursor), FIFO.
func TestFilterAgentAndProject(t *testing.T) {
	env := newTestEnv(t)

	post := func(token, reqID, project, cmd string) {
		code, _ := postJob(t, env, token, map[string]any{
			"capability": "testcap",
			"request_id": reqID,
			"origin":     map[string]any{"project": project},
			"payload":    map[string]any{"cmd": cmd},
		})
		if code != http.StatusCreated {
			t.Fatalf("POST %s: Status %d", reqID, code)
		}
	}
	post("token-1", "rq-a1", "alpha", "ls")
	post("token-1", "rq-a2", "alpha", "pwd")
	post("token-2", "rq-b1", "beta", "ls")

	list := func(query string) []struct {
		JobID     string `json:"job_id"`
		AgentID   string `json:"agent_id"`
		RequestID string `json:"request_id"`
		QueueSeq  int64  `json:"queue_seq"`
	} {
		rr := doReq(t, env, http.MethodGet, "/api/v1/jobs"+query, "token-1", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /jobs%s: Status %d — %s", query, rr.Code, rr.Body.String())
		}
		var out []struct {
			JobID     string `json:"job_id"`
			AgentID   string `json:"agent_id"`
			RequestID string `json:"request_id"`
			QueueSeq  int64  `json:"queue_seq"`
		}
		decodeJSON(t, rr, &out)
		return out
	}

	if got := list(""); len(got) != 3 {
		t.Errorf("ohne Filter: %d Jobs, gewollt 3", len(got))
	}
	if got := list("?agent_id=agent-2"); len(got) != 1 || got[0].RequestID != "rq-b1" {
		t.Errorf("agent_id=agent-2: %+v", got)
	}
	if got := list("?project=alpha"); len(got) != 2 {
		t.Errorf("project=alpha: %d Jobs, gewollt 2", len(got))
	}
	if got := list("?agent_id=agent-1&project=beta"); len(got) != 0 {
		t.Errorf("agent-1+beta: %+v, gewollt leer", got)
	}
	if got := list("?status=queued"); len(got) != 3 {
		t.Errorf("status=queued: %d, gewollt 3", len(got))
	}
	if got := list("?status=done"); len(got) != 0 {
		t.Errorf("status=done: %d, gewollt 0", len(got))
	}
	if got := list("?limit=1"); len(got) != 1 || got[0].RequestID != "rq-a1" {
		t.Errorf("limit=1: %+v, gewollt nur rq-a1 (FIFO)", got)
	}
	all := list("")
	after := fmt.Sprintf("?after_seq=%d", all[0].QueueSeq)
	if got := list(after); len(got) != 2 || got[0].QueueSeq <= all[0].QueueSeq {
		t.Errorf("after_seq=%d: %+v, gewollt die zwei juengeren", all[0].QueueSeq, got)
	}

	//kaputte Filterwerte sind laute 400.
	rr := doReq(t, env, http.MethodGet, "/api/v1/jobs?limit=abc", "token-1", nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("limit=abc: Status %d, gewollt 400", rr.Code)
	}
	rr = doReq(t, env, http.MethodGet, "/api/v1/jobs?after_seq=-5", "token-1", nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("after_seq=-5: Status %d, gewollt 400", rr.Code)
	}
}

// TestAgentsListNoSecrets: GET /agents zeigt nur harmlose Felder — kein
// token_hash, kein key-Material (Pubkey, Key-Material-Inhalte, Schluessel-
// spalten-Namen), auch nicht versehentlich.
func TestAgentsListNoSecrets(t *testing.T) {
	env := newTestEnv(t)

	rr := doReq(t, env, http.MethodGet, "/api/v1/agents", "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("Status %d, gewollt 200", rr.Code)
	}
	body := rr.Body.String()

	geheimnis := []string{
		"token_hash",
		sha256hex("token-1"),
		sha256hex("token-2"),
		strings.Repeat("ab", 32), // hinterlegter Pubkey von agent-2
		"token-1",
		"token-2",
	}
	for _, g := range geheimnis {
		if strings.Contains(body, g) {
			t.Errorf("/agents enthaellt geheimes Material %q: %s", g, body)
		}
	}

	var agents []map[string]any
	decodeJSON(t, rr, &agents)
	if len(agents) != 3 {
		t.Fatalf("%d Agenten, gewollt 3", len(agents))
	}
	gesehen := map[string]bool{}
	for _, a := range agents {
		id, _ := a["agent_id"].(string)
		gesehen[id] = true
	}
	for _, id := range []string{"agent-1", "agent-2", "agent-inaktiv"} {
		if !gesehen[id] {
			t.Errorf("Agent %q fehlt in der Liste: %s", id, body)
		}
	}
}

// TestCancelCallsWorker: Cancel auf einem laufenden Job ruft
// worker.Cancel -> sup.Cancel auf, antwortet {"cleanup":...}, der Job
// endet als cancelled und GET /jobs/{id} liefert das Outbox-Ergebnis.
// Unbekannter und terminaler Job -> 404.
func TestCancelCallsWorker(t *testing.T) {
	env := newTestEnv(t)

	ctx, cancelCtx := context.WithCancel(context.Background())
	defer cancelCtx()
	go env.w.Run(ctx)

	code, jobID := postJob(t, env, "token-1", map[string]any{
		"capability": "testcap",
		"request_id": "rq-cancel",
		"payload":    map[string]any{"cmd": "sleep"},
	})
	if code != http.StatusCreated {
		t.Fatalf("POST: Status %d", code)
	}

	waitFor(t, "Job wurde nicht running", func() bool {
		rec, err := env.st.Get(jobID)
		return err == nil && rec.State == "running"
	})

	rr := doReq(t, env, http.MethodPost, "/api/v1/jobs/"+jobID+"/cancel", "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("cancel: Status %d, gewollt 200 — %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Cleanup string `json:"cleanup"`
	}
	decodeJSON(t, rr, &out)
	if out.Cleanup == "" {
		t.Errorf("antwort enthaelt keinen cleanup-Status: %s", rr.Body.String())
	}
	if env.sup.cancels() < 1 {
		t.Errorf("sup.Cancel wurde nie gerufen")
	}

	waitFor(t, "Job endete nicht als cancelled", func() bool {
		rec, err := env.st.Get(jobID)
		return err == nil && rec.State == "cancelled"
	})

	// Terminalem Job liegt das Outbox-Ergebnis bei.
	rr = doReq(t, env, http.MethodGet, "/api/v1/jobs/"+jobID, "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /jobs/{id}: Status %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, `"result"`) {
		t.Errorf("terminalem Job fehlt das eingebettete result: %s", body)
	}
	if !strings.Contains(body, "cancelled") {
		t.Errorf("result haelt nicht cancelled sichtbar: %s", body)
	}
	// Das Outbox-Ergebnis traegt den echten Cleanup-Status des Kills —
	// nicht den kill_pending-Fallback.
	if !strings.Contains(body, `"cleanup":"unverified"`) {
		t.Errorf("result.cleanup ist nicht unverified (Kill-Status verloren): %s", body)
	}

	// Unbekannter Job -> 404, laut.
	rr = doReq(t, env, http.MethodPost, "/api/v1/jobs/01UNBEKANNTJOB000000000000/cancel", "token-1", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("unbekannter Job: Status %d, gewollt 404 — %s", rr.Code, rr.Body.String())
	}

	// Terminaler Job -> 404, laut.
	seed := &store.JobRecord{
		JobID:       "01TERMINAL00000000000000",
		AgentID:     "agent-1",
		RequestID:   "rq-fertig",
		Capability:  "testcap",
		PayloadJSON: `{}`,
		State:       "done",
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	if _, _, _, err := env.st.CreateJobIdempotent(seed, `{}`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rr = doReq(t, env, http.MethodPost, "/api/v1/jobs/01TERMINAL00000000000000/cancel", "token-1", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("terminaler Job: Status %d, gewollt 404 — %s", rr.Code, rr.Body.String())
	}
}

// TestGetJobTimeoutIstTerminalUndTraegtResult: Vertragsfix 27.12.
// (Fehlerprotokoll 26.12., Job 01MASFFZQ...): Payload-Timeout endet als
// eigener terminaler Zustand "timeout" — GET /jobs/{id} bettet wie bei
// allen terminalen Zustaenden das Outbox-Ergebnis ein, und der
// Cancel-Schutz greift (terminaler Job -> 404, laut).
func TestGetJobTimeoutIstTerminalUndTraegtResult(t *testing.T) {
	env := newTestEnv(t)
	seed := &store.JobRecord{
		JobID:       "01TIMEOUTJOB000000000000",
		AgentID:     "agent-1",
		RequestID:   "rq-to",
		Capability:  "testcap",
		PayloadJSON: `{}`,
		State:       "timeout",
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	if _, _, _, err := env.st.CreateJobIdempotent(seed, `{}`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// Outbox-Datei wie vom Worker geschrieben.
	out := filepath.Join(env.w.OutboxDir(), seed.JobID+".json")
	content := `{"status":"timeout","exit_code":137,"detail":"Timeout nach 3s: Prozess per SIGKILL beendet (Exit 137)","cleanup":"verified","log_path":"/tmp/x.log","finished_at":"2026-12-27T05:00:00+01:00","stdout_tail":"","stdout_truncated":false}`
	if err := os.WriteFile(out, []byte(content), 0o600); err != nil {
		t.Fatalf("outbox schreiben: %v", err)
	}
	rr := doReq(t, env, http.MethodGet, "/api/v1/jobs/"+seed.JobID, "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /jobs/{id}: Status %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, `"state":"timeout"`) {
		t.Errorf("state timeout nicht sichtbar: %s", body)
	}
	if !strings.Contains(body, `"result"`) {
		t.Errorf("terminalem timeout-Job fehlt das eingebettete result: %s", body)
	}
	if !strings.Contains(body, "Timeout nach 3s") {
		t.Errorf("result-Detail fehlt: %s", body)
	}
	// Terminal heisst auch: Cancel ist 404, laut.
	rr = doReq(t, env, http.MethodPost, "/api/v1/jobs/"+seed.JobID+"/cancel", "token-1", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("timeout-Job cancel: Status %d, gewollt 404 — %s", rr.Code, rr.Body.String())
	}
}

// TestGetJobWartetAufSpaetOutboxDatei: Fehlerprotokoll 30.12. (rechner-a,
// Job 01JOBID-PLATZHALTER): state=done, aber result_error "terminalem Job fehlt
// die Outbox-Datei". Ursache: beenden nagelt den Endzustand per CAS
// fest, BEVOR protokolliere Journal + Outbox schreibt — ein --wait-Poll
// des Clients kann genau in dieses Fenster fallen. Der Endzustand ist
// schon wahr, das Ergebnis noch nicht sichtbar. Fix: handleGetJob gibt
// einer frischen Outbox-Datei eine kurze Gnadenfrist (outboxGrace) und
// meldet result_error erst, wenn sie wirklich nicht erscheint.
func TestGetJobWartetAufSpaetOutboxDatei(t *testing.T) {
	env := newTestEnv(t)
	seed := &store.JobRecord{
		JobID:       "01RACEOUTBOX000000000001",
		AgentID:     "agent-1",
		RequestID:   "rq-race",
		Capability:  "testcap",
		PayloadJSON: `{}`,
		State:       "done",
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	if _, _, _, err := env.st.CreateJobIdempotent(seed, `{}`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	out := filepath.Join(env.w.OutboxDir(), seed.JobID+".json")
	content := []byte(`{"status":"done","exit_code":0,"detail":"ok","cleanup":"verified","log_path":"/tmp/x.log","finished_at":"2026-12-30T14:12:48+01:00","stdout_tail":"JOURNAL_OK\n","stdout_truncated":false}`)
	// Der Worker schreibt die Datei erst ~150ms spaeter (CAS-laeuft vor).
	go func() {
		time.Sleep(150 * time.Millisecond)
		if err := os.WriteFile(out, content, 0o600); err != nil {
			t.Errorf("Outbox-Nachzieher: %v", err)
		}
	}()
	rr := doReq(t, env, http.MethodGet, "/api/v1/jobs/"+seed.JobID, "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /jobs/{id}: Status %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, `"result"`) {
		t.Errorf("race-Fenster: result fehlt trotz nachgezogener Outbox-Datei: %s", body)
	}
	if strings.Contains(body, "result_error") {
		t.Errorf("race-Fenster: result_error trotz vorhandener Datei: %s", body)
	}
}

// TestGetJobOutboxWirklichFehlt: Gegenprobe — kein Worker schreibt je
// etwas; nach der Gnadenfrist muss der laute result_error kommen.
func TestGetJobOutboxWirklichFehlt(t *testing.T) {
	env := newTestEnv(t)
	seed := &store.JobRecord{
		JobID:       "01RACEOUTBOX000000000002",
		AgentID:     "agent-1",
		RequestID:   "rq-race2",
		Capability:  "testcap",
		PayloadJSON: `{}`,
		State:       "done",
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	if _, _, _, err := env.st.CreateJobIdempotent(seed, `{}`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rr := doReq(t, env, http.MethodGet, "/api/v1/jobs/"+seed.JobID, "token-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /jobs/{id}: Status %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "result_error") {
		t.Errorf("Gegenprobe: result_error fehlt: %s", body)
	}
	if strings.Contains(body, `"result"`) {
		t.Errorf("Gegenprobe: result da, obwohl keine Datei geschrieben wurde: %s", body)
	}
}
