package inbox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"agenten-diener/internal/drop"
	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/store"
	"agenten-diener/internal/ulid"
)

const testDiener = "diener-test"
const testKeyID = "key-ag1"

// testEnv ist die testbare Inbox-Umgebung: Base-Verzeichnis, Store,
// Registry mit der Faehigkeit "echo", Journal, Testschluessel.
type testEnv struct {
	in    *Inbox
	st    *store.Store
	reg   *registry.Registry
	j     *journal.Journal
	base  string
	priv  ed25519.PrivateKey
	keyID string
}

func (te *testEnv) inboxDir() string    { return filepath.Join(te.base, "inbox") }
func (te *testEnv) rejectedDir() string { return filepath.Join(te.base, "inbox", "rejected") }
func (te *testEnv) ingestedDir() string { return filepath.Join(te.base, "queue", "ingested") }

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	base := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "diener.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := registry.New()
	err = reg.Register(&registry.Capability{
		Name: "echo",
		Validate: func(raw json.RawMessage) error {
			var p struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return fmt.Errorf("payload: %w", err)
			}
			if strings.TrimSpace(p.Text) == "" {
				return errors.New("text ist leer")
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			return &registry.Result{Status: "done", Detail: "ok"}, nil
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if err := st.AddAgent(&store.Agent{
		AgentID: "ag1", AgentType: "test", SourceHost: "testhost",
		KeyID: testKeyID, TokenHash: "hash-test", Active: true,
	}); err != nil {
		t.Fatalf("AddAgent: %v", err)
	}
	lookup := func(kid string) (ed25519.PublicKey, error) {
		if kid != testKeyID {
			return nil, fmt.Errorf("Schluessel %q unbekannt", kid)
		}
		return pub, nil
	}

	j := journal.New(filepath.Join(base, "journal.jsonl"))
	in := New(base, st, reg, j, lookup, testDiener, 900, 1<<20)
	return &testEnv{in: in, st: st, reg: reg, j: j, base: base, priv: priv, keyID: testKeyID}
}

// signSpec baut ein gueltiges Job-Spec-Payload (inkl. der von drop.Verify
// geprueften Claims) und signiert es als Umschlag.
func (te *testEnv) signSpec(t *testing.T, requestID string, spec map[string]any, issued time.Time) drop.Envelope {
	t.Helper()
	spec["request_id"] = requestID
	spec["target_diener_id"] = testDiener
	spec["issued_at"] = issued.UTC().Format(time.RFC3339)
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("json.Marshal(spec): %v", err)
	}
	return drop.SignPayload(te.priv, te.keyID, b)
}

func (te *testEnv) writeEnvelope(t *testing.T, dir, name string, env drop.Envelope) string {
	t.Helper()
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal(envelope): %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatalf("WriteFile %q: %v", p, err)
	}
	return p
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %q: %v", dir, err)
	}
	names := []string{}
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

func allJobs(t *testing.T, st *store.Store) []*store.JobRecord {
	t.Helper()
	jobs, err := st.List(store.ListFilter{})
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	return jobs
}

func goodSpec() map[string]any {
	return map[string]any{
		"capability": "echo",
		"client_ref": "c-1",
		"origin":     map[string]any{"instance_id": "i-1", "project": "proj"},
		"payload":    map[string]any{"text": "hi"},
	}
}

