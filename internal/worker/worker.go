// Package worker ist die Arbeits-Pumpe des Agenten-Dieners: sie nimmt
// queued-Jobs der Reihe nach (FIFO ueber queue_seq) an, liefert sie an die
// registrierten Faehigkeiten und macht jedes Ergebnis laut — im Journal
// (Kind interrupted/job_done) und als Outbox-Datei outbox/<job_id>.json.
//
// Grundsaetze:
//   - Laute Fehler: kein Claim, kein Endzustand und keine Datei geht still
//     verloren; Fehler nennen Job und konkrete Ursache.
//   - CAS ueberall: Zustandswechsel laufen nur als Compare-and-Swap
//     (queued->running beim Annehmen, running->Ende beim Beenden).
//   - Kein Auto-Requeue: ein beim Daemon-Tod laufender Job wird als
//     interrupted gemeldet; der Agent entscheidet (Nutzerentscheidung:
//     laute Fehler, keine versteckten Wiederholungen).
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/store"
	"agenten-diener/internal/supervisor"
)

// tickInterval ist der Rhythmus der An-Schleife: jede Sekunde wird
// geprueft, ob freie Slots und queued-Jobs zusammenkommen.
const tickInterval = time.Second

// resultStatusZustand bildet die von einer Faehigkeit reporteten Status
// (registry.Result.Status: done|failed|timeout|cancelled) auf den
// State-Enum des Stores ab (queued|running|done|failed|cancelled|
// interrupted|cleanup_failed). "timeout" gibt es im State-Enum nicht und
// wird als failed gefuehrt; im Ergebnis (Outbox/Journal) bleibt er
// sichtbar — nie verschlucken.
var resultStatusZustand = map[string]string{
	"done":      "done",
	"failed":    "failed",
	"cancelled": "cancelled",
	"timeout":   "failed",
}

// ResultView ist die Ergebnis-Ansicht der Outbox-Datei outbox/<job_id>.json.
// ExitCode -1 bedeutet "kein Exit-Code" (unbekannte Faehigkeit, Reaper,
// unterbrochener Lauf). FinishedAt ist RFC3339.
type ResultView struct {
	Status     string `json:"status"`
	ExitCode   int    `json:"exit_code"`
	Detail     string `json:"detail"`
	Cleanup    string `json:"cleanup"`
	LogPath    string `json:"log_path"`
	FinishedAt string `json:"finished_at"`
}

