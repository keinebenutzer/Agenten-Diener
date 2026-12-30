// Package api ist die REST-API des Agenten-Dieners (Spec v0.3 §6):
// Routen unter /api/v1/, authentifiziert ueber auth.Middleware
// (X-Diener-Token), dazu /health ohne Token fuer Uptime-Pruefer.
//
// Grundsaetze:
//   - Laute Fehler: jede Ablehnung nennt Grund und konkrete Werte;
//     Antworten sind immer JSON {"error":"..."} — nie text/plain.
//   - Idempotenz: POST /jobs ueber (agent_id, request_id) — gleicher
//     Payload -> 200 mit vorhandener job_id, anderer Payload -> 409.
//   - Keine Geheimnisse nach aussen: /agents zeigt keine Token-Hashes
//     und kein Schluesselmaterial.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"agenten-diener/internal/auth"
	"agenten-diener/internal/canonical"
	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/store"
	"agenten-diener/internal/ulid"
	"agenten-diener/internal/worker"
)

// maxBodyBytes begrenzt Anfrage-Bodies (DoS-Bremse; Drops haben eigene
// Decksel in der Inbox).
const maxBodyBytes = 1 << 20

// terminalStates sind die Zustaende, in denen ein Job abgeschlossen ist
// und sein Outbox-Ergebnis haben sollte. "timeout" seit Vertragsfix
// 27.12. (Fehlerprotokoll 26.12.) — Payload-Timeout ist ein eigener
// terminaler Zustand, nicht mehr als failed getarnt.
var terminalStates = map[string]bool{
	"done":           true,
	"failed":         true,
	"timeout":        true,
	"cancelled":      true,
	"interrupted":    true,
	"cleanup_failed": true,
}

// API haelt die Abhaengigkeiten und die fertige Routen-Tabelle.
type API struct {
	st      *store.Store
	reg     *registry.Registry
	w       *worker.Worker
	j       *journal.Journal
	version string
	// backend und backendReason stammen aus der Backend-Auswahl im
	// main und landen unveraendert in /health — der Grund muss laut
	// dastehen, warum welches Supervisor-Backend gewaehlt wurde.
	backend       string
	backendReason string
	started       time.Time
	handler       http.Handler
	// maxFile ist der Byte-Deckel der Dateilane (GET/POST
	// /api/v1/file); Default maxFileBytes, Tests verkleinern es.
	maxFile int64
	// tls true, wenn der Daemon per ListenAndServeTLS lauscht —
	// /health meldet es clients nicht sichtbar ohne Token.
	tls bool
}

// SetTLS meldet der API, dass der Server TLS ausliefern wird (Addon-
// Plan Task A): /health antwortet dann "tls": true. Reine Anzeigedichte,
// gesetzt vom main vor dem Serve.
func (a *API) SetTLS(on bool) { a.tls = on }

// New verdrahtet Store, Registry, Worker und Journal zu einer API.
// version/backend/backendReason fuellen /health (backend_reason erklaert
// die Backend-Wahl). Die Rueckgabe ist bereit fuer http.Server.Handler.
func New(st *store.Store, reg *registry.Registry, w *worker.Worker, j *journal.Journal, version, backend, backendReason string) *API {
	if st == nil || reg == nil || w == nil || j == nil {
		panic("api.New: store, registry, worker und journal duerfen nicht nil sein")
	}
	a := &API{
		st:            st,
		reg:           reg,
		w:             w,
		j:             j,
		version:       version,
		backend:       backend,
		backendReason: backendReason,
		started:       time.Now(),
		maxFile:       maxFileBytes,
	}

	inner := http.NewServeMux()
	inner.HandleFunc("GET /api/v1/capabilities", a.handleCapabilities)
	inner.HandleFunc("GET /api/v1/agents", a.handleAgents)
	inner.HandleFunc("POST /api/v1/jobs", a.handlePostJob)
	inner.HandleFunc("GET /api/v1/jobs", a.handleListJobs)
	inner.HandleFunc("GET /api/v1/jobs/{id}", a.handleGetJob)
	inner.HandleFunc("POST /api/v1/jobs/{id}/cancel", a.handleCancelJob)
	inner.HandleFunc("POST /api/v1/queue/pause", a.handleQueuePause)
	inner.HandleFunc("POST /api/v1/queue/resume", a.handleQueueResume)
	inner.HandleFunc("GET /api/v1/journal", a.handleJournal)
	inner.HandleFunc("GET /api/v1/file", a.handleFileGet)
	inner.HandleFunc("POST /api/v1/file", a.handleFilePost)

	outer := http.NewServeMux()
	outer.HandleFunc("GET /health", a.handleHealth)
	// Alles unter /api/v1/ laeuft durch die Auth-Middleware.
	outer.Handle("/api/v1/", auth.Middleware(st, inner))

	a.handler = outer
	return a
}