// TestSignedHappy: signierter Umschlag -> Job queued, Datei landet als
// <job_id>.json in queue/ingested/, Journal-Event kind=ingest mit agent_id.
func TestSignedHappy(t *testing.T) {
	te := newTestEnv(t)
	env := te.signSpec(t, "req-1", goodSpec(), time.Now())
	te.writeEnvelope(t, te.inboxDir(), "drop1.json", env)

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}

	if names := dirNames(t, te.inboxDir()); len(names) != 0 {
		t.Errorf("inbox/ ist nicht leer: %v", names)
	}
	jobs := allJobs(t, te.st)
	if len(jobs) != 1 {
		t.Fatalf("Store hat %d Jobs, wollen 1", len(jobs))
	}
	job := jobs[0]
	if job.State != "queued" {
		t.Errorf("State = %q, wollen queued", job.State)
	}
	if job.AgentID != "ag1" {
		t.Errorf("AgentID = %q, wollen ag1", job.AgentID)
	}
	if job.RequestID != "req-1" || job.Capability != "echo" || job.ClientRef != "c-1" {
		t.Errorf("Job-Felder falsch: %+v", job)
	}
	if job.PayloadJSON != `{"text":"hi"}` {
		t.Errorf("PayloadJSON = %q, wollen {\"text\":\"hi\"}", job.PayloadJSON)
	}
	if !strings.Contains(job.OriginJSON, `"project":"proj"`) {
		t.Errorf("OriginJSON = %q, enthaelt project nicht", job.OriginJSON)
	}
	if job.CreatedAt == "" {
		t.Error("CreatedAt ist leer")
	}
	if !ulid.Validate(job.JobID) {
		t.Errorf("JobID %q ist keine ULID", job.JobID)
	}

	ing := dirNames(t, te.ingestedDir())
	if len(ing) != 1 || ing[0] != job.JobID+".json" {
		t.Errorf("ingested/ = %v, wollen [%s.json]", ing, job.JobID)
	}

	events, _, err := te.j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Journal.Query: %v", err)
	}
	found := false
	for _, e := range events {
		if e.Kind == "ingest" && e.ActorID == "ag1" && e.JobID == job.JobID {
			found = true
		}
	}
	if !found {
		t.Errorf("kein Journal-Event kind=ingest actor=ag1 job=%s in %+v", job.JobID, events)
	}
}

// TestBadSignature: manipulierte Signatur -> rejected/<name> + .grund.txt
// mit Signatur-Grund; kein Job; Journal-Akteur "unknown" (pra-Identitaet).
func TestBadSignature(t *testing.T) {
	te := newTestEnv(t)
	env := te.signSpec(t, "req-1", goodSpec(), time.Now())
	sig, err := base64.StdEncoding.DecodeString(env.SignatureB64)
	if err != nil {
		t.Fatalf("DecodeString(sig): %v", err)
	}
	sig[0] ^= 0xFF
	env.SignatureB64 = base64.StdEncoding.EncodeToString(sig)
	te.writeEnvelope(t, te.inboxDir(), "drop1.json", env)

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}

	if names := dirNames(t, te.inboxDir()); len(names) != 0 {
		t.Errorf("inbox/ ist nicht leer: %v", names)
	}
	if names := dirNames(t, te.rejectedDir()); len(names) != 2 || names[0] != "drop1.json" || names[1] != "drop1.json.grund.txt" {
		t.Errorf("rejected/ = %v, wollen [drop1.json drop1.json.grund.txt]", names)
	}
	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "drop1.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "Signatur") {
		t.Errorf("grund.txt nennt keine Signatur: %s", grund)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 0 {
		t.Errorf("Store hat %d Jobs, wollen 0", len(jobs))
	}
	if ing := dirNames(t, te.ingestedDir()); len(ing) != 0 {
		t.Errorf("ingested/ ist nicht leer: %v", ing)
	}
	events, _, err := te.j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Journal.Query: %v", err)
	}
	found := false
	for _, e := range events {
		if e.Kind == "ingest" && e.ActorID == "unknown" && strings.Contains(e.Detail, "abgelehnt") {
			found = true
		}
	}
	if !found {
		t.Errorf("kein Ablehnungs-Event mit ActorID=unknown in %+v", events)
	}
}

// TestPlainJSONRejected: unsigniertes JSON (kein Umschlag) -> rejected,
// Grund nennt "kein gueltiger Umschlag".
func TestPlainJSONRejected(t *testing.T) {
	te := newTestEnv(t)
	plain := `{"capability":"echo","request_id":"x","payload":{"text":"y"}}`
	if err := os.WriteFile(filepath.Join(te.inboxDir(), "drop2.json"), []byte(plain), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}

	if names := dirNames(t, te.inboxDir()); len(names) != 0 {
		t.Errorf("inbox/ ist nicht leer: %v", names)
	}
	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "drop2.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "kein gueltiger Umschlag") {
		t.Errorf("grund.txt nennt keinen Umschlag-Grund: %s", grund)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 0 {
		t.Errorf("Store hat %d Jobs, wollen 0", len(jobs))
	}
}

