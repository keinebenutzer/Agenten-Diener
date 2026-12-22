//go:build linux

package supervisor

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// resultCacheSize begrenzt den Ergebnisspeicher abgeschlossener Laeufe.
// Wait darf auch nach Ende (und nach Cancel) erneut aufrufbar sein;
// aeltere Eintraege werden per FIFO verworfen.
const resultCacheSize = 64

// setpgidBackend startet jeden Job in einer eigenen Prozessgruppe
// (Setpgid: true). Getötet wird immer die ganze Gruppe. Bewusste
// Faehigkeit: Diese Backend meldet NIE Verified — Gruppenmitgliedschaft
// beweist keine containment, weil Enkelprozesse per setsid aus der
// Gruppe ausbrechen koennen.
//
// Lifecycle (Fix-Runde 1, I-1): runs[] enthaelt nur LAEUFende Laeufe.
// Die Reaper-Goroutine raeumt den Eintrag auf, sobald cmd.Wait()
// zurueckkehrt: das Ergebnis wandert in den begrenzten results-Cache,
// der Map-Eintrag wird geloescht. Dadurch waechst die Map nichtueber
// sequentielle Jobs hinaus, auch wenn Wait nie oder mehrfach aufgerufen
// wird. Wait ist damit der einzige Konsument von runs[]; Cancel
// signalisiert nur (Kill + Cleanup-Poll) und loescht nichts.
type setpgidBackend struct {
	mu      sync.Mutex
	runs    map[string]*run      // laufende Laeufe
	results map[string]runResult // abgeschlossene Laeufe (begrenzt)
	order   []string             // FIFO-Reihenfolge fuer results
}

// run ist der zustandsbehaftete Eintrag eines gestarteten Prozesses.
type run struct {
	cmd    *exec.Cmd
	h      *Handle
	spec   ExecSpec
	result runResult     // gueltig, wenn done geschlossen ist
	done   chan struct{} // wird von der Reaper-Goroutine geschlossen
}

type runResult struct {
	code int
	err  error
}

// NewSetpgid erzeugt das setpgid-Backend.
func NewSetpgid() Backend {
	return &setpgidBackend{
		runs:    make(map[string]*run),
		results: make(map[string]runResult),
	}
}

func (b *setpgidBackend) Name() string { return "setpgid" }

func (b *setpgidBackend) Available() (bool, string) {
	if runtime.GOOS != "linux" {
		return false, "setpgid-Backend laeuft nur auf Linux"
	}
	if _, err := os.Stat("/proc"); err != nil {
		return false, "/proc fehlt: " + err.Error()
	}
	return true, ""
}

func (b *setpgidBackend) Start(id string, spec ExecSpec) (*Handle, error) {
	if len(spec.Argv) == 0 {
		return nil, errors.New("supervisor: argv ist leer")
	}
	if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o755); err != nil {
		return nil, fmt.Errorf("supervisor: Log-Ordner anlegen: %w", err)
	}
	logFile, err := os.OpenFile(spec.LogPath,
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("supervisor: Logdatei oeffnen: %w", err)
	}

	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("supervisor: Start %q: %w", spec.Argv[0], err)
	}

	h := &Handle{
		ExecID:  id,
		Backend: "setpgid",
		PGID:    cmd.Process.Pid, // Setpgid: pgid == pid
	}
	h.StartTicks, err = startTicks(cmd.Process.Pid)
	if err != nil {
		// Kein hard fail: Startzeit ist Diagnose, nicht Kernfunktion.
		// Aber laut melden (laute Fehler — nichts wird still verworfen).
		log.Printf("supervisor: WARN StartTicks fuer PID %d nicht lesbar: %v", cmd.Process.Pid, err)
		h.StartTicks = 0
	}

	r := &run{cmd: cmd, h: h, spec: spec, done: make(chan struct{})}
	b.mu.Lock()
	b.runs[id] = r
	b.mu.Unlock()

	// Reaper-Goroutine: wartet ab, schliesst das Log, publiziert das
	// Ergebnis und raeumt den Map-Eintrag auf (I-1). Wait bleibt von
	// ueberall aufrufbar; nach dem Raeumen liefert der begrenzte
	// results-Cache das Ergebnis noch einmal (Wait nach Cancel).
	go func() {
		err := cmd.Wait()
		logFile.Close()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		res := runResult{code: code, err: err}
		b.mu.Lock()
		r.result = res
		delete(b.runs, id)
		if _, ok := b.results[id]; !ok {
			b.order = append(b.order, id)
			for len(b.order) > resultCacheSize {
				old := b.order[0]
				b.order = b.order[1:]
				delete(b.results, old)
			}
		}
		b.results[id] = res
		b.mu.Unlock()
		close(r.done)
	}()
	return h, nil
}