// Handler liefert den fertigen http.Handler fuer den http.Server.
func (a *API) Handler() http.Handler { return a.handler }

// writeJSON sendet v als JSON-Antwort mit Status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "api: Antwort-Serialisierung (%d): %v\n", code, err)
	}
}

// denyStatus ist die zentrale Fehler-Antwort: {"error":"..."} als JSON
// mit passendem Status — repariert die http.Error-Wart, die 500er als
// text/plain durchgehen lies. Der Grund nennt konkrete Werte, nie
// Tokenmaterial.
func denyStatus(w http.ResponseWriter, code int, format string, args ...any) {
	writeJSON(w, code, map[string]string{"error": fmt.Sprintf(format, args...)})
}

// handleHealth ist die einzige freie Route: alive, Version, Uptime,
// die Backend-Wahl samt Grund und der Transportschalter tls (Task A:
// ohne Token sichtbar, damit Clients wissen, was sie erwarten).
func (a *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        a.version,
		"uptime_sec":     int64(time.Since(a.started).Seconds()),
		"backend":        a.backend,
		"backend_reason": a.backendReason,
		"tls":            a.tls,
	})
}

// handleCapabilities liefert die Selbstbeschreibung: Name + Schema aller
// registrierten Faehigkeiten (alphabetisch, wie registry.Describe).
func (a *API) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	caps := a.reg.Describe()
	out := make([]map[string]any, 0, len(caps))
	for _, c := range caps {
		out = append(out, map[string]any{
			"name":   c.Name,
			"schema": json.RawMessage(c.SchemaJSON),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// agentView ist die einzige Sicht nach aussen: bewusste Whitelist statt
// Blacklist — token_hash, pubkey, key_id und sha-Erwartungen haben hier
// keinen Platz und koennen auch nicht durch zukuendftige Store-Spalten
// durchrutschen.
type agentView struct {
	AgentID    string `json:"agent_id"`
	AgentType  string `json:"agent_type"`
	SourceHost string `json:"source_host"`
	Active     bool   `json:"active"`
	LastSeen   string `json:"last_seen"`
}

// handleAgents listet Agenten OHNE jegliches Schluesselmaterial.
func (a *API) handleAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := a.st.ListAgents()
	if err != nil {
		denyStatus(w, http.StatusInternalServerError, "Agentenliste nicht lesbar: %v", err)
		return
	}
	out := make([]agentView, 0, len(agents))
	for _, ag := range agents {
		out = append(out, agentView{
			AgentID:    ag.AgentID,
			AgentType:  ag.AgentType,
			SourceHost: ag.SourceHost,
			Active:     ag.Active,
			LastSeen:   ag.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// postJobRequest ist der Body von POST /jobs. strict: unbekannte Felder
// sind ein lauter Fehler (Tippfehler-Faenger, wie bei den caps).
type postJobRequest struct {
	Capability string          `json:"capability"`
	RequestID  string          `json:"request_id"`
	ClientRef  string          `json:"client_ref"`
	Origin     json.RawMessage `json:"origin"`
	Payload    json.RawMessage `json:"payload"`
	AgentID    string          `json:"agent_id"`
}

// decodeJobBody liest und dekodiert strikt mit hartem Body-Deckel.
func decodeJobBody(w http.ResponseWriter, r *http.Request) (*postJobRequest, bool) {
	var req postJobRequest
	body := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		denyStatus(w, http.StatusBadRequest, "Body ist kein gueltiges Job-JSON (unbekannte Felder abgelehnt): %v", err)
		return nil, false
	}
	return &req, true
}

// handlePostJob nimmt einen Job entgegen: Identitaetspruefung gegen das
// Token, Faehigkeit + Schema, dann idempotente Anlage. 201 fuer neue,
// 200 fuer Wiederholungen mit derselben job_id, 409 bei Konflikt.
func (a *API) handlePostJob(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeJobBody(w, r)
	if !ok {
		return
	}
	if req.RequestID == "" {
		denyStatus(w, http.StatusBadRequest, "Feld request_id fehlt oder ist leer — ohne Referenz keine Idempotenz")
		return
	}
	if req.Capability == "" {
		denyStatus(w, http.StatusBadRequest, "Feld capability fehlt oder ist leer")
		return
	}
	if len(req.Payload) == 0 {
		denyStatus(w, http.StatusBadRequest, "Feld payload fehlt")
		return
	}

	// Identitaet: die Token-Identitaet ist gesetzlich; eine agent_id im
	// Body darf ihr nur gleich sein, nie darueber hinwegschreiben.
	tokenID := auth.AgentIDFrom(r)
	if req.AgentID != "" && req.AgentID != tokenID {
		denyStatus(w, http.StatusBadRequest,
			"agent_id im Body %q ist nicht die Token-Identitaet %q — jeder Agent reicht nur in eigenem Namen ein",
			req.AgentID, tokenID)
		return
	}
	agentID := tokenID

	capability, exists := a.reg.Lookup(req.Capability)
	if !exists {
		denyStatus(w, http.StatusBadRequest, "capability %q ist nicht registriert — GET /api/v1/capabilities zeigt, was dieser Diener kann", req.Capability)
		return
	}
	if err := capability.Validate(req.Payload); err != nil {
		denyStatus(w, http.StatusBadRequest, "capability %q lehnt den Payload ab: %v", req.Capability, err)
		return
	}

	payloadCanonical, err := canonical.JSON(req.Payload)
	if err != nil {
		denyStatus(w, http.StatusBadRequest, "payload ist nicht kanonisierbar: %v", err)
		return
	}
	originJSON := ""
	if len(req.Origin) > 0 {
		ob, err := canonical.JSON(req.Origin)
		if err != nil {
			denyStatus(w, http.StatusBadRequest, "origin ist nicht gueltiges JSON: %v", err)
			return
		}
		originJSON = string(ob)
	}

	rec := &store.JobRecord{
		JobID:       ulid.New(),
		AgentID:     agentID,
		RequestID:   req.RequestID,
		ClientRef:   req.ClientRef,
		Capability:  req.Capability,
		OriginJSON:  originJSON,
		PayloadJSON: string(payloadCanonical),
		State:       "queued",
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	jobID, existed, conflict, err := a.st.CreateJobIdempotent(rec, string(payloadCanonical))
	switch {
	case err != nil:
		denyStatus(w, http.StatusInternalServerError, "Job konnte nicht angelegt werden: %v", err)
		return
	case conflict:
		denyStatus(w, http.StatusConflict,
			"Konflikt: (agent_id=%q, request_id=%q) existiert bereits mit anderem Payload — Job %s bleibt unangetastet",
			agentID, req.RequestID, jobID)
		return
	case existed:
		writeJSON(w, http.StatusOK, map[string]any{"job_id": jobID, "existed": true})
	default:
		a.logEvent("submit", agentID, jobID, fmt.Sprintf("Job %s ueber API eingereiht: capability=%s anfrage=%s", jobID, req.Capability, req.RequestID))
		writeJSON(w, http.StatusCreated, map[string]any{"job_id": jobID})
	}
}

// jobView ist die API-Sicht auf einen Job: die nutzbaren Felder ohne
// Prozess-Internes (pgid/start_ticks/boot_id/cgroup_path bleiben drinnen,
// der Agent braucht sie nicht — fuer Diagnose stehen sie im Store).
type jobView struct {
	JobID       string          `json:"job_id"`
	AgentID     string          `json:"agent_id"`
	RequestID   string          `json:"request_id"`
	ClientRef   string          `json:"client_ref"`
	Capability  string          `json:"capability"`
	Origin      json.RawMessage `json:"origin,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	State       string          `json:"state"`
	QueueSeq    int64           `json:"queue_seq"`
	CreatedAt   string          `json:"created_at"`
	StartedAt   string          `json:"started_at,omitempty"`
	FinishedAt  string          `json:"finished_at,omitempty"`
	ExecID      string          `json:"exec_id,omitempty"`
	Backend     string          `json:"backend,omitempty"`
	LogPath     string          `json:"log_path,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	ResultError string          `json:"result_error,omitempty"`
}

// toJobView mappt einen Store-Record; origin/payload werden als rohes
// JSON eingebettet (sie sind beim Anlegen kanonisiert und damit valide).
func toJobView(rec *store.JobRecord) jobView {
	v := jobView{
		JobID:      rec.JobID,
		AgentID:    rec.AgentID,
		RequestID:  rec.RequestID,
		ClientRef:  rec.ClientRef,
		Capability: rec.Capability,
		State:      rec.State,
		QueueSeq:   rec.QueueSeq,
		CreatedAt:  rec.CreatedAt,
		StartedAt:  rec.StartedAt,
		FinishedAt: rec.FinishedAt,
		ExecID:     rec.ExecID,
		Backend:    rec.Backend,
		LogPath:    rec.LogPath,
	}
	if rec.OriginJSON != "" {
		v.Origin = json.RawMessage(rec.OriginJSON)
	}
	if rec.PayloadJSON != "" {
		v.Payload = json.RawMessage(rec.PayloadJSON)
	}
	return v
}

// parseJobListFilter liest die Query-Parameter; kaputte Zahlen sind
// laute 400.
func parseJobListFilter(r *http.Request) (store.ListFilter, error) {
	var f store.ListFilter
	q := r.URL.Query()
	f.Status = q.Get("status")
	f.AgentID = q.Get("agent_id")
	f.Project = q.Get("project")
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return f, fmt.Errorf("limit %q ist keine ganze Zahl >= 1", raw)
		}
		f.Limit = n
	}
	if raw := q.Get("after_seq"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return f, fmt.Errorf("after_seq %q ist keine ganze Zahl >= 0", raw)
		}
		f.AfterSeq = n
	}
	return f, nil
}

// handleListJobs liefert die Queue gefiltert, FIFO ueber queue_seq.
func (a *API) handleListJobs(w http.ResponseWriter, r *http.Request) {
	f, err := parseJobListFilter(r)
	if err != nil {
		denyStatus(w, http.StatusBadRequest, "%v", err)
		return
	}
	jobs, err := a.st.List(f)
	if err != nil {
		denyStatus(w, http.StatusInternalServerError, "Job-Liste nicht lesbar: %v", err)
		return
	}
	out := make([]jobView, 0, len(jobs))
	for _, rec := range jobs {
		out = append(out, toJobView(rec))
	}
	writeJSON(w, http.StatusOK, out)
}

// outboxGrace ist die Gnadenfrist, die handleGetJob einer terminalen
// Outbox-Datei gibt, bevor sie "fehlt" meldet. Hintergrund (Fehlerprotokoll
// 30.12., rechner-a): beenden nagelt den Endzustand per CAS fest, BEVOR
// protokolliere Journal + Outbox schreibt — ein --wait-Poll kann genau in
// dieses Fenster fallen und sah state=done mit result_error. Der Endzustand
// ist schon wahr, das Ergebnis nur noch nicht sichtbar; deshalb kurz
// nachwarten, dann erst der laute Fehler.
var outboxGrace = 3 * time.Second

const outboxPoll = 25 * time.Millisecond

// readOutbox liest die Outbox-Datei eines terminalen Jobs; ist sie noch
// nicht da, gibt es bis outboxGrace eine kurze Gnadenfrist (Race-Fenster
// CAS -> WriteResult im Worker).
func (a *API) readOutbox(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, nil
	}
	deadline := time.Now().Add(outboxGrace)
	for {
		time.Sleep(outboxPoll)
		data2, err2 := os.ReadFile(path)
		if err2 == nil {
			return data2, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
	}
}

// handleGetJob liefert den Job; terminale Jobs bekommen den Inhalt ihrer
// Outbox-Datei als "result" eingebettet. Ein terminalem Job fehlt die
// Datei nicht still — sie erscheint dann als lautes "result_error"
// (nach auslaufender Gnadenfrist, siehe outboxGrace).
func (a *API) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := a.st.Get(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			denyStatus(w, http.StatusNotFound, "Job %q existiert nicht", id)
			return
		}
		denyStatus(w, http.StatusInternalServerError, "Job %q nicht lesbar: %v", id, err)
		return
	}
	view := toJobView(rec)
	if terminalStates[rec.State] {
		path := filepath.Join(a.w.OutboxDir(), rec.JobID+".json")
		data, err := a.readOutbox(path)
		if err != nil {
			view.ResultError = fmt.Sprintf("terminalem Job fehlt die Outbox-Datei %s: %v", path, err)
		} else {
			view.Result = json.RawMessage(data)
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// handleCancelJob bricht einen Job ueber den Worker ab (sup.Cancel auf
// dem laufenden Prozess). Unbekannte oder terminale Jobs: 404 laut.
// Antwort: {"cleanup":"<status>"}.
func (a *API) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cleanup, err := a.w.Cancel(id)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, worker.ErrNotCancellable):
			denyStatus(w, http.StatusNotFound, "Cancel %q abgelehnt: %v", id, err)
		default:
			denyStatus(w, http.StatusInternalServerError, "Cancel %q: %v", id, err)
		}
		return
	}
	a.logEvent("cancel", auth.AgentIDFrom(r), id, fmt.Sprintf("Cancel per API angefordert: cleanup=%s", cleanup))
	writeJSON(w, http.StatusOK, map[string]string{"cleanup": string(cleanup)})
}