// TestReplaySameRequest: derselbe Umschlag zweimal -> genau ein Job,
// zweite Datei als dupe-<jobid>-<origname>.json in queue/ingested/.
func TestReplaySameRequest(t *testing.T) {
	te := newTestEnv(t)
	env := te.signSpec(t, "req-replay", goodSpec(), time.Now())
	te.writeEnvelope(t, te.inboxDir(), "drop1.json", env)

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce(1): %v", err)
	}
	jobs := allJobs(t, te.st)
	if len(jobs) != 1 {
		t.Fatalf("nach 1. Ingest: %d Jobs, wollen 1", len(jobs))
	}
	jobID := jobs[0].JobID

	// Zweiter Lauf mit identischem Umschlag (neue Dateiname, gleicher Inhalt).
	te.writeEnvelope(t, te.inboxDir(), "drop1.json", env)
	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce(2): %v", err)
	}

	if jobs := allJobs(t, te.st); len(jobs) != 1 || jobs[0].JobID != jobID {
		t.Errorf("nach Replay: %d Jobs / ids falsch, wollen genau 1 mit %s", len(jobs), jobID)
	}
	want := []string{jobID + ".json", "dupe-" + jobID + "-drop1.json"}
	if ing := dirNames(t, te.ingestedDir()); len(ing) != 2 || ing[0] != want[0] || ing[1] != want[1] {
		t.Errorf("ingested/ = %v, wollen %v", ing, want)
	}
}

// TestReconcileCrashWindow: Annahmebeleg (Datei in ingested/) ohne Job im
// Store -> Reconcile reiht ein; bereits im Store -> keine Doppelung.
func TestReconcileCrashWindow(t *testing.T) {
	te := newTestEnv(t)
	env := te.signSpec(t, "req-crash", goodSpec(), time.Now())
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	// Crash-Simulation: Datei liegt in ingested/, der zugehoerige Job fehlt.
	if err := os.WriteFile(filepath.Join(te.ingestedDir(), "crashed.json"), b, 0o644); err != nil {
		t.Fatalf("WriteFile crashed.json: %v", err)
	}

	if err := te.in.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	jobs := allJobs(t, te.st)
	if len(jobs) != 1 || jobs[0].RequestID != "req-crash" || jobs[0].State != "queued" {
		t.Fatalf("nach Reconcile: %+v, wollen 1 queued Job req-crash", jobs)
	}
	// Die Beleg-Datei bleibt unveraendert liegen (sie IST der Beleg).
	if ing := dirNames(t, te.ingestedDir()); len(ing) != 1 || ing[0] != "crashed.json" {
		t.Errorf("ingested/ = %v, wollen [crashed.json]", ing)
	}

	// Erneuter Reconcile: keine Doppelung.
	if err := te.in.Reconcile(); err != nil {
		t.Fatalf("Reconcile(2): %v", err)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 1 {
		t.Errorf("nach 2. Reconcile: %d Jobs, wollen 1", len(jobs))
	}

	// Umkehrfall: normal ingesteter Job + Reconcile -> ebenfalls keine Doppelung.
	env2 := te.signSpec(t, "req-ok", goodSpec(), time.Now())
	te.writeEnvelope(t, te.inboxDir(), "drop-ok.json", env2)
	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}
	if err := te.in.Reconcile(); err != nil {
		t.Fatalf("Reconcile(3): %v", err)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 2 {
		t.Errorf("nach normalem Ingest + Reconcile: %d Jobs, wollen 2", len(jobs))
	}
}

// TestExpiredButAccepted: abgelaufenes issued_at wird beim frischen Ingest
// abgelehnt; liegt die Datei aber schon in ingested/, reiht Reconcile ein
// (gespeicherte Annahme schlaegt das Zeitfenster).
func TestExpiredButAccepted(t *testing.T) {
	te := newTestEnv(t)
	env := te.signSpec(t, "req-old", goodSpec(), time.Now().Add(-2*time.Hour))
	te.writeEnvelope(t, te.inboxDir(), "old.json", env)

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 0 {
		t.Errorf("abgelaufener Umschlag wurde ingestet: %d Jobs", len(jobs))
	}
	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "old.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "Zeitfenster") {
		t.Errorf("grund.txt nennt kein Zeitfenster: %s", grund)
	}

	// Annahmebeleg nachreichen: Datei in ingested/ -> Reconcile reiht ein.
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(te.ingestedDir(), "accepted-old.json"), b, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := te.in.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	jobs := allJobs(t, te.st)
	if len(jobs) != 1 || jobs[0].RequestID != "req-old" {
		t.Errorf("nach Reconcile: %+v, wollen 1 Job req-old", jobs)
	}
}