// WriteResult schreibt das Ergebnis atomic nach <base>/<jobID>.json: erst
// in eine Temp-Datei, dann per Rename. Beobachter sehen nie eine halbe
// Datei; ein Ueberschreiben ersetzt die alte vollstaendig.
func WriteResult(base, jobID string, r ResultView) error {
	if jobID == "" {
		return errors.New("worker: WriteResult: jobID ist leer")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return fmt.Errorf("worker: Outbox-Verzeichnis %q nicht anlegbar: %w", base, err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("worker: Ergebnis fuer Job %q nicht serialisierbar: %w", jobID, err)
	}
	data = append(data, '\n')
	final := filepath.Join(base, jobID+".json")
	tmp, err := os.CreateTemp(base, "."+jobID+".json.*.tmp")
	if err != nil {
		return fmt.Errorf("worker: Temp-Datei in %q fuer Job %q: %w", base, jobID, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("worker: Temp-Datei %q fuer Job %q schreiben: %w", tmpName, jobID, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("worker: Temp-Datei %q schliessen: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, final); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("worker: %q nach %q renamen: %w", tmpName, final, err)
	}
	return nil
}

// Worker nimmt queued-Jobs an und fuehrt sie mit begrenzter Parallelitaet
// aus. Die Outbox liegt als Schwester von run.LogDir unter der Daemon-Basis
// (~/.agenten-diener/outbox) und wird beim Anlegen sofort erstellt.
type Worker struct {
	st             *store.Store
	reg            *registry.Registry
	sup            supervisor.Backend
	j              *journal.Journal
	run            registry.RunCtx
	outbox         string
	bootID         string
	maxConcurrency int
	paused         atomic.Bool // Pause: die Pumpe nimmt nichts mehr an.

	mu      sync.Mutex
	running map[string]*liveJob // In-Memory-Handles: gerade laufende Jobs.
	wg      sync.WaitGroup
}

// liveJob ist der In-Memory-Handle eines laufenden Jobs. Der
// handleTracker fuellt h, sobald die Faehigkeit ihren Prozess startet;
// Cancel markiert cancelled und toetet — startet der Prozess erst nach
// dem Cancel-Wunsch, killt der Tracker ihn sofort nach dem Start.
type liveJob struct {
	h         *supervisor.Handle // nil, bis die Faehigkeit Start aufrief
	cancelled bool               // Cancel wurde gewuenscht
	cleanup   supervisor.CleanupStatus
}

// cancelPending ist der Cleanup-Status fuer einen Cancel-Wunsch, dessen
// Kill erst mit dem naechsten Start ausgefuehrt wird (kleines Fenster
// zwischen Claim und Start der Faehigkeit).
const cancelPending = supervisor.CleanupStatus("kill_pending")

// defaultJobTimeoutSec ist der Ersatz-Timeout fuer Payloads ohne
// timeout_sec (I-2: ohne ihn heisst 0 "fuer immer blockieren" — die
// Haenger-Falle). Die Daemon-Verdrahtung kann ihn ueber
// run.DefaultTimeoutSec ersetzen (Config: job_default_timeout_sec).
const defaultJobTimeoutSec = 3600

// New erzeugt einen Worker. nil-Abhaengigkeiten, maxConcurrency < 1, ein
// leer run.LogDir und ein negativer run.DefaultTimeoutSec sind laute
// Abbrueche (Panic) — wie bei inbox.New gibt es keinen stillen
// Halb-Zustand. Bleibt DefaultTimeoutSec ungesetzt (0), fuellt der
// Worker ihn mit 3600: so bekommt keine Job-Pipeline den Haenger.
func New(st *store.Store, reg *registry.Registry, sup supervisor.Backend, j *journal.Journal, run registry.RunCtx, maxConcurrency int) *Worker {
	if st == nil || reg == nil || sup == nil || j == nil {
		panic("worker.New: store, registry, supervisor und journal duerfen nicht nil sein")
	}
	if maxConcurrency < 1 {
		panic(fmt.Sprintf("worker.New: maxConcurrency=%d — muss mindestens 1 sein", maxConcurrency))
	}
	if run.LogDir == "" {
		panic("worker.New: run.LogDir ist leer — die Outbox liegt als Schwester von logs/ unter der Daemon-Basis")
	}
	if run.DefaultTimeoutSec < 0 {
		panic(fmt.Sprintf("worker.New: run.DefaultTimeoutSec=%d ist negativ", run.DefaultTimeoutSec))
	}
	if run.DefaultTimeoutSec == 0 {
		run.DefaultTimeoutSec = defaultJobTimeoutSec
	}
	w := &Worker{
		st:             st,
		reg:            reg,
		sup:            sup,
		j:              j,
		run:            run,
		outbox:         filepath.Join(filepath.Dir(run.LogDir), "outbox"),
		bootID:         maschineBootID(),
		maxConcurrency: maxConcurrency,
		running:        map[string]*liveJob{},
	}
	if err := os.MkdirAll(w.outbox, 0o755); err != nil {
		panic(fmt.Sprintf("worker: Outbox-Verzeichnis %q nicht anlegbar: %v", w.outbox, err))
	}
	return w
}

// maschineBootID liefert die Boot-ID dieses Maschinen-Boots aus
// /proc/sys/kernel/random/boot_id. Sie ist ueber Daemomen-Neustarts
// innerhalb eines Boots stabil — daran erkennen ClaimNextJob und
// MarkInterruptedRunning ihre eigenen laufenden Jobs.
func maschineBootID() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		panic(fmt.Sprintf("worker: Maschinen-Boot-ID nicht lesbar (/proc/sys/kernel/random/boot_id): %v", err))
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		panic("worker: Maschinen-Boot-ID ist leer")
	}
	return id
}

// Startup ist das Unterbrechungs-Protokoll: Zuerst wird fuer jeden
// laufenden Job mit eigener Boot-ID der noch laufende alte Prozess
// bereinigt (restartKill — cgroup.kill oder StartTicks-gate, siehe
// recovery.go), ERST DANN wird der Job per MarkInterruptedRunning als
// interrupted erklaert. Jedes bekommt ein Journal-Event (Kind
// interrupted) und eine Outbox-Datei mit Status "interrupted" — der
// Cleanup-Status (verified|unverified|failed|stale_pid|no_process)
// steht im Detail. Kein Auto-Requeue (Nutzerentscheidung: laute Fehler,
// keine versteckten Wiederholungen). Am Ende laeuft einmal der Reaper:
// Ueberbleibsel, die das Boot-ID-Muster nicht erkennt (z. B. eine
// wiederhergestellte Datenbank), enden als failed.
func (w *Worker) Startup() error {
	// Read-only zuerst: die laufenden Jobs mit Prozess-Spalten — der
	// Kill passiert VOR der Unterbrechungs-Erklaerung.
	candidates, err := w.st.ListRunningByBoot(w.bootID)
	if err != nil {
		return fmt.Errorf("worker: Startup: %w", err)
	}
	outcomes := make(map[string]restartOutcome, len(candidates))
	for _, job := range candidates {
		outcomes[job.JobID] = w.restartKill(job)
	}

	interrupted, err := w.st.MarkInterruptedRunning(w.bootID)
	if err != nil {
		return fmt.Errorf("worker: Startup: %w", err)
	}
	var errs []error
	const base = "daemon neu gestartet, Lauf nicht uebernommen"
	for _, job := range interrupted {
		out, ok := outcomes[job.JobID]
		if !ok {
			// Kann nur durch fremden Eingriff zwischen Listen und
			// Markierung passieren — laut, aber nicht still.
			out = restartOutcome{status: cleanupNoProcess, detail: "kein Prozess-Record bei der Markierung gefunden (Job zwischen Liste und Markierung)"}
		}
		detail := fmt.Sprintf("%s; cleanup=%s: %s", base, out.status, out.detail)
		if err := w.j.Append(journal.Event{
			Kind:    "interrupted",
			ActorID: job.AgentID,
			JobID:   job.JobID,
			Detail:  detail,
		}); err != nil {
			errs = append(errs, fmt.Errorf("worker: Startup: Journal-Event fuer Job %s: %w", job.JobID, err))
		}
		if err := WriteResult(w.outbox, job.JobID, ResultView{
			Status:     "interrupted",
			ExitCode:   -1,
			Detail:     detail,
			Cleanup:    out.status,
			LogPath:    job.LogPath,
			FinishedAt: time.Now().Format(time.RFC3339),
		}); err != nil {
			errs = append(errs, fmt.Errorf("worker: Startup: Outbox-Datei fuer Job %s: %w", job.JobID, err))
		}
	}
	if err := w.Reaper(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Reaper prueft alle Jobs, die im Store noch running sind, deren job_id
// aber KEIN In-Memory-Handle im Worker hat: Ueberbleibsel aus einem
// Absturz oder einer wiederhergestellten Datenbank, die das
// Unterbrechungs-Protokoll nicht erkennt. Sie werden per CAS auf failed
// gesetzt (Detail "running ohne laufenden Handle") und wie ein normales
// Ergebnis protokolliert. Startup ruft ihn einmal auf; ausserdem ist er
// fuer periodische Nutzung exponiert.
func (w *Worker) Reaper() error {
	jobs, err := w.st.List(store.ListFilter{Status: "running"})
	if err != nil {
		return fmt.Errorf("worker: Reaper: %w", err)
	}
	var errs []error
	const detail = "running ohne laufenden Handle"
	for _, job := range jobs {
		w.mu.Lock()
		_, live := w.running[job.JobID]
		w.mu.Unlock()
		if live {
			continue
		}
		if err := w.st.UpdateState(job.JobID, "running", "failed"); err != nil {
			errs = append(errs, fmt.Errorf("worker: Reaper: Job %s: %w", job.JobID, err))
			continue
		}
		if err := w.protokolliere(job.AgentID, job.JobID, "failed", -1, "", detail, job.LogPath); err != nil {
			errs = append(errs, fmt.Errorf("worker: Reaper: Job %s: %w", job.JobID, err))
		}
	}
	return errors.Join(errs...)
}

// Run ist die An-Schleife: jede Sekunde werden queued-Jobs angenommen,
// solange Slots frei sind (maxConcurrency). Bei Context-Cancel wird
// nichts mehr angenommen und auf die laufenden Goroutinen gewartet —
// sie endeden von selbst oder an ihren eigenen Timeouts. Run wird einmal
// aufgerufen und blockiert bis zum Ende.
func (w *Worker) Run(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	default:
	}
	w.pump()
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// Nichts mehr annehmen; laufende Goroutinen zu Ende warten.
			w.wg.Wait()
			return
		case <-ticker.C:
			w.pump()
		}
	}
}

// Pause stoppt die Annahme neuer Jobs: die Pumpe claimt nichts mehr,
// bereits laufende Jobs laufen zu Ende. Fuer Wartungsfenster (z. B. vor
// einem Update) — kein Job geht verloren, er wird nur spaeter
// angenommen. Resume hebt die Pause wieder auf.
func (w *Worker) Pause() { w.paused.Store(true) }

// Resume hebt eine Pause wieder auf; die Pumpe nimmt ab dem naechsten
// Pump-Lauf wieder an.
func (w *Worker) Resume() { w.paused.Store(false) }

// Paused meldet den aktuellen Pausen-Zustand.
func (w *Worker) Paused() bool { return w.paused.Load() }

// pump nimmt queued-Jobs an, solange Slots frei sind. Der Claim laeuft
// unter demselben Mutex, der die In-Memory-Handles schuetzt: so kann der
// Reaper keinen frisch geclaimten Job als Waise erkennen. Paused: die
// Pumpe nimmt nichts an — laufende Jobs werden nicht angefasst.
func (w *Worker) pump() {
	if w.paused.Load() {
		return // Paused: nichts annehmen; laufende Jobs endeden von selbst.
	}
	for {
		w.mu.Lock()
		if len(w.running) >= w.maxConcurrency {
			w.mu.Unlock()
			return
		}
		job, err := w.st.ClaimNextJob(w.bootID)
		if err != nil {
			w.mu.Unlock()
			fmt.Fprintf(os.Stderr, "worker: ClaimNextJob: %v\n", err)
			return
		}
		if job == nil {
			w.mu.Unlock()
			return // Idle: nichts in der Warteschlange.
		}
		live := &liveJob{}
		w.running[job.JobID] = live
		w.mu.Unlock()
		w.wg.Add(1)
		go w.execute(job, live)
	}
}

// execute fuehrt einen geclaimten Job aus: Faehigkeit nachschlagen,
// Payload uebergeben, Ergebnis per CAS festnageln und laut protokollieren
// (Journal + Outbox). Eine gepanikte Faehigkeit reisst den Diener nicht
// mit — der Job wird als failed gemeldet.
//
// live ist der In-Memory-Handle: ein Cancel-Wunsch (worker.Cancel) wird
// hier zum Endzustand cancelled — der gekillte Lauf zaehlt NICHT als
// timeout/failed. Dafuer laeuft die Faehigkeit nicht gegen w.sup direkt,
// sondern gegen den handleTracker, der ihr Handle abfängt.
func (w *Worker) execute(job *store.JobRecord, live *liveJob) {
	defer w.wg.Done()
	defer w.forget(job.JobID)
	defer func() {
		if r := recover(); r != nil {
			w.beenden(job, "failed", "failed", -1, "", fmt.Sprintf("Faehigkeit %q ist gepanict: %v", job.Capability, r), job.LogPath)
		}
	}()

	faehigkeit, ok := w.reg.Lookup(job.Capability)
	if !ok {
		// Unbekannte Faehigkeit (entfernt oder spaeter registriert): laut
		// auf failed, das Detail nennt sie beim Namen.
		w.beenden(job, "failed", "failed", -1, "", fmt.Sprintf("unbekannte Faehigkeit %q — Job kann nicht ausgefuehrt werden", job.Capability), job.LogPath)
		return
	}
	runCtx := w.run
	runCtx.ActorID = job.AgentID
	runCtx.Sup = &handleTracker{Backend: w.sup, w: w, live: live}
	runCtx.Journal = w.j
	res, err := faehigkeit.Handle(json.RawMessage(job.PayloadJSON), runCtx)

	// Cancel-Wunsch hat Vorrang vor jeder Fehler-/Timeout-Deutung: das
	// Kind wurde auf Zuruf getoetet, also endet der Job cancelled — nicht
	// failed, nicht timeout.
	w.mu.Lock()
	cancelled := live.cancelled
	w.mu.Unlock()
	if cancelled {
		cancelCleanup := w.awaitCancelCleanup(live)
		if res == nil {
			res = &registry.Result{}
		}
		w.beenden(job, "cancelled", "cancelled", res.ExitCode, cancelCleanup, "cancelled per API", res.LogPath)
		return
	}
	if err != nil {
		w.beenden(job, "failed", "failed", -1, "", fmt.Sprintf("Faehigkeit %q fehlgeschlagen: %v", job.Capability, err), job.LogPath)
		return
	}

	status := res.Status
	if status == "" {
		if res.ExitCode == 0 {
			status = "done"
		} else {
			status = "failed"
		}
	}
	state, ok := resultStatusZustand[status]
	if !ok {
		w.beenden(job, "failed", "failed", -1, "", fmt.Sprintf("Faehigkeit %q reportet ungueltigen Status %q — Job als failed gewertet", job.Capability, res.Status), job.LogPath)
		return
	}
	detail := res.Detail
	if res.Cleanup != "" && res.Cleanup != supervisor.Verified {
		// Unverifiziertes Cleanup wird nie verschluckt.
		detail = strings.TrimSpace(detail + " cleanup: " + string(res.Cleanup))
	}
	w.beenden(job, state, status, res.ExitCode, res.Cleanup, detail, res.LogPath)
}

// beenden nagelt den Endzustand per CAS (running->state) fest und
// protokolliert Journal + Outbox. Ein abgelehnter CAS (fremder Eingriff,
// z. B. ein Cancel) ist laut, ueberschreibt aber nichts — Journal und
// Outbox bleiben dann ungeschrieben, der Ist-Zustand gilt.
func (w *Worker) beenden(job *store.JobRecord, state, status string, exitCode int, cleanup supervisor.CleanupStatus, detail, logPath string) {
	if err := w.st.UpdateState(job.JobID, "running", state); err != nil {
		fmt.Fprintf(os.Stderr, "worker: Job %s: Endzustand %q nicht setzbar: %v\n", job.JobID, state, err)
		return
	}
	if err := w.protokolliere(job.AgentID, job.JobID, status, exitCode, cleanup, detail, logPath); err != nil {
		fmt.Fprintf(os.Stderr, "worker: Job %s: Protokollierung: %v\n", job.JobID, err)
	}
}

// protokolliere schreibt das Journal-Event (Kind job_done, Detail mit
// Status und Cleanup) und die Outbox-Datei. Der Zustand ist schon per CAS
// gesetzt; hier geht es nur um Sichtbarmachung.
func (w *Worker) protokolliere(agentID, jobID, status string, exitCode int, cleanup supervisor.CleanupStatus, detail, logPath string) error {
	cleanupText := string(cleanup)
	if cleanupText == "" {
		cleanupText = "n/a"
	}
	var errs []error
	if err := w.j.Append(journal.Event{
		Kind:    "job_done",
		ActorID: agentID,
		JobID:   jobID,
		Detail:  fmt.Sprintf("status=%s cleanup=%s: %s", status, cleanupText, detail),
	}); err != nil {
		errs = append(errs, fmt.Errorf("journal %q: %w", jobID, err))
	}
	if err := WriteResult(w.outbox, jobID, ResultView{
		Status:     status,
		ExitCode:   exitCode,
		Detail:     detail,
		Cleanup:    cleanupText,
		LogPath:    logPath,
		FinishedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// forget nimmt einen Job aus den In-Memory-Handles.
func (w *Worker) forget(jobID string) {
	w.mu.Lock()
	delete(w.running, jobID)
	w.mu.Unlock()
}

// handleTracker wickelt w.sup pro Job aus und faengt das Handle ab, das
// die Faehigkeit beim Start bekommt — nur so kennt der Worker den
// Prozess fuer Cancel. Liegt schon ein Cancel-Wunsch vor, killt der
// Tracker sofort nach dem Start (kleines Fenster bis zum ersten Wait).
type handleTracker struct {
	supervisor.Backend
	w    *Worker
	live *liveJob
}

func (t *handleTracker) Start(id string, spec supervisor.ExecSpec) (*supervisor.Handle, error) {
	h, err := t.Backend.Start(id, spec)
	if h == nil {
		return h, err
	}
	t.w.mu.Lock()
	t.live.h = h
	pending := t.live.cancelled
	t.w.mu.Unlock()
	if pending {
		status := t.Backend.Cancel(h)
		t.w.mu.Lock()
		t.live.cleanup = status
		t.w.mu.Unlock()
	}
	return h, err
}

// awaitCancelCleanup holt den Cleanup-Status des Cancel ein. Der Killer
// (worker.Cancel oder der handleTracker) schreibt live.cleanup direkt
// nach dem Kill — aber genau der Kill ist es, der den Wait des Kinds
// freigibt, und execute kann mit seiner Lesung vor diesem Schreibvorgang
// ankommen. Kurz nachziehen (begrenzt), sonst ehrlich kill_pending.
func (w *Worker) awaitCancelCleanup(live *liveJob) supervisor.CleanupStatus {
	deadline := time.Now().Add(2 * time.Second)
	for {
		w.mu.Lock()
		status := live.cleanup
		w.mu.Unlock()
		if status != "" {
			return status
		}
		if !time.Now().Before(deadline) {
			return cancelPending
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ErrNotCancellable meldet einen Job, der nicht abgebrochen werden kann,
// weil er terminal ist oder laufend keinen In-Memory-Handle hat.
var ErrNotCancellable = errors.New("job ist nicht cancellable")

// Cancel bricht einen Job ab: laufende Jobs toetet ueber das Supervisor-
// Backend (sup.Cancel auf dem In-Memory-Handle), queued-Jobs werden per
// CAS direkt auf cancelled gesetzt (es lief nie ein Prozess). Der
// Rueckgabe-Status beschreibt das Cleanup: verified|unverified|failed
// (vom Backend), no_process (queued, nie gestartet) oder kill_pending
// (Kill wartet bis zur naechsten Start-Sekunde). Unbekannte Jobs:
// store.ErrNotFound; terminale Jobs: ErrNotCancellable — beides laut.
func (w *Worker) Cancel(jobID string) (supervisor.CleanupStatus, error) {
	w.mu.Lock()
	live, running := w.running[jobID]
	if !running {
		w.mu.Unlock()
		return w.cancelNotRunning(jobID)
	}
	live.cancelled = true
	h := live.h
	w.mu.Unlock()

	if h != nil {
		status := w.sup.Cancel(h)
		w.mu.Lock()
		live.cleanup = status
		w.mu.Unlock()
		return status, nil
	}
	// Prozess noch nicht gestartet: Cancel-Wunsch steht, der Tracker
	// killt bei Start sofort. Honest Status dafuer: kill_pending.
	return cancelPending, nil
}

// cancelNotRunning kuemmert sich um Jobs ohne In-Memory-Handle: queued
// wird per CAS sofort cancelled (kein Prozess je gestartet), running
// ohne Handle ist ein Waisenfall (Reaper-Gebiet) und alles Terminal ist
// nicht mehr cancellable.
func (w *Worker) cancelNotRunning(jobID string) (supervisor.CleanupStatus, error) {
	rec, err := w.st.Get(jobID)
	if err != nil {
		return "", err // enthaelt store.ErrNotFound fuer unbekannte Jobs
	}
	switch rec.State {
	case "queued":
		if err := w.st.UpdateState(jobID, "queued", "cancelled"); err != nil {
			return "", err
		}
		detail := "cancelled per API, bevor die Pumpe den Job annahm"
		if err := w.protokolliere(rec.AgentID, jobID, "cancelled", -1, supervisor.CleanupStatus(cleanupNoProcess), detail, rec.LogPath); err != nil {
			fmt.Fprintf(os.Stderr, "worker: Cancel %s: Protokollierung: %v\n", jobID, err)
		}
		return supervisor.CleanupStatus(cleanupNoProcess), nil
	case "running":
		return "", fmt.Errorf("worker: Cancel %q: Job gilt als running, hat aber keinen In-Memory-Handle (Waisenfall — der Reaper erledigt ihn) — jetzt nicht cancellable: %w", jobID, ErrNotCancellable)
	default:
		return "", fmt.Errorf("worker: Cancel %q: Job ist %q (terminal) — Cancel gilt nur fuer queued/running: %w", jobID, rec.State, ErrNotCancellable)
	}
}

// OutboxDir liefert das Verzeichnis der Ergebnis-Dateien
// (<base>/outbox/<job_id>.json) — die API bettet sie bei terminalen
// Jobs in GET /jobs/{id} ein.
func (w *Worker) OutboxDir() string { return w.outbox }
