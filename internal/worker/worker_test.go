package worker

import (
	"context"
	"encoding/json"
	"errors"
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
)

// stubBackend ist ein supervisor.Backend, das nie gestartet wird: die
// Worker-Tests steuern Ergebnisse ueber Fake-Capabilities, nicht ueber
// echte Prozesse.
type stubBackend struct{}

func (stubBackend) Name() string              { return "stub" }
func (stubBackend) Available() (bool, string) { return true, "" }
func (stubBackend) Start(string, supervisor.ExecSpec) (*supervisor.Handle, error) {
	return nil, errors.New("stub: Start wird in Worker-Tests nicht gebraucht")
}
func (stubBackend) Wait(*supervisor.Handle) (int, error) { return 0, nil }
func (stubBackend) Cancel(*supervisor.Handle) supervisor.CleanupStatus {
	return supervisor.Verified
}
func (stubBackend) Cleanup(*supervisor.Handle) supervisor.CleanupStatus {
	return supervisor.Verified
}

type workerEnv struct {
	st     *store.Store
	reg    *registry.Registry
	j      *journal.Journal
	base   string // Daemon-Basis: logs/ und outbox/ liegen darunter.
	run    registry.RunCtx
	outbox string
}

func newWorkerEnv(t *testing.T) *workerEnv {
	t.Helper()
	base := t.TempDir()
	st, err := store.Open(filepath.Join(base, "diener.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	j := journal.New(filepath.Join(base, "journal", "journal.jsonl"))
	run := registry.RunCtx{
		Home:         base,
		AllowedRoots: []string{base},
		ScriptsDir:   filepath.Join(base, "capabilities", "scripts"),
		LogDir:       filepath.Join(base, "logs"),
		Sup:          stubBackend{},
		Journal:      j,
	}
	return &workerEnv{st: st, reg: registry.New(), j: j, base: base, run: run, outbox: filepath.Join(base, "outbox")}
}

// seed legt einen Job direkt im Store an — auch in Endzustaenden wie
// running (mit boot_id) fuer die Recovery-Tests.
func seed(t *testing.T, st *store.Store, jobID, agentID, capability, payload, state, bootID string) {
	t.Helper()
	r := &store.JobRecord{
		JobID:       jobID,
		AgentID:     agentID,
		RequestID:   "req-" + jobID,
		Capability:  capability,
		PayloadJSON: payload,
		State:       state,
		BootID:      bootID,
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	if _, _, conflict, err := st.CreateJobIdempotent(r, payload); err != nil || conflict {
		t.Fatalf("seed %s: %v (conflict=%v)", jobID, err, conflict)
	}
}

// waitForState pollt den Store, bis der Job den Wunschzustand erreicht hat.
func waitForState(t *testing.T, st *store.Store, jobID, want string) *store.JobRecord {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last *store.JobRecord
	var err error
	for time.Now().Before(deadline) {
		last, err = st.Get(jobID)
		if err == nil && last.State == want {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	state := "<unbekannt>"
	if last != nil {
		state = last.State
	}
	t.Fatalf("Job %s: State %q (erwartet %q), letzter Fehler: %v", jobID, state, want, err)
	return nil
}

func readResult(t *testing.T, env *workerEnv, jobID string) ResultView {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(env.outbox, jobID+".json"))
	if err != nil {
		t.Fatalf("outbox %s lesen: %v", jobID, err)
	}
	var got ResultView
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("outbox %s unmarshal: %v", jobID, err)
	}
	return got
}

func findEvent(t *testing.T, j *journal.Journal, kind, jobID string) journal.Event {
	t.Helper()
	events, skipped, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Journal-Query: %v", err)
	}
	if skipped != 0 {
		t.Errorf("Journal: %d kaputte Zeilen uebersprungen", skipped)
	}
	for _, e := range events {
		if e.Kind == kind && e.JobID == jobID {
			return e
		}
	}
	t.Fatalf("kein Journal-Event kind=%q job=%q", kind, jobID)
	return journal.Event{}
}

func expectPanic(t *testing.T, msg string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("%s: erwartete Panic, bekam keine", msg)
		}
	}()
	fn()
}