// TestUnknownCapability: nicht registrierte Faehigkeit -> rejected.
func TestUnknownCapability(t *testing.T) {
	te := newTestEnv(t)
	spec := goodSpec()
	spec["capability"] = "fremd"
	env := te.signSpec(t, "req-uc", spec, time.Now())
	te.writeEnvelope(t, te.inboxDir(), "uc.json", env)

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}
	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "uc.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "nicht registriert") {
		t.Errorf("grund.txt nennt keine unbekannte Capability: %s", grund)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 0 {
		t.Errorf("Store hat %d Jobs, wollen 0", len(jobs))
	}
}

// TestBadPayloadValidate: registrierte Faehigkeit lehnt Payload ab ->
// rejected mit dem konkreten Validate-Fehler.
func TestBadPayloadValidate(t *testing.T) {
	te := newTestEnv(t)
	spec := goodSpec()
	spec["payload"] = map[string]any{"text": ""}
	env := te.signSpec(t, "req-bp", spec, time.Now())
	te.writeEnvelope(t, te.inboxDir(), "bp.json", env)

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}
	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "bp.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "text ist leer") {
		t.Errorf("grund.txt nennt den Validate-Fehler nicht: %s", grund)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 0 {
		t.Errorf("Store hat %d Jobs, wollen 0", len(jobs))
	}
}

// TestConflictPayload: gleicher (agent_id,request_id), anderer Payload ->
// rejected mit Konflikt-Grund; erster Job bleibt unangetastet.
func TestConflictPayload(t *testing.T) {
	te := newTestEnv(t)
	spec := goodSpec()
	env := te.signSpec(t, "req-conf", spec, time.Now())
	te.writeEnvelope(t, te.inboxDir(), "conf1.json", env)
	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce(1): %v", err)
	}
	first := allJobs(t, te.st)
	if len(first) != 1 {
		t.Fatalf("nach 1. Ingest: %d Jobs, wollen 1", len(first))
	}

	spec2 := goodSpec()
	spec2["payload"] = map[string]any{"text": "anders"}
	env2 := te.signSpec(t, "req-conf", spec2, time.Now())
	te.writeEnvelope(t, te.inboxDir(), "conf2.json", env2)
	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce(2): %v", err)
	}

	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "conf2.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "Konflikt") {
		t.Errorf("grund.txt nennt keinen Konflikt: %s", grund)
	}
	jobs := allJobs(t, te.st)
	if len(jobs) != 1 || jobs[0].PayloadJSON != first[0].PayloadJSON {
		t.Errorf("erster Job wurde veraendert: %+v vs %+v", jobs, first)
	}
}

