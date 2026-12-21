package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
)

// restartCap registriert eine self_restart-Attrappe: sie ruft exakt wie
// das Original RunCtx.SelfRestart auf (das blockiert bis zum Drain-Ende)
// und liefert dann done mit dem Detail.
func restartCap(name string, drainSec *int, reason string) *registry.Capability {
	return &registry.Capability{
		Name:     name,
		Validate: func(json.RawMessage) error { return nil },
		Handle: func(_ json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			sec := 30
			if drainSec != nil {
				sec = *drainSec
			}
			drained, note, err := run.SelfRestart(run.JobID, reason, sec)
			if err != nil {
				return nil, err
			}
			detail, _ := json.Marshal(map[string]any{"reason": reason, "drained": drained, "hinweis": note})
			return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
		},
	}
}

// restartHook Recorder fuer den Exit-Hook.
type restartHook struct {
	mu      sync.Mutex
	reason  string
	drained int
	note    string
	fired   int
}

func (h *restartHook) set(w *Worker) {
	w.SetShutdown(func(reason string, drained int, note string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.fired++
		h.reason, h.drained, h.note = reason, drained, note
	})
}

func (h *restartHook) snapshot() (int, string, int, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fired, h.reason, h.drained, h.note
}

// TestSelfRestartDrainVorExit: zwei laufende (blockierte) Jobs enden,
// BEVOR der Exit-Hook feuert; das eigene Ergebnis (status done,
// Detail mit reason und drained) steht ZUERST in der Outbox; das
// Journal nennt Akteur und Grund; ein queued-Job bleibt queued.
func TestSelfRestartDrainVorExit(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 8)
	release := make(chan struct{})
	if err := env.reg.Register(gateCap("blocker", started, release)); err != nil {
		t.Fatalf("Register blocker: %v", err)
	}
	if err := env.reg.Register(restartCap("self_restart", nil, "update")); err != nil {
		t.Fatalf("Register self_restart: %v", err)
	}
	seed(t, env.st, "j-1", "agent-1", "blocker", `{"tag":"j-1"}`, "queued", "")
	seed(t, env.st, "j-2", "agent-1", "blocker", `{"tag":"j-2"}`, "queued", "")
	seed(t, env.st, "j-rs", "agent-1", "self_restart", `{}`, "queued", "")
	seed(t, env.st, "j-queued", "agent-1", "blocker", `{"tag":"j-queued"}`, "queued", "")

	hook := &restartHook{}
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 3)
	hook.set(w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	// Drei Slots: j-1, j-2, j-rs laufen parallel; j-rs pausiert die
	// Annahme und drainiert j-1/j-2. Die Blocker melden sich (j-rs
	// blockiert intern im Drain).
	gesehen := map[string]bool{}
	for len(gesehen) < 2 {
		gesehen[<-started] = true
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := env.st.Get("j-rs"); err == nil && rec.State == "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Blocker freigeben — der Drain endet, der Hook feuert.
	close(release)
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if n, _, _, _ := hook.snapshot(); n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	fired, reason, drained, note := hook.snapshot()
	if fired != 1 {
		t.Fatalf("Hook %d-mal gefeuert, wollen genau 1", fired)
	}
	if reason != "update" {
		t.Errorf("Hook reason = %q, wollen update", reason)
	}
	if drained != 2 {
		t.Errorf("Hook drained = %d, wollen 2 (j-1 und j-2)", drained)
	}
	if note != "" {
		t.Errorf("Hook note = %q, wollen leer (Drain war rechtzeitig)", note)
	}

	// Outbox-vor-Exit-Reihenfolge: die Outbox-Datei des anfordernden
	// Jobs existiert beim Hook-Aufruf (der Recorder prueft sie gegen
	// den Zeitpunkt — hier nachtraeglich verifizierbar, weil der Hook
	// nicht exitet): Status done, Detail nennt reason und drained.
	got := readResult(t, env, "j-rs")
	if got.Status != "done" {
		t.Errorf("outbox Status = %q, wollen done", got.Status)
	}
	if !strings.Contains(got.Detail, `"reason":"update"`) || !strings.Contains(got.Detail, `"drained":2`) {
		t.Errorf("outbox Detail = %q — reason/drained fehlen", got.Detail)
	}
	findEvent(t, env.j, "self_restart", "j-rs")
	ev := findEvent(t, env.j, "self_restart", "j-rs")
	if ev.ActorID != "agent-1" {
		t.Errorf("Journal ActorID = %q, wollen agent-1", ev.ActorID)
	}
	if !strings.Contains(ev.Detail, "reason=update") {
		t.Errorf("Journal Detail = %q, soll reason=update enthalten", ev.Detail)
	}
	findEvent(t, env.j, "job_done", "j-rs")

	// queued bleibt queued: die Pause liess nichts mehr annehmen.
	rec, err := env.st.Get("j-queued")
	if err != nil {
		t.Fatalf("j-queued lesen: %v", err)
	}
	if rec.State != "queued" {
		t.Errorf("j-queued State = %q, wollen queued (Annahme gestoppt)", rec.State)
	}
}

// TestSelfRestartDrainTimeout: drain_sec abgelaufen — der Hook feuert
// trotzdem, mit drained=0 und lauter note.
func TestSelfRestartDrainTimeout(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 8)
	release := make(chan struct{})
	if err := env.reg.Register(gateCap("blocker", started, release)); err != nil {
		t.Fatalf("Register blocker: %v", err)
	}
	ds := 1
	if err := env.reg.Register(restartCap("self_restart", &ds, "wartung")); err != nil {
		t.Fatalf("Register self_restart: %v", err)
	}
	seed(t, env.st, "j-1", "agent-1", "blocker", `{"tag":"j-1"}`, "queued", "")
	seed(t, env.st, "j-2", "agent-1", "blocker", `{"tag":"j-2"}`, "queued", "")
	seed(t, env.st, "j-rs", "agent-1", "self_restart", `{}`, "queued", "")

	hook := &restartHook{}
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 3)
	hook.set(w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	gesehen := map[string]bool{}
	for len(gesehen) < 2 {
		gesehen[<-started] = true
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if n, _, _, _ := hook.snapshot(); n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	fired, _, drained, note := hook.snapshot()
	if fired != 1 {
		t.Fatalf("Hook %d-mal gefeuert, wollen genau 1", fired)
	}
	if drained != 0 {
		t.Errorf("Hook drained = %d, wollen 0 (kein Job wurde drainiert)", drained)
	}
	if !strings.Contains(note, "abgelaufen") {
		t.Errorf("Hook note = %q, soll abgelaufen nennen", note)
	}
	close(release) // Blocker loslassen, damit die Goroutinen enden.
	waitForState(t, env.st, "j-1", "done")
	waitForState(t, env.st, "j-2", "done")
	if _, err := os.Stat(filepath.Join(env.outbox, "j-rs.json")); err != nil {
		t.Errorf("outbox j-rs fehlt: %v", err)
	}
}

// TestRequestSelfRestartGrenzen: drain_sec 0 und 301 sind laute
// Ablehnungen; ohne jobID ebenso.
func TestRequestSelfRestartGrenzen(t *testing.T) {
	env := newWorkerEnv(t)
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	for _, ds := range []int{0, 301, -1} {
		if _, _, err := w.RequestSelfRestart("j-1", "x", ds); err == nil || !strings.Contains(err.Error(), "erlaubt ist 1..300") {
			t.Errorf("drain_sec=%d: %v, soll laut ablehnen", ds, err)
		}
	}
	if _, _, err := w.RequestSelfRestart("", "x", 30); err == nil {
		t.Error("leere jobID: erwarteten Fehler bekommen")
	}
}

// journalEnthaelt prueft, ob IRGENDEIN Event (kind, job) den Text im
// Detail traegt — der Abbruch-Eintrag kommt NACH dem Einleitungs-Eintrag,
// findEvent liefert aber nur den ersten.
func journalEnthaelt(t *testing.T, j *journal.Journal, kind, jobID, text string) bool {
	t.Helper()
	events, _, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Journal-Query: %v", err)
	}
	for _, e := range events {
		if e.Kind == kind && e.JobID == jobID && strings.Contains(e.Detail, text) {
			return true
		}
	}
	return false
}