// handleQueuePause stellt die Annahme neuer Jobs ein (laufende laufen
// zu Ende). POST — die Wirkung ist ein Zustandswechsel.
func (a *API) handleQueuePause(w http.ResponseWriter, r *http.Request) {
	a.w.Pause()
	a.logEvent("queue", auth.AgentIDFrom(r), "", "Queue pausiert per API")
	writeJSON(w, http.StatusOK, map[string]any{"paused": a.w.Paused()})
}

// handleQueueResume hebt die Pause wieder auf.
func (a *API) handleQueueResume(w http.ResponseWriter, r *http.Request) {
	a.w.Resume()
	a.logEvent("queue", auth.AgentIDFrom(r), "", "Queue fortgesetzt per API")
	writeJSON(w, http.StatusOK, map[string]any{"paused": a.w.Paused()})
}

// handleJournal liest das Ereignisprotokoll: GET
// /api/v1/journal?since=&actor_id=&limit=.
func (a *API) handleJournal(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			denyStatus(w, http.StatusBadRequest, "limit %q ist keine ganze Zahl >= 0", raw)
			return
		}
		limit = n
	}
	events, skipped, err := a.j.Query(q.Get("since"), q.Get("actor_id"), limit)
	if err != nil {
		denyStatus(w, http.StatusBadRequest, "Journal-Abfrage: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":  events,
		"skipped": skipped,
	})
}

// logEvent haelt API-Aktionen im Journal fest; ein kaputtes Journal dar
// die Aktion nicht kippen, meldet sie aber laut auf stderr.
func (a *API) logEvent(kind, actorID, jobID, detail string) {
	if err := a.j.Append(journal.Event{Kind: kind, ActorID: actorID, JobID: jobID, Detail: detail}); err != nil {
		fmt.Fprintf(os.Stderr, "api: Journal-Event %s (%s): %v\n", kind, jobID, err)
	}
}