// gateCap signalisiert jeden Start und wartet dann auf release — so pruefen
// die Slots-Tests, dass nie mehr Jobs parallel laufen als Slots frei sind.
func gateCap(name string, started chan string, release <-chan struct{}) *registry.Capability {
	return &registry.Capability{
		Name:     name,
		Validate: func(json.RawMessage) error { return nil },
		Handle: func(raw json.RawMessage, _ registry.RunCtx) (*registry.Result, error) {
			var p struct {
				Tag string `json:"tag"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			started <- p.Tag
			<-release
			return &registry.Result{ExitCode: 0, Status: "done", Detail: "gelassen"}, nil
		},
	}
}

func staticCap(name string, res *registry.Result, err error) *registry.Capability {
	return &registry.Capability{
		Name:     name,
		Validate: func(json.RawMessage) error { return nil },
		Handle:   func(json.RawMessage, registry.RunCtx) (*registry.Result, error) { return res, err },
	}
}

// TestNewLoud: New erzwingt maxConcurrency >= 1 und nil-freie Abhaengig-
// keiten laut (Panic), legt die Outbox an und hat eine boot_id.
func TestNewLoud(t *testing.T) {
	env := newWorkerEnv(t)
	expectPanic(t, "maxConcurrency 0", func() { New(env.st, env.reg, stubBackend{}, env.j, env.run, 0) })
	expectPanic(t, "maxConcurrency -1", func() { New(env.st, env.reg, stubBackend{}, env.j, env.run, -1) })
	expectPanic(t, "nil store", func() { New(nil, env.reg, stubBackend{}, env.j, env.run, 1) })
	expectPanic(t, "nil registry", func() { New(env.st, nil, stubBackend{}, env.j, env.run, 1) })
	expectPanic(t, "nil backend", func() { New(env.st, env.reg, nil, env.j, env.run, 1) })
	expectPanic(t, "nil journal", func() { New(env.st, env.reg, stubBackend{}, nil, env.run, 1) })
	ohneLog := env.run
	ohneLog.LogDir = ""
	expectPanic(t, "leer LogDir", func() { New(env.st, env.reg, stubBackend{}, env.j, ohneLog, 1) })
	negTimeout := env.run
	negTimeout.DefaultTimeoutSec = -1
	expectPanic(t, "negativer DefaultTimeoutSec", func() { New(env.st, env.reg, stubBackend{}, env.j, negTimeout, 1) })

	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	if w.bootID == "" {
		t.Error("bootID ist leer")
	}
	if fi, err := os.Stat(env.outbox); err != nil || !fi.IsDir() {
		t.Errorf("outbox-Verzeichnis %q fehlt: %v", env.outbox, err)
	}
}

// TestNewTimeoutDefault (I-2): New fuellt run.DefaultTimeoutSec mit
// 3600, wenn es ungesetzt ist — sonst koennte ein Payload ohne
// timeout_sec forever blockieren. Ein expliziter Wert bleibt; negativ
// ist ein lauter Abbruch.
func TestNewTimeoutDefault(t *testing.T) {
	env := newWorkerEnv(t)
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1) // DefaultTimeoutSec=0
	if w.run.DefaultTimeoutSec != 3600 {
		t.Errorf("DefaultTimeoutSec = %d, wollen 3600", w.run.DefaultTimeoutSec)
	}
	run := env.run
	run.DefaultTimeoutSec = 60
	w2 := New(env.st, env.reg, stubBackend{}, env.j, run, 1)
	if w2.run.DefaultTimeoutSec != 60 {
		t.Errorf("DefaultTimeoutSec = %d, wollen 60 (explizit)", w2.run.DefaultTimeoutSec)
	}
}

// TestPauseResume (I-3): Paused nimmt die Pumpe nichts an (auch nicht
// ueber mehrere Ticks); laufende Jobs endeden weiter; nach Resume wird
// die Warteschlange wieder angenommen.
func TestPauseResume(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 8)
	release := make(chan struct{})
	if err := env.reg.Register(gateCap("gate", started, release)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	seed(t, env.st, "j-1", "agent-1", "gate", `{"tag":"j-1"}`, "queued", "")
	seed(t, env.st, "j-2", "agent-1", "gate", `{"tag":"j-2"}`, "queued", "")
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 2)

	// Phase 1: Pause von vornherein — zwei Pump-Laeufe nehmen nichts an.
	w.Pause()
	if !w.Paused() {
		t.Error("Paused() = false nach Pause()")
	}
	w.pump()
	w.pump()
	for _, id := range []string{"j-1", "j-2"} {
		rec, err := env.st.Get(id)
		if err != nil {
			t.Fatalf("%s lesen: %v", id, err)
		}
		if rec.State != "queued" {
			t.Errorf("%s State = %q — in der Pause darf nichts angenommen werden", id, rec.State)
		}
	}

	// Phase 2: Resume — beide Jobs werden angenommen und laufen.
	w.Resume()
	if w.Paused() {
		t.Error("Paused() = true nach Resume()")
	}
	w.pump()
	gesehen := map[string]bool{}
	for len(gesehen) < 2 {
		gesehen[<-started] = true
	}

	// Phase 3: Pause bei laufenden Jobs — neue Jobs werden nicht
	// angenommen, die laufenden endeden von selbst.
	w.Pause()
	seed(t, env.st, "j-3", "agent-1", "gate", `{"tag":"j-3"}`, "queued", "")
	w.pump()
	rec3, err := env.st.Get("j-3")
	if err != nil {
		t.Fatalf("j-3 lesen: %v", err)
	}
	if rec3.State != "queued" {
		t.Errorf("j-3 State = %q — in der Pause darf nichts angenommen werden", rec3.State)
	}
	close(release)
	waitForState(t, env.st, "j-1", "done")
	waitForState(t, env.st, "j-2", "done") // laufen auch in der Pause zu Ende

	// Phase 4: Resume — j-3 wird angenommen und beendet.
	w.Resume()
	w.pump()
	<-started // j-3
	waitForState(t, env.st, "j-3", "done")
}

// TestStartupInterrupts: eigene BootID -> interrupted (Journal + Outbox,
// ohne Auto-Requeue); fremde BootID -> Reaper faellt sie auf failed;
// queued bleibt queued.
func TestStartupInterrupts(t *testing.T) {
	env := newWorkerEnv(t)
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	seed(t, env.st, "j-eigen", "agent-1", "gibts", "{}", "running", w.bootID)
	seed(t, env.st, "j-fremd", "agent-1", "gibts", "{}", "running", "fremd-boot")
	seed(t, env.st, "j-queued", "agent-1", "gibts", "{}", "queued", "")

	if err := w.Startup(); err != nil {
		t.Fatalf("Startup: %v", err)
	}

	waitForState(t, env.st, "j-eigen", "interrupted")
	waitForState(t, env.st, "j-fremd", "failed") // Reaper: fremde boot_id, kein Handle.

	ev := findEvent(t, env.j, "interrupted", "j-eigen")
	if ev.ActorID != "agent-1" {
		t.Errorf("Journal-Event ActorID = %q, wollen agent-1", ev.ActorID)
	}
	if !strings.Contains(ev.Detail, "cleanup=") {
		t.Errorf("Journal-Event nennt den Cleanup-Status nicht: %q", ev.Detail)
	}
	eig := readResult(t, env, "j-eigen")
	if eig.Status != "interrupted" {
		t.Errorf("outbox Status = %q, wollen interrupted", eig.Status)
	}
	if !strings.HasPrefix(eig.Detail, "daemon neu gestartet, Lauf nicht uebernommen") {
		t.Errorf("outbox Detail = %q", eig.Detail)
	}
	// Der Seed hat keine Prozess-Spalten: kein Prozess, kein Kill.
	if eig.Cleanup != "no_process" {
		t.Errorf("outbox Cleanup = %q, wollen no_process", eig.Cleanup)
	}
	if !strings.Contains(eig.Detail, "cleanup=no_process") {
		t.Errorf("outbox Detail nennt den Cleanup-Status nicht: %q", eig.Detail)
	}
	fremd := readResult(t, env, "j-fremd")
	if !strings.Contains(fremd.Detail, "running ohne laufenden Handle") {
		t.Errorf("outbox Detail des Reaper-Jobs = %q", fremd.Detail)
	}

	// Kein Auto-Requeue: queued bleibt queued, der Reaper faesst es nicht an.
	rec, err := env.st.Get("j-queued")
	if err != nil {
		t.Fatalf("j-queued lesen: %v", err)
	}
	if rec.State != "queued" {
		t.Errorf("j-queued State = %q — wollen queued (kein Auto-Requeue)", rec.State)
	}
}

// TestReaperOrphans: running-Jobs ohne In-Memory-Handle werden als failed
// protokolliert; Jobs mit Handle bleiben unangetastet; ein zweiter Lauf
// findet nichts mehr.
func TestReaperOrphans(t *testing.T) {
	env := newWorkerEnv(t)
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	seed(t, env.st, "j-lebendig", "agent-1", "gibts", "{}", "running", "boot-x")
	seed(t, env.st, "j-verwaist", "agent-1", "gibts", "{}", "running", "boot-x")
	// In-Memory-Handle vortaeuschen: j-lebendig laeuft in diesem Worker.
	w.mu.Lock()
	w.running["j-lebendig"] = &liveJob{}
	w.mu.Unlock()

	if err := w.Reaper(); err != nil {
		t.Fatalf("Reaper: %v", err)
	}

	rec, err := env.st.Get("j-lebendig")
	if err != nil {
		t.Fatalf("j-lebendig lesen: %v", err)
	}
	if rec.State != "running" {
		t.Errorf("j-lebendig State = %q — laufender Job darf nicht angefasst werden", rec.State)
	}
	waitForState(t, env.st, "j-verwaist", "failed")
	got := readResult(t, env, "j-verwaist")
	if got.Status != "failed" {
		t.Errorf("outbox Status = %q, wollen failed", got.Status)
	}
	findEvent(t, env.j, "job_done", "j-verwaist")
	if err := w.Reaper(); err != nil {
		t.Errorf("zweiter Reaper-Lauf: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.outbox, "j-lebendig.json")); !os.IsNotExist(err) {
		t.Errorf("laufender Job bekam Outbox-Datei: %v", err)
	}
}

// TestSerialSlots: bei maxConcurrency=1 laufen zwei queued-Jobs nie
// parallel — der zweite wartet, bis der erste durch ist.
func TestSerialSlots(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 4)
	release := make(chan struct{})
	if err := env.reg.Register(gateCap("gate", started, release)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	seed(t, env.st, "j-1", "agent-1", "gate", `{"tag":"j-1"}`, "queued", "")
	seed(t, env.st, "j-2", "agent-1", "gate", `{"tag":"j-2"}`, "queued", "")

	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	if tag := <-started; tag != "j-1" {
		t.Fatalf("erster Job ist %q — FIFO ueber queue_seq erwartet", tag)
	}
	// Ein voller Tick: mit maxConcurrency=1 darf j-2 nicht geclaimt werden.
	time.Sleep(1300 * time.Millisecond)
	rec, err := env.st.Get("j-2")
	if err != nil {
		t.Fatalf("j-2 lesen: %v", err)
	}
	if rec.State != "queued" {
		t.Fatalf("j-2 State %q — mit maxConcurrency=1 darf nur einer laufen", rec.State)
	}

	close(release)
	waitForState(t, env.st, "j-1", "done")
	waitForState(t, env.st, "j-2", "done")
	cancel()
	<-done
}

// TestParallelSlots: bei maxConcurrency=2 laufen hoechstens zwei Jobs
// parallel; der dritte wartet auf den naechsten Tick.
func TestParallelSlots(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 8)
	release := make(chan struct{})
	var mu sync.Mutex
	aktiv, maxAktiv := 0, 0
	gate := &registry.Capability{
		Name:     "gate2",
		Validate: func(json.RawMessage) error { return nil },
		Handle: func(raw json.RawMessage, _ registry.RunCtx) (*registry.Result, error) {
			var p struct {
				Tag string `json:"tag"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			aktiv++
			if aktiv > maxAktiv {
				maxAktiv = aktiv
			}
			mu.Unlock()
			started <- p.Tag
			<-release
			mu.Lock()
			aktiv--
			mu.Unlock()
			return &registry.Result{ExitCode: 0, Status: "done"}, nil
		},
	}
	if err := env.reg.Register(gate); err != nil {
		t.Fatalf("Register: %v", err)
	}
	for _, id := range []string{"j-1", "j-2", "j-3"} {
		seed(t, env.st, id, "agent-1", "gate2", `{"tag":"`+id+`"}`, "queued", "")
	}

	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	gesehen := map[string]bool{}
	for len(gesehen) < 2 {
		gesehen[<-started] = true
	}
	time.Sleep(1300 * time.Millisecond)
	rec, err := env.st.Get("j-3")
	if err != nil {
		t.Fatalf("j-3 lesen: %v", err)
	}
	if rec.State != "queued" {
		t.Fatalf("j-3 State %q — dritter Job darf bei zwei vollen Slots nicht laufen", rec.State)
	}

	close(release)
	for _, id := range []string{"j-1", "j-2", "j-3"} {
		waitForState(t, env.st, id, "done")
	}
	cancel()
	<-done

	mu.Lock()
	mx := maxAktiv
	mu.Unlock()
	if mx != 2 {
		t.Errorf("max parallel gestartete Jobs = %d, wollen 2", mx)
	}
}

// TestRunCancel: bei Context-Cancel wird nichts mehr geclaimt; laufende
// Goroutinen werden zu Ende erwartet; die Warteschlange bleibt unangetastet.
func TestRunCancel(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 4)
	release := make(chan struct{})
	if err := env.reg.Register(gateCap("gate", started, release)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	seed(t, env.st, "j-1", "agent-1", "gate", `{"tag":"j-1"}`, "queued", "")
	seed(t, env.st, "j-2", "agent-1", "gate", `{"tag":"j-2"}`, "queued", "")

	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	<-started // j-1 laeuft und blockiert.
	cancel()
	select {
	case <-done:
		t.Fatal("Run kam zurueck, obwohl j-1 noch lief — Goroutinen muessen fertig werden")
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run kam nach Cancel und Job-Ende nicht zurueck")
	}

	rec, err := env.st.Get("j-2")
	if err != nil {
		t.Fatalf("j-2 lesen: %v", err)
	}
	if rec.State != "queued" {
		t.Errorf("j-2 State %q — nach Cancel wird nicht mehr geclaimt", rec.State)
	}
	waitForState(t, env.st, "j-1", "done")
}

// TestResultMapping: ExitCode-0 -> done, sonst failed; ein von der
// Capability gesetzter Status (z. B. timeout) wird durchgereicht;
// nicht-verifiziertes Cleanup wird niemals verschluckt.
func TestResultMapping(t *testing.T) {
	faelle := []struct {
		name        string
		res         *registry.Result
		err         error
		wantState   string // Store-Zustand
		wantStatus  string // Outbox-Status (leer = wantState)
		wantExit    int
		wantDetail  string // muss vorkommen (leer = nicht geprueft)
		verboten    string // darf NICHT vorkommen
		wantCleanup string
	}{
		{"done", &registry.Result{ExitCode: 0, Status: "done", Detail: "alles gut"}, nil, "done", "", 0, "alles gut", "cleanup:", ""},
		{"failed_per_exitcode", &registry.Result{ExitCode: 3, Detail: "Exit-Code 3"}, nil, "failed", "", 3, "Exit-Code 3", "", ""},
		// Vertragsfix 27.12.: timeout ist ein eigener terminaler
		// Store-Zustand (README verspricht done/failed/timeout/
		// cancelled/interrupted) — nicht mehr als failed getarnt.
		{"timeout", &registry.Result{ExitCode: 137, Status: "timeout", Detail: "Timeout nach 5s", Cleanup: supervisor.Unverified}, nil, "timeout", "timeout", 137, "cleanup: unverified", "", "unverified"},
		{"cleanup_failed_sichtbar", &registry.Result{ExitCode: 0, Status: "done", Detail: "gut", Cleanup: supervisor.Failed}, nil, "done", "", 0, "cleanup: failed", "", "failed"},
		{"cleanup_verified", &registry.Result{ExitCode: 0, Status: "done", Detail: "gut", Cleanup: supervisor.Verified}, nil, "done", "", 0, "", "cleanup:", "verified"},
		{"cancelled", &registry.Result{ExitCode: 0, Status: "cancelled", Detail: "abgebrochen"}, nil, "cancelled", "", 0, "abgebrochen", "", ""},
		{"ungueltiger_status", &registry.Result{ExitCode: 0, Status: "quark"}, nil, "failed", "", -1, "ungueltigen Status", "", ""},
		{"handle_fehler", nil, errors.New("Start kaputt"), "failed", "", -1, "Start kaputt", "", ""},
	}
	for _, f := range faelle {
		t.Run(f.name, func(t *testing.T) {
			env := newWorkerEnv(t)
			if err := env.reg.Register(staticCap("testcap", f.res, f.err)); err != nil {
				t.Fatalf("Register: %v", err)
			}
			seed(t, env.st, "j-1", "agent-1", "testcap", `{"argv":["x"]}`, "queued", "")
			w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
			w.pump()
			waitForState(t, env.st, "j-1", f.wantState)
			wantStatus := f.wantStatus
			if wantStatus == "" {
				wantStatus = f.wantState
			}
			got := readResult(t, env, "j-1")
			if got.Status != wantStatus {
				t.Errorf("outbox Status = %q, wollen %q", got.Status, wantStatus)
			}
			if got.ExitCode != f.wantExit {
				t.Errorf("outbox ExitCode = %d, wollen %d", got.ExitCode, f.wantExit)
			}
			if f.wantDetail != "" && !strings.Contains(got.Detail, f.wantDetail) {
				t.Errorf("outbox Detail = %q, soll %q enthalten", got.Detail, f.wantDetail)
			}
			if f.verboten != "" && strings.Contains(got.Detail, f.verboten) {
				t.Errorf("outbox Detail = %q, soll %q nicht enthalten", got.Detail, f.verboten)
			}
			if f.wantCleanup != "" && got.Cleanup != f.wantCleanup {
				t.Errorf("outbox Cleanup = %q, wollen %q", got.Cleanup, f.wantCleanup)
			}
			ev := findEvent(t, env.j, "job_done", "j-1")
			if ev.ActorID != "agent-1" {
				t.Errorf("Journal ActorID = %q, wollen agent-1", ev.ActorID)
			}
			if !strings.Contains(ev.Detail, "status="+wantStatus) {
				t.Errorf("Journal Detail = %q, soll status=%q enthalten", ev.Detail, wantStatus)
			}
		})
	}
}

// TestUnknownCap: eine nicht registrierte Capability fuehrt zu failed,
// das Detail nennt sie beim Namen.
func TestUnknownCap(t *testing.T) {
	env := newWorkerEnv(t)
	seed(t, env.st, "j-1", "agent-1", "gibts_nicht", `{}`, "queued", "")
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	w.pump()
	waitForState(t, env.st, "j-1", "failed")
	got := readResult(t, env, "j-1")
	if got.Status != "failed" {
		t.Errorf("outbox Status = %q, wollen failed", got.Status)
	}
	if !strings.Contains(got.Detail, "gibts_nicht") {
		t.Errorf("outbox Detail = %q — nennt die Capability nicht", got.Detail)
	}
	findEvent(t, env.j, "job_done", "j-1")
}

// TestOutboxAtomic: WriteResult schreibt atomar (tmp+rename), ueberschreibt
// sauber und bleibt laut bei Fehlern.
func TestOutboxAtomic(t *testing.T) {
	base := t.TempDir()
	v := ResultView{Status: "done", ExitCode: 0, Detail: "gut", Cleanup: "verified", LogPath: "/tmp/j.log", FinishedAt: "2026-12-21T10:00:00Z"}
	if err := WriteResult(base, "j-1", v); err != nil {
		t.Fatalf("WriteResult: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(base, "j-1.json"))
	if err != nil {
		t.Fatalf("Lesen: %v", err)
	}
	var got ResultView
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got != v {
		t.Errorf("Rueckweg = %+v, wollen %+v", got, v)
	}

	// Ueberschreiben: gleiche Datei, neuer Inhalt.
	v2 := ResultView{Status: "failed", ExitCode: 1, Detail: "kaputt", FinishedAt: "2026-12-21T10:05:00Z"}
	if err := WriteResult(base, "j-1", v2); err != nil {
		t.Fatalf("WriteResult 2: %v", err)
	}
	data, err = os.ReadFile(filepath.Join(base, "j-1.json"))
	if err != nil {
		t.Fatalf("Lesen 2: %v", err)
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal 2: %v", err)
	}
	if got.Status != "failed" {
		t.Errorf("Status nach Ueberschreiben = %q, wollen failed", got.Status)
	}

	// Keine Temp-Rueckstaende.
	eintraege, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(eintraege) != 1 || eintraege[0].Name() != "j-1.json" {
		t.Errorf("outbox-Verzeichnis unsauber: %v", eintraege)
	}

	// Laute Fehler: leere jobID und blockiertes Verzeichnis.
	if err := WriteResult(base, "", v); err == nil {
		t.Error("leere jobID: erwarteten Fehler bekommen")
	}
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("blocker schreiben: %v", err)
	}
	if err := WriteResult(filepath.Join(blocker, "outbox"), "j-2", v); err == nil {
		t.Error("blockiertes Verzeichnis: erwarteten Fehler bekommen")
	}
}