// TestSelfRestartCancelWaehrendDrain (Fix-Runde Task 18): der anfordernde
// Job wird WAEHREND des Drains abgebrochen — ein Escape-Pfad, der frueher
// nie fireSelfRestart erreichte und den Daemon stilllegte (Pause fuer
// immer, zweiter self_restart abgelehnt). Jetzt: lauter Abbruch-Journal-
// Eintrag, Pause aufgehoben, Plan verworfen, KEIN Exit — der Daemon
// nimmt gleich wieder Arbeit an.
func TestSelfRestartCancelWaehrendDrain(t *testing.T) {
	env := newWorkerEnv(t)
	started := make(chan string, 8)
	release := make(chan struct{})
	if err := env.reg.Register(gateCap("blocker", started, release)); err != nil {
		t.Fatalf("Register blocker: %v", err)
	}
	if err := env.reg.Register(restartCap("self_restart", nil, "update")); err != nil {
		t.Fatalf("Register self_restart: %v", err)
	}
	if err := env.reg.Register(staticCap("nach", &registry.Result{ExitCode: 0, Status: "done", Detail: "nach dem Abbruch"}, nil)); err != nil {
		t.Fatalf("Register nach: %v", err)
	}
	seed(t, env.st, "j-1", "agent-1", "blocker", `{"tag":"j-1"}`, "queued", "")
	seed(t, env.st, "j-rs", "agent-1", "self_restart", `{}`, "queued", "")

	hook := &restartHook{}
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 2)
	hook.set(w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	// j-1 blockiert, j-rs ist im Drain (Pause aktiv) — j-rs sendet
	// nichts auf started, die Pause ist das Signal fuer seinen Eintritt.
	<-started
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if w.Paused() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !w.Paused() {
		t.Fatal("Pause nie gesetzt — j-rs kam nicht in den Drain")
	}

	// Jetzt einen neuen Job seeden: er bleibt queued, solange die
	// Pause haengt — spaeter soll er durchlaufen (Daemon lebt).
	seed(t, env.st, "j-nach", "agent-1", "nach", `{}`, "queued", "")

	// Cancel des anfordernden Jobs mitten im Drain.
	if _, err := w.Cancel("j-rs"); err != nil {
		t.Fatalf("Cancel j-rs: %v", err)
	}
	close(release) // Drain beenden

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := env.st.Get("j-rs"); err == nil && rec.State == "cancelled" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	waitForState(t, env.st, "j-rs", "cancelled")

	if fired, _, _, _ := hook.snapshot(); fired != 0 {
		t.Fatalf("Hook %d-mal gefeuert, wollen 0 (Abbruch, kein Exit)", fired)
	}
	ev := findEvent(t, env.j, "self_restart", "j-rs")
	if ev.ActorID != "agent-1" {
		t.Errorf("Journal ActorID = %q, wollen agent-1", ev.ActorID)
	}
	if !journalEnthaelt(t, env.j, "self_restart", "j-rs", "abgebrochen") {
		t.Error("Journal soll einen Abbruch-Eintrag fuer j-rs enthalten")
	}
	if w.Paused() {
		t.Error("Pause steht noch — der Daemon duerfte nicht mehr pausiert sein")
	}
	// Der Daemon nimmt wieder Arbeit an: j-nach laeuft durch.
	waitForState(t, env.st, "j-nach", "done")
	if _, _, err := w.RequestSelfRestart("j-nach", "zweiter versuch", 1); err != nil {
		t.Errorf("zweiter self_restart abgelehnt (%v) — der Plan muss verworfen sein", err)
	}
}