// TestOversizeFile: Datei ueber der Lesegrenze -> rejected, ohne dass
// weiter verarbeitet wird.
func TestOversizeFile(t *testing.T) {
	te := newTestEnv(t)
	big := make([]byte, 3<<20) // 3 MB > Lesegrenze (2*1MB + Slack)
	for i := range big {
		big[i] = 'x'
	}
	if err := os.WriteFile(filepath.Join(te.inboxDir(), "big.json"), big, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce: %v", err)
	}
	if names := dirNames(t, te.inboxDir()); len(names) != 0 {
		t.Errorf("inbox/ ist nicht leer: %v", names)
	}
	grund, err := os.ReadFile(filepath.Join(te.rejectedDir(), "big.json.grund.txt"))
	if err != nil {
		t.Fatalf("grund.txt nicht lesbar: %v", err)
	}
	if !strings.Contains(string(grund), "zu gross") {
		t.Errorf("grund.txt nennt keine Uebersize: %s", grund)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 0 {
		t.Errorf("Store hat %d Jobs, wollen 0", len(jobs))
	}
}

// TestReconcileContinuesPastBadReceipt (Fix-Runde 1, I-1): Zwei
// Beleg-Dateien in ingested/, die erste ist Muell (Garbage-Bytes), die
// zweite ein gueltiger Umschlag ohne Job im Store. Reconcile darf bei
// der ersten Datei NICHT abbrechen — sie wird neu eingereiht — und der
// Sammel-Fehler nennt die kaputte erste Datei.
func TestReconcileContinuesPastBadReceipt(t *testing.T) {
	te := newTestEnv(t)
	env := te.signSpec(t, "req-after-bad", goodSpec(), time.Now())
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	// Alphabetisch zuerst: a-corrupt.json (Muell). Danach: z-valid.json.
	if err := os.WriteFile(filepath.Join(te.ingestedDir(), "a-corrupt.json"), []byte("!!!kein JSON!!!"), 0o644); err != nil {
		t.Fatalf("WriteFile a-corrupt.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(te.ingestedDir(), "z-valid.json"), b, 0o644); err != nil {
		t.Fatalf("WriteFile z-valid.json: %v", err)
	}

	err = te.in.Reconcile()
	if err == nil {
		t.Fatal("Reconcile: wollen Fehler, da a-corrupt.json unbrauchbar ist")
	}
	if !strings.Contains(err.Error(), "a-corrupt.json") {
		t.Errorf("Fehler nennt die kaputte Datei nicht: %v", err)
	}
	// Kern der Fix-Anforderung: Trotz der kaputten ersten Datei wurde
	// der gueltige zweite Beleg neu eingereiht.
	jobs := allJobs(t, te.st)
	if len(jobs) != 1 || jobs[0].RequestID != "req-after-bad" {
		t.Fatalf("zweiter Beleg wurde nicht eingereiht: %+v, wollen 1 Job req-after-bad", jobs)
	}
	// Beide Beleg-Dateien bleiben liegen (der Beleg ist heilig).
	ing := dirNames(t, te.ingestedDir())
	if len(ing) != 2 || ing[0] != "a-corrupt.json" || ing[1] != "z-valid.json" {
		t.Errorf("ingested/ = %v, wollen [a-corrupt.json z-valid.json]", ing)
	}
	// Erneuter Reconcile: keine Doppelung, Fehler bleibt fuer den Muell-Beleg.
	if err := te.in.Reconcile(); err == nil || !strings.Contains(err.Error(), "a-corrupt.json") {
		t.Errorf("2. Reconcile: wollen continued-Fehler mit a-corrupt.json, bekommen %v", err)
	}
	if jobs := allJobs(t, te.st); len(jobs) != 1 {
		t.Errorf("nach 2. Reconcile: %d Jobs, wollen 1", len(jobs))
	}
}

// TestRejectNameCollisionKeepsBoth (Fix-Runde 1, M-1): Zwei abgelehnte
// Dateien mit gleichem Namen, unterschiedliche Ablehnungsgruende — beide
// muessen mit eigenem grund.txt in rejected/ liegen (Zaehlsuffix), kein
// Ueberschreiben des frueheren Beweises.
func TestRejectNameCollisionKeepsBoth(t *testing.T) {
	te := newTestEnv(t)
	// Erster Fall: gueltiger Umschlag, manipulierte Signatur.
	env := te.signSpec(t, "req-coll-1", goodSpec(), time.Now())
	sig, err := base64.StdEncoding.DecodeString(env.SignatureB64)
	if err != nil {
		t.Fatalf("DecodeString(sig): %v", err)
	}
	sig[0] ^= 0xFF
	env.SignatureB64 = base64.StdEncoding.EncodeToString(sig)
	te.writeEnvelope(t, te.inboxDir(), "drop.json", env)
	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce(1): %v", err)
	}
	// Zweiter Fall: gleicher Dateiname, anderer Grund (Plain-JSON, kein
	// gueltiger Umschlag).
	plain := `{"capability":"echo","request_id":"x","payload":{"text":"y"}}`
	if err := os.WriteFile(filepath.Join(te.inboxDir(), "drop.json"), []byte(plain), 0o644); err != nil {
		t.Fatalf("WriteFile drop.json: %v", err)
	}
	if err := te.in.IngestOnce(); err != nil {
		t.Fatalf("IngestOnce(2): %v", err)
	}

	names := dirNames(t, te.rejectedDir())
	want := []string{"drop-2.json", "drop-2.json.grund.txt", "drop.json", "drop.json.grund.txt"}
	if len(names) != len(want) {
		t.Fatalf("rejected/ = %v, wollen %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("rejected/ = %v, wollen %v", names, want)
		}
	}
	g1, err := os.ReadFile(filepath.Join(te.rejectedDir(), "drop.json.grund.txt"))
	if err != nil {
		t.Fatalf("erste grund.txt nicht lesbar: %v", err)
	}
	g2, err := os.ReadFile(filepath.Join(te.rejectedDir(), "drop-2.json.grund.txt"))
	if err != nil {
		t.Fatalf("zweite grund.txt nicht lesbar: %v", err)
	}
	if string(g1) == string(g2) {
		t.Errorf("beide grund.txt sind identisch — Ueberschreiben? %q", g1)
	}
	if !strings.Contains(string(g1), "Signatur") {
		t.Errorf("erste grund.txt nennt keine Signatur: %s", g1)
	}
	if !strings.Contains(string(g2), "kein gueltiger Umschlag") {
		t.Errorf("zweite grund.txt nennt keinen Umschlag-Grund: %s", g2)
	}
	// Die verschobenen Dateien selbst sind jeweils unterschiedlich.
	f1, err := os.ReadFile(filepath.Join(te.rejectedDir(), "drop.json"))
	if err != nil {
		t.Fatalf("drop.json nicht lesbar: %v", err)
	}
	f2, err := os.ReadFile(filepath.Join(te.rejectedDir(), "drop-2.json"))
	if err != nil {
		t.Fatalf("drop-2.json nicht lesbar: %v", err)
	}
	if string(f1) == string(f2) {
		t.Error("beide abgelehnten Dateien sind identisch")
	}
}

// TestWatcher: Run(ctx) reiht eine neu abgelegte Datei ein (fsnotify oder
// 5s-Rescan als Fallback) und kehrt nach ctx-Abbruch zurueck.
func TestWatcher(t *testing.T) {
	te := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		te.in.Run(ctx)
		close(done)
	}()

	// Startup (erster Reconcile+IngestOnce) laeuft lassen.
	time.Sleep(150 * time.Millisecond)
	env := te.signSpec(t, "req-watch", goodSpec(), time.Now())
	te.writeEnvelope(t, te.inboxDir(), "watch.json", env)

	deadline := time.Now().Add(8 * time.Second)
	var job *store.JobRecord
	for time.Now().Before(deadline) {
		jobs := allJobs(t, te.st)
		if len(jobs) == 1 {
			job = jobs[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job == nil || job.RequestID != "req-watch" {
		t.Fatalf("Watcher hat den Job nicht eingereiht (Deadline abgelaufen)")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run kehrt nach ctx-Abbruch nicht zurueck")
	}
	if ing := dirNames(t, te.ingestedDir()); len(ing) != 1 || ing[0] != job.JobID+".json" {
		t.Errorf("ingested/ = %v, wollen [%s.json]", ing, job.JobID)
	}
}
