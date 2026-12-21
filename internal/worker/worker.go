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
	// StdoutTail ist das Ende der Logdatei (letzte 4096 Bytes,
	// rune-sicher geschnitten): der Agent sieht die Ausgabe ohne
	// Second-Hop file_fetch. Das Feld ist IMMER im JSON — bei fehlender
	// oder unlesbarer Logdatei ein leerer String (laut geloggt).
	StdoutTail string `json:"stdout_tail"`
	// StdoutTruncated meldet, ob mehr als die Tail-Grenze verworfen wurde.
	StdoutTruncated bool `json:"stdout_truncated"`
}

// tailBytes ist die Grenze des eingebetteten Log-Tails (Task 15).
const tailBytes = 4096

// WriteResult schreibt das Ergebnis atomic nach <base>/<jobID>.json: erst
// in eine Temp-Datei, dann per Rename. Beobachter sehen nie eine halbe
// Datei; ein Ueberschreiben ersetzt die alte vollstaendig.
func WriteResult(base, jobID string, r ResultView) error {
	if jobID == "" {
		return errors.New("worker: WriteResult: jobID ist leer")
	}
	// stdout_tail: das Ende der Logdatei wandert mit ins Ergebnis —
	// kein Second-Hop file_fetch fuer den Agenten. Das Feld ist IMMER
	// da; fehlt oder ist die Logdatei unlesbar, bleibt es leer und der
	// Fehler wird laut auf stderr gemeldet (kein stilles Weglassen).
	if r.LogPath != "" {
		tail, truncated, tailErr := TailLast(r.LogPath, tailBytes)
		if tailErr != nil {
			fmt.Fprintf(os.Stderr, "worker: Job %s: stdout_tail: %v\n", jobID, tailErr)
		}
		r.StdoutTail = tail
		r.StdoutTruncated = truncated && tailErr == nil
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

	mu        sync.Mutex
	running   map[string]*liveJob // In-Memory-Handles: gerade laufende Jobs.
	wg        sync.WaitGroup
	shutdown  ShutdownFunc // Exit-Hook (von main verdrahtet).
	restartMu sync.Mutex
	restart   *restartPlan // laufende self_restart-Anforderung (Task 18).
}

// ShutdownFunc ist der injectierbare Exit-Hook des self_restart (Task 18):
// main setzt hier den echten Exit (os.Exit(0)) hinein — ein Test setzt
// stattdessen einen Recorder ein, der den Aufruf nur notiert. Der Hook
// feuert, NACHDEM das eigene Ergebnis des anfordernden Jobs in der
// Outbox steht und das Journal geschrieben ist.
type ShutdownFunc func(reason string, drained int, note string)

// restartPlan ist eine laufende self_restart-Anforderung: Pause ist
// aktiv, der Drain-Goroutine schliesst done, sobald das Drain-Fenster
// um ist. Das Ergebnis liegt unter mu — BEIDE Wartenden (Request und
// fireSelfRestart) lesen es, keiner darf es dem anderen wegnehmen.
// abbruch wird von brichSelfRestartAb geschlossen (Fix-Runde Task 18):
// der Drain endet dann sofort, statt sein Fenster auszusitzen.
type restartPlan struct {
	jobID   string
	reason  string
	mu      sync.Mutex
	outcome drainOutcome
	done    chan struct{} // geschlossen, sobald outcome steht
	abbruch chan struct{} // geschlossen, sobald die Anforderung verworfen ist
}

// ergebnis wartet auf das Drain-Ende und liest das Ergebnis.
func (p *restartPlan) ergebnis() drainOutcome {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outcome
}

// drainOutcome ist das Ergebnis des Drains: drained = Zahl der
// laufenden Jobs, die im Fenster fertig wurden; note ist leer oder die
// laute Meldung, dass das Fenster abgelaufen ist.
type drainOutcome struct {
	drained int
	note    string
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
		if _, err := w.protokolliere(job.AgentID, job.JobID, "failed", -1, "", detail, job.LogPath); err != nil {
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
			// Fix-Runde Task 18: die Panik ist ein Escape-Pfad aus dem
			// self_restart-Ablauf — ohne Verwerfen bliebe w.restart
			// gesetzt und die Pause ewig stehen (Dauer-Stall). Laut
			// verwerfen, Pause aufheben, der Diener bleibt arbeitsfaehig.
			w.brichSelfRestartAb(job.JobID, "Faehigkeit ist gepanict — Restart-Anforderung verworfen")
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
	runCtx.JobID = job.JobID
	runCtx.Sup = &handleTracker{Backend: w.sup, w: w, live: live}
	runCtx.Journal = w.j
	runCtx.SelfRestart = w.RequestSelfRestart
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
		// Fix-Runde Task 18: ein Cancel waehrend des Drains ist der
		// zweite Escape-Pfad — ohne Verwerfen bliebe w.restart gesetzt
		// und die Pause ewig stehen. Laut verwerfen, Pause aufheben.
		w.brichSelfRestartAb(job.JobID, "anfordernder Job wurde waehrend des Drains abgebrochen (Cancel) — Restart-Anforderung verworfen")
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
	view := w.beenden(job, state, status, res.ExitCode, res.Cleanup, detail, res.LogPath)
	// self_restart (Task 18): gehoert das soeben abgeschlossene
	// Ergebnis zu einer Restart-Anforderung, feuert JETZT der Exit-Hook
	// — Outbox und Journal stehen schon (Reihenfolge ist der Punkt).
	// Fix-Runde: der Exit ist zusaetzlich an den Outbox-Schrieb
	// gekoppelt (siehe fireSelfRestart); die View kommt aus beenden.
	w.fireSelfRestart(job.JobID, view)
}

// beenden nagelt den Endzustand per CAS (running->state) fest und
// protokolliert Journal + Outbox. Ein abgelehnter CAS (fremder Eingriff,
// z. B. ein Cancel) ist laut, ueberschreibt aber nichts — Journal und
// Outbox bleiben dann ungeschrieben, der Ist-Zustand gilt. Rueckgabe ist
// die gebaute Ergebnis-Ansicht (nil bei abgelehntem CAS) — fireSelfRestart
// braucht sie fuer den Outbox-Gate (Fix-Runde Task 18).
func (w *Worker) beenden(job *store.JobRecord, state, status string, exitCode int, cleanup supervisor.CleanupStatus, detail, logPath string) *ResultView {
	if err := w.st.UpdateState(job.JobID, "running", state); err != nil {
		fmt.Fprintf(os.Stderr, "worker: Job %s: Endzustand %q nicht setzbar: %v\n", job.JobID, state, err)
		return nil
	}
	view, err := w.protokolliere(job.AgentID, job.JobID, status, exitCode, cleanup, detail, logPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "worker: Job %s: Protokollierung: %v\n", job.JobID, err)
	}
	return view
}

// protokolliere schreibt das Journal-Event (Kind job_done, Detail mit
// Status und Cleanup) und die Outbox-Datei. Der Zustand ist schon per CAS
// gesetzt; hier geht es nur um Sichtbarmachung. Rueckgabe ist die gebaute
// Ergebnis-Ansicht — sie wird auch bei fehlgeschlagenem Schrieb geliefert
// (der Wiederhol-Schrieb im self_restart-Gate arbeitet mit demselben
// Inhalt); der Fehler geht daneben an den Rufer.
func (w *Worker) protokolliere(agentID, jobID, status string, exitCode int, cleanup supervisor.CleanupStatus, detail, logPath string) (*ResultView, error) {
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
	view := &ResultView{
		Status:     status,
		ExitCode:   exitCode,
		Detail:     detail,
		Cleanup:    cleanupText,
		LogPath:    logPath,
		FinishedAt: time.Now().Format(time.RFC3339),
	}
	if err := WriteResult(w.outbox, jobID, *view); err != nil {
		errs = append(errs, err)
	}
	return view, errors.Join(errs...)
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
		if _, err := w.protokolliere(rec.AgentID, jobID, "cancelled", -1, supervisor.CleanupStatus(cleanupNoProcess), detail, rec.LogPath); err != nil {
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

// SetShutdown verdrahtet den Exit-Hook des self_restart (Task 18). main
// setzt hier den echten Exit hinein (os.Exit(0) — der Supervisor, also
// systemd mit Restart=always, holt den Daemon zurueck); Tests setzen
// einen Recorder. Der Hook feuert NACH Outbox und Journal.
func (w *Worker) SetShutdown(fn ShutdownFunc) {
	w.restartMu.Lock()
	w.shutdown = fn
	w.restartMu.Unlock()
}

// RequestSelfRestart ist die Verdrahtung hinter RunCtx.SelfRestart
// (Task 18): Ablauf ist
//  1. Annahme neuer Jobs stoppen (Pause — queued bleibt queued und wird
//     nach dem Neustart angenommen),
//  2. Journal-Eintrag mit Akteur: "self_restart eingeleitet (reason=…)",
//  3. Drain: laufende Jobs zu Ende warten, hoechstens drainSec Sekunden
//     (Default 30, gueltig 1..300 — doppelt geprueft, laut),
//  4. Rueckgabe an die Capability; deren Ergebnis schreibt der Worker
//     danach ZUERST in die Outbox, dann feuert fireSelfRestart den Hook.
//
// drainSec ausserhalb 1..300 ist ein lauter Fehler.
func (w *Worker) RequestSelfRestart(jobID, reason string, drainSec int) (int, string, error) {
	if drainSec < 1 || drainSec > 300 {
		return 0, "", fmt.Errorf("worker: self_restart: drain_sec=%d abgelehnt — erlaubt ist 1..300", drainSec)
	}
	if jobID == "" {
		return 0, "", fmt.Errorf("worker: self_restart: jobID ist leer")
	}
	// Journal mit Akteur (der anfordernde Agent), BEVOR irgendwas faellt.
	actor := ""
	if rec, err := w.st.Get(jobID); err == nil {
		actor = rec.AgentID
	}
	if err := w.j.Append(journal.Event{
		Kind:    "self_restart",
		ActorID: actor,
		JobID:   jobID,
		Detail:  fmt.Sprintf("self_restart eingeleitet (reason=%s, drain_sec=%d)", reason, drainSec),
	}); err != nil {
		return 0, "", fmt.Errorf("worker: self_restart: Journal-Eintrag fehlgeschlagen: %w", err)
	}
	// 1) Nichts mehr annehmen. Laufende Jobs werden nicht angefasst.
	w.Pause()
	plan := &restartPlan{jobID: jobID, reason: reason, done: make(chan struct{}), abbruch: make(chan struct{})}
	w.restartMu.Lock()
	if w.restart != nil {
		w.restartMu.Unlock()
		return 0, "", fmt.Errorf("worker: self_restart: es laeuft bereits eine Restart-Anforderung (Job %s)", w.restart.jobID)
	}
	w.restart = plan
	w.restartMu.Unlock()
	go w.drainen(plan, drainSec)
	out := plan.ergebnis()
	return out.drained, out.note, nil
}

// drainen wartet auf die UEBRIGEN laufenden Jobs (der anfordernde Job
// selbst ist noch running — er blockiert ja hier) bis zum Fenster-Ende.
// drainSec abgelaufen: Exit trotzdem, mit lauter note (drained-Zaehler
// und Rest im Detail, nie still).
func (w *Worker) drainen(plan *restartPlan, drainSec int) {
	deadline := time.Now().Add(time.Duration(drainSec) * time.Second)
	w.mu.Lock()
	startOthers := len(w.running) - 1 // der anfordernde Job selbst zaehlt nicht
	w.mu.Unlock()
	for {
		select {
		case <-plan.abbruch:
			// Anforderung verworfen (Cancel/Panik/Outbox-Gate): der
			// Drain endet sofort; die Wartenden bekommen eine laute
			// note, kein stilles Schweigen.
			plan.mu.Lock()
			plan.outcome = drainOutcome{drained: 0, note: "self_restart abgebrochen — Drain vorzeitig beendet"}
			plan.mu.Unlock()
			close(plan.done)
			return
		default:
		}
		w.mu.Lock()
		others := len(w.running) - 1
		w.mu.Unlock()
		if others <= 0 {
			plan.mu.Lock()
			plan.outcome = drainOutcome{drained: startOthers}
			plan.mu.Unlock()
			close(plan.done)
			return
		}
		if !time.Now().Before(deadline) {
			note := fmt.Sprintf("drain-Fenster von %ds abgelaufen, %d Job(s) liefen noch — Diener beendet sich trotzdem", drainSec, others)
			fmt.Fprintf(os.Stderr, "worker: self_restart: %s\n", note)
			plan.mu.Lock()
			plan.outcome = drainOutcome{drained: startOthers - others, note: note}
			plan.mu.Unlock()
			close(plan.done)
			return
		}
		select {
		case <-plan.abbruch:
			continue // naechster Schleifendurchlauf faengt den Abbruch ein.
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// brichSelfRestartAb verwirft eine laufende Restart-Anforderung laut
// (Fix-Runde Task 18): Journal-Eintrag mit Akteur, Pause aufheben, Plan
// weg — der Diener nimmt ab dem naechsten Pump-Lauf wieder Arbeit an.
// Aufgerufen aus jedem Escape-Pfad, der sonst einen Dauer-Stall haette:
// Cancel waehrend des Drains, Panik der Faehigkeit, gescheiterter
// Outbox-Schrieb im fireSelfRestart. Gehoert die Anforderung einem
// anderen Job, tut sie nichts.
func (w *Worker) brichSelfRestartAb(jobID, grund string) {
	w.restartMu.Lock()
	plan := w.restart
	if plan != nil && plan.jobID == jobID {
		w.restart = nil
	} else {
		plan = nil
	}
	w.restartMu.Unlock()
	if plan == nil {
		return
	}
	close(plan.abbruch)
	actor := ""
	if rec, err := w.st.Get(jobID); err == nil {
		actor = rec.AgentID
	}
	detail := fmt.Sprintf("self_restart abgebrochen: %s — Diener nimmt weiter Arbeit an", grund)
	if err := w.j.Append(journal.Event{
		Kind:    "self_restart",
		ActorID: actor,
		JobID:   jobID,
		Detail:  detail,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "worker: self_restart: Abbruch-Journal fuer Job %s: %v\n", jobID, err)
	}
	fmt.Fprintf(os.Stderr, "worker: self_restart: %s\n", detail)
	w.Resume()
}

// fireSelfRestart prueft nach einem abgeschlossenen Job, ob dessen
// Ergebnis zu einer Restart-Anforderung gehoert. Wenn ja: auf das
// Drain-Ende warten (es ist schon da — die Capability kehrt erst nach
// dem Drain zurueck), dann den Outbox-Gate (Fix-Runde Task 18): der
// Exit feuert nur, wenn das eigene Ergebnis fluechtlingsfest in der
// Outbox steht — der Schrieb wird bis zu 3-mal mit 1 s Abstand
// wiederholt. Schlägt er endgueltig fehl, wird die Anforderung laut
// verworfen (Journal, Resume, Plan weg) und NICHT beendet — kein
// verlorenes Ergebnis durch einen Daemon-Exit. Ohne Hook (Tests ohne
// Verdrahtung) bleibt es bei einer lauten Zeile auf stderr — nie still.
func (w *Worker) fireSelfRestart(jobID string, view *ResultView) {
	w.restartMu.Lock()
	plan := w.restart
	mine := plan != nil && plan.jobID == jobID
	w.restartMu.Unlock()
	if !mine {
		return
	}
	out := plan.ergebnis()
	// Outbox-Gate VOR dem Verwerfen: brichSelfRestartAb braucht den
	// noch stehenden Plan (Journal, Resume, Verwerfen) — wird er schon
	// hier genillt, verlaefe der Abbruch still.
	if !w.outboxFest(jobID, view) {
		w.brichSelfRestartAb(jobID, "Ergebnis nicht fluechtlingsfest — Outbox-Schrieb schlug auch nach 3 Versuchen fehl; Exit unterblieben")
		return
	}
	w.restartMu.Lock()
	w.restart = nil
	hook := w.shutdown
	w.restartMu.Unlock()
	if hook == nil {
		fmt.Fprintf(os.Stderr, "worker: self_restart: kein Shutdown-Hook gesetzt — Exit unterblieben (reason=%q drained=%d %s)\n", plan.reason, out.drained, out.note)
		return
	}
	hook(plan.reason, out.drained, out.note)
}

// outboxFest ist der Outbox-Gate des self_restart-Exits (Fix-Runde
// Task 18): das Ergebnis des anfordernden Jobs wird bis zu 3-mal (1 s
// Abstand) in die Outbox geschrieben; der erste Erfolg genuegt (der
// Schrieb ist idempotent — Rename ueberschreibt vollstaendig). Ohne
// Ergebnis-Ansicht (CAS fehlgeschlagen, nichts gebaut) gilt das
// Ergebnis als nicht fluechtlingsfest.
func (w *Worker) outboxFest(jobID string, view *ResultView) bool {
	if view == nil {
		fmt.Fprintf(os.Stderr, "worker: self_restart: Job %s: keine Ergebnis-Ansicht (CAS fehlgeschlagen) — Exit verweigert\n", jobID)
		return false
	}
	var err error
	for versuch := 1; versuch <= 3; versuch++ {
		if versuch > 1 {
			time.Sleep(1 * time.Second)
		}
		if err = WriteResult(w.outbox, jobID, *view); err == nil {
			return true
		}
		fmt.Fprintf(os.Stderr, "worker: self_restart: Job %s: Outbox-Schrieb Versuch %d/3 fehlgeschlagen: %v\n", jobID, versuch, err)
	}
	fmt.Fprintf(os.Stderr, "worker: self_restart: Job %s: Ergebnis nicht fluechtlingsfest (%v) — Exit verweigert\n", jobID, err)
	return false
}