func (b *setpgidBackend) lookup(id string) (*run, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.runs[id]
	if !ok {
		return nil, fmt.Errorf("supervisor: ExecID %q unbekannt", id)
	}
	return r, nil
}

// cachedResult liefert das Ergebnis eines bereits aufgeraeumten Laufs.
func (b *setpgidBackend) cachedResult(id string) (runResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	res, ok := b.results[id]
	return res, ok
}

// finishResult uebersetzt ein aufgezeichnetes Ergebnis in die Wait-
// Rueckgabewerte. Ein Signal-Kill (ExitCode -1, z. B. nach Cancel) ist
// ein normaler Ausgang: 137 (128+SIGKILL), err == nil — gleiche
// Konvention wie im Timeout-Pfad.
// Regulärer Prozess-Exit (ExitError mit ExitCode >= 0) ist ebenfalls KEIN
// Wait-Fehler: (code, nil). Vor diesem Fix lief ein Exit ungleich 0 als
// (code, ExitError) durch — die caps-Schicht deutete ihn als Capability-
// Fehler, der Worker schrieb exit=-1 ohne LogPath, und stdout_tail war
// verloren (Betriebsbefund 22.12., Job 01MAEMAKXG). Nur echte
// Wait-Pannen (kein ExitError) bleiben Fehler.
func finishResult(res runResult) (int, error) {
	if res.err != nil {
		var ee *exec.ExitError
		if errors.As(res.err, &ee) {
			if ee.ExitCode() < 0 {
				return 137, nil
			}
			return res.code, nil
		}
	}
	return res.code, res.err
}

func (b *setpgidBackend) Wait(h *Handle) (int, error) {
	r, err := b.lookup(h.ExecID)
	if err != nil {
		// Moeglich, wenn der Reaper den Eintrag schon aufgeraeumt hat
		// (z. B. Wait nach Cancel): begrenzter Ergebnis-Cache.
		if res, ok := b.cachedResult(h.ExecID); ok {
			return finishResult(res)
		}
		return -1, err
	}
	deadline := time.Duration(r.spec.TimeoutSec) * time.Second
	if deadline <= 0 {
		<-r.done
		return finishResult(r.result)
	}
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case <-r.done:
		return finishResult(r.result)
	case <-timer.C:
		// Deadline gefallen: Gruppe hart toeten, dann auf das Ende
		// warten. Timeout ist ein normaler Ausgang (err == nil).
		// M-2: nur killen, wenn die PID des Eintrags zu h.PGID
		// passt — sonst koennte eine recycelte PID eine fremde
		// Gruppe zerstoeren.
		if r.cmd.Process.Pid != h.PGID {
			log.Printf("supervisor: FEHLER Timeout-Kill fuer %q verworfen: Handle-PGID %d != echte PID %d (Recycling-Verdacht)", h.ExecID, h.PGID, r.cmd.Process.Pid)
			return -1, fmt.Errorf("supervisor: Timeout-Kill verweigert: PID %d passt nicht zu PGID %d", r.cmd.Process.Pid, h.PGID)
		}
		if kerr := syscall.Kill(-h.PGID, syscall.SIGKILL); kerr != nil &&
			!errors.Is(kerr, syscall.ESRCH) {
			return -1, fmt.Errorf("supervisor: Timeout-Kill Gruppe %d: %w", h.PGID, kerr)
		}
		<-r.done
		code := r.result.code
		if code < 0 {
			// Durch Signal getötet: ExitCode ist -1, Convention 128+9.
			code = 137
		}
		return code, nil
	}
}