// panicSelfRestartCap ruft SelfRestart und panict dann — der
// Panic-Escape-Pfad aus dem recover-Defer von execute.
func panicSelfRestartCap(name string, reason string) *registry.Capability {
	return &registry.Capability{
		Name:     name,
		Validate: func(json.RawMessage) error { return nil },
		Handle: func(_ json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			if _, _, err := run.SelfRestart(run.JobID, reason, 1); err != nil {
				return nil, err
			}
			panic("boom")
		},
	}
}

// TestSelfRestartPanic (Fix-Runde Task 18): die Faehigkeit panict nach
// der Restart-Anforderung — frueher blieb w.restart gesetzt und die
// Pause ewig stehen. Jetzt: lauter Abbruch, kein Exit, Daemon lebt.
func TestSelfRestartPanic(t *testing.T) {
	env := newWorkerEnv(t)
	if err := env.reg.Register(panicSelfRestartCap("self_restart", "panik-test")); err != nil {
		t.Fatalf("Register self_restart: %v", err)
	}
	if err := env.reg.Register(staticCap("nach", &registry.Result{ExitCode: 0, Status: "done", Detail: "nach der Panik"}, nil)); err != nil {
		t.Fatalf("Register nach: %v", err)
	}
	seed(t, env.st, "j-rs", "agent-1", "self_restart", `{}`, "queued", "")

	hook := &restartHook{}
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 2)
	hook.set(w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	waitForState(t, env.st, "j-rs", "failed")

	if fired, _, _, _ := hook.snapshot(); fired != 0 {
		t.Fatalf("Hook %d-mal gefeuert, wollen 0 (Abbruch, kein Exit)", fired)
	}
	if !journalEnthaelt(t, env.j, "self_restart", "j-rs", "abgebrochen") {
		t.Errorf("Journal soll einen Abbruch-Eintrag fuer j-rs enthalten")
	}
	if w.Paused() {
		t.Error("Pause steht noch — der Daemon duerfte nicht mehr pausiert sein")
	}
	seed(t, env.st, "j-nach", "agent-1", "nach", `{}`, "queued", "")
	waitForState(t, env.st, "j-nach", "done")
}