// Cancel tötet die Prozessgruppe sofort und prueft kurz nach, ob noch
// Mitglieder uebrig sind. Ergebnis ist immer Unverified (nie Verified);
// Failed nur, wenn der Kill-Syscall selbst scheitert. Unbekannte ExecID
// ist KEIN Kill-Fehlschlag (M-1) und liefert daher Unverified plus
// laute Meldung. Vor dem Kill wird die echte PID gegen h.PGID geprueft
// (M-2, Recycling-Schutz).
func (b *setpgidBackend) Cancel(h *Handle) CleanupStatus {
	r, err := b.lookup(h.ExecID)
	if err != nil {
		log.Printf("supervisor: WARN Cancel fuer unbekannte ExecID %q: %v — kein Kill ausgefuehrt", h.ExecID, err)
		return Unverified
	}
	// M-2: Kill nur, wenn die PID des Eintrags zu h.PGID passt.
	if r.cmd.Process.Pid != h.PGID {
		log.Printf("supervisor: FEHLER Cancel-Kill fuer %q verworfen: Handle-PGID %d != echte PID %d (Recycling-Verdacht)", h.ExecID, h.PGID, r.cmd.Process.Pid)
		return Unverified
	}
	if kerr := syscall.Kill(-h.PGID, syscall.SIGKILL); kerr != nil &&
		!errors.Is(kerr, syscall.ESRCH) {
		return Failed
	}
	grace := r.spec.GraceSec
	if grace <= 0 {
		grace = 10
	}
	deadline := time.Now().Add(time.Duration(grace) * time.Second)
	for time.Now().Before(deadline) {
		if len(groupMembers(h.PGID)) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Survivors oder nicht — containment bleibt unbelegt: Unverified.
	return Unverified
}

// Cleanup prueft nach normalem Ende auf uebrig gebliebene
// Gruppenmitglieder; falls welche leben, wird die Gruppe nochmal
// getötet und nachgesehen.
func (b *setpgidBackend) Cleanup(h *Handle) CleanupStatus {
	members := groupMembers(h.PGID)
	if len(members) == 0 {
		return Unverified
	}
	if err := syscall.Kill(-h.PGID, syscall.SIGKILL); err != nil &&
		!errors.Is(err, syscall.ESRCH) {
		return Failed
	}
	time.Sleep(200 * time.Millisecond)
	if len(groupMembers(h.PGID)) > 0 {
		return Failed
	}
	return Unverified
}

// startTicks liest Feld 22 aus /proc/<pid>/stat (Startzeit in Ticks).
func startTicks(pid int) (uint64, error) {
	fields, err := statFields(pid)
	if err != nil {
		return 0, err
	}
	// Nach ')': Feld 3=State ... Feld 22=Starttime => Index 19.
	if len(fields) <= 19 {
		return 0, fmt.Errorf("supervisor: /proc/%d/stat zu kurz", pid)
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

// statFields liefert die Felder von /proc/<pid>/stat nach dem comm-Teil
// (Index 0 = State/Feld 3). comm kann Leerzeichen und Klammern enthalten,
// deshalb wird am letzten ')' geschnitten.
func statFields(pid int) ([]string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return nil, fmt.Errorf("supervisor: /proc/%d/stat ohne comm-Klammer", pid)
	}
	return strings.Fields(string(data[i+1:])), nil
}

// groupMembers listet alle lebenden (nicht-Zombie-)Prozesse mit
// Gruppen-ID pgid auf.
func groupMembers(pgid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // keine PID-Ordnernamen
		}
		fields, err := statFields(pid)
		if err != nil || len(fields) < 3 {
			continue
		}
		if fields[0] == "Z" {
			continue // Zombie ist bereits tot, wird nur noch gereapt
		}
		pgrp, err := strconv.Atoi(fields[2]) // Feld 5 = PGID
		if err == nil && pgrp == pgid {
			out = append(out, pid)
		}
	}
	return out
}