// TestSelfRestartOutboxGate (Fix-Runde Task 18): der Outbox-Schrieb des
// eigenen Ergebnisses schlaegt dauerhaft fehl (das Outbox-Verzeichnis
// wurde durch eine Datei ersetzt) — der Exit-Hook feuert NICHT, der
// Abbruch steht laut im Journal, die Pause ist aufgehoben und der Daemon
// nimmt weiter Arbeit an. Kein Ergebnis geht durch einen Exit verloren.
func TestSelfRestartOutboxGate(t *testing.T) {
	env := newWorkerEnv(t)
	if err := env.reg.Register(restartCap("self_restart", nil, "update")); err != nil {
		t.Fatalf("Register self_restart: %v", err)
	}
	if err := env.reg.Register(staticCap("nach", &registry.Result{ExitCode: 0, Status: "done", Detail: "nach dem Gate"}, nil)); err != nil {
		t.Fatalf("Register nach: %v", err)
	}
	seed(t, env.st, "j-rs", "agent-1", "self_restart", `{}`, "queued", "")

	hook := &restartHook{}
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 2)
	hook.set(w)
	// Outbox laehmt: Verzeichnis weg, stattdessen eine Datei — jeder
	// WriteResult (MkdirAll/CreateTemp) schlaegt fehl, bis der Test es
	// wieder freigibt.
	if err := os.RemoveAll(env.outbox); err != nil {
		t.Fatalf("outbox entfernen: %v", err)
	}
	if err := os.WriteFile(env.outbox, []byte("blockiert\n"), 0o644); err != nil {
		t.Fatalf("outbox-Datei anlegen: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(env.outbox) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	// Das Gate wartet 3 Versuche mit 1 s Abstand — groszuegig warten,
	// bis der Abbruch laut im Journal steht.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		events, _, err := env.j.Query("", "", 0)
		if err != nil {
			t.Fatalf("Journal-Query: %v", err)
		}
		abgebrochen := false
		for _, e := range events {
			if e.Kind == "self_restart" && e.JobID == "j-rs" && strings.Contains(e.Detail, "nicht fluechtlingsfest") {
				abgebrochen = true
			}
		}
		if abgebrochen {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !journalEnthaelt(t, env.j, "self_restart", "j-rs", "nicht fluechtlingsfest") {
		t.Error("Journal soll den lauten Gate-Abbruch fuer j-rs enthalten")
	}

	if fired, _, _, _ := hook.snapshot(); fired != 0 {
		t.Fatalf("Hook %d-mal gefeuert, wollen 0 (Ergebnis nicht fluechtlingsfest)", fired)
	}
	if w.Paused() {
		t.Error("Pause steht noch — der Daemon duerfte nicht mehr pausiert sein")
	}
	// Daemon lebt: Outbox freigeben, dann laeuft der naechste Job durch.
	if err := os.RemoveAll(env.outbox); err != nil {
		t.Fatalf("outbox-Blocker entfernen: %v", err)
	}
	seed(t, env.st, "j-nach", "agent-1", "nach", `{}`, "queued", "")
	waitForState(t, env.st, "j-nach", "done")
}
