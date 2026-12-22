//go:build linux

package supervisor

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// cgroup2Mount ist der Mountpunkt von cgroup v2.
const cgroup2Mount = "/sys/fs/cgroup"

// cgroup2SuperMagic ist die statfs-Magic von cgroup2fs ("cg2p").
// ACHTUNG: Der Wert 0x63672720 aus dem Task-Brief war ein Tippfehler —
// verifiziert gegen /usr/include/linux/magic.h, man7/statfs(2),
// Kernel-Quelltexte und Go x/sys: korrekt ist 0x63677270.
const cgroup2SuperMagic int64 = 0x63677270

// joinWaitSec begrenzt, wie lange Start auf den Cgroup-Beitritt des
// Shims wartet, damit ein sofortiger Cancel den Prozess nicht
// verfehlen kann.
const joinWaitSec = 5

// cgroup2Backend startet jeden Job in einer eigenen Kind-cgroup
// ("<eigene Cgroup>/diener/<ExecID>"). Getötet wird über die
// cgroup.kill-Schnittstelle (Kernel >= 5.14; Fallback: SIGKILL auf
// jedes PID aus cgroup.procs). Dieses Backend ist das einzige, das
// Verified melden darf: leere cgroup.procs plus entferntes
// Verzeichnis ist containment-Beweis, keine Vermutung.
//
// Lifecycle: identisch zum setpgid-Backend — runs[] enthaelt nur
// LAEUFende Laeufe, die Reaper-Goroutine raeumt auf und publiziert in
// den begrenzten results-Cache (Fix-Runde 1, I-1), Wait ist der
// einzige Konsument von runs[].
type cgroup2Backend struct {
	selfExe string
	mu      sync.Mutex
	// killMu serialisiert Cancel und Cleanup je Backend: Beide laufen
	// killAndVerify und raeumen dieselbe Job-Cgroup weg. Ohne
	// Serialisierung entfernt derjenige, der zuerst fertig ist, das
	// Verzeichnis, und der andere liest ENOENT => faelschlich
	// Unverified, obwohl das Containment bewiesen war (Abnahme-Fund
	// 21.12.2026). Der Erste beweist, der Zweite erbt das Ergebnis.
	killMu sync.Mutex
	// statuses ist INVARIANT nur unter killMu zu beruehren:
	// finishKill (~433/437) und Cleanup (~480/503/509) lesen und
	// schreiben dort; auch der Reaper-Evict (publishResult) nimmt
	// killMu kurz fuer sein delete. Vor der Fix-Runde 1 hat der
	// Evict unter b.mu geloescht — Map-Lese-/Schreib-Rennen gegen
	// finishKill/Cleanup mit faalem Prozessabbruch moeglich.
	statuses map[string]CleanupStatus
	runs     map[string]*run
	results  map[string]runResult
	order    []string
}

// NewCgroup2 erzeugt das cgroup2-Backend. selfExe ist der Pfad zum
// diener-Binary, mit dem der Selbst-Shim gestartet wird.
func NewCgroup2(selfExe string) Backend {
	return &cgroup2Backend{
		selfExe:  selfExe,
		statuses: make(map[string]CleanupStatus),
		runs:     make(map[string]*run),
		results:  make(map[string]runResult),
	}
}

func (b *cgroup2Backend) Name() string { return "cgroup2" }

// Available prueft drei Dinge: (a) /sys/fs/cgroup ist cgroup2fs,
// (b) die eigene Cgroup ist aus /proc/self/cgroup lesbar, (c) unter
// der eigenen Cgroup laesst sich ein Probe-Unterverzeichnis anlegen
// und wieder entfernen (Delegations-Nachweis). Bei False lautet der
// Grund-String immer laut und konkret.
func (b *cgroup2Backend) Available() (bool, string) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(cgroup2Mount, &st); err != nil {
		return false, fmt.Sprintf("%s nicht statfsbar: %v", cgroup2Mount, err)
	}
	if st.Type != cgroup2SuperMagic {
		return false, fmt.Sprintf("%s ist kein cgroup2 (statfs-Magic %#x, erwartet %#x)",
			cgroup2Mount, st.Type, cgroup2SuperMagic)
	}
	own, err := ownCgroupPath()
	if err != nil {
		return false, err.Error()
	}
	probe := filepath.Join(cgroup2Mount, own, "diener-probe")
	if err := os.Mkdir(probe, 0o755); err != nil {
		return false, fmt.Sprintf("Probe-Verzeichnis %s nicht anlegbar (cgroup-Delegation fehlt?): %v", probe, err)
	}
	if err := os.Remove(probe); err != nil {
		return false, fmt.Sprintf("Probe-Verzeichnis %s nicht entfernbar: %v", probe, err)
	}
	return true, ""
}

// ownCgroupPath liefert den Pfad der eigenen Cgroup RELATIV zum Mount
// (leer fuer "/"), gelesen aus der "0::"-Zeile von /proc/self/cgroup.
func ownCgroupPath() (string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", fmt.Errorf("/proc/self/cgroup nicht lesbar: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.Trim(rest, "/"), nil
		}
	}
	return "", errors.New("/proc/self/cgroup enthaelt keine '0::'-Zeile (kein cgroup v2?)")
}

// Start legt die Kind-cgroup an und startet den Selbst-Shim:
// "diener shim --cgroup <childPath> -- <argv...>". Der Shim meldet
// seine PID in <childPath>/cgroup.procs an und exec't dann den
// Payload. SysProcAttr bleibt ohne Setpgid — das Containment kommt
// aus der Cgroup, nicht aus der Prozessgruppe.
//
// Vereinfachung (dokumentiert): Der Shim erbt die Umgebung des
// Daemons; ein Job-Env wird vom Daemon als cmd.Env am Shim-Process
// gesetzt und vom Shim per syscall.Exec vererbt.
func (b *cgroup2Backend) Start(id string, spec ExecSpec) (*Handle, error) {
	if len(spec.Argv) == 0 {
		return nil, errors.New("supervisor: argv ist leer")
	}
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return nil, fmt.Errorf("supervisor: unzulässige ExecID %q als Cgroup-Name", id)
	}
	own, err := ownCgroupPath()
	if err != nil {
		return nil, fmt.Errorf("supervisor: %w", err)
	}
	childPath := filepath.Join(cgroup2Mount, own, "diener", id)
	if err := os.MkdirAll(childPath, 0o755); err != nil {
		return nil, fmt.Errorf("supervisor: Cgroup %s anlegen: %w", childPath, err)
	}
	if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o755); err != nil {
		os.Remove(childPath)
		return nil, fmt.Errorf("supervisor: Log-Ordner anlegen: %w", err)
	}
	logFile, err := os.OpenFile(spec.LogPath,
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Remove(childPath)
		return nil, fmt.Errorf("supervisor: Logdatei oeffnen: %w", err)
	}
	// argv[0] fest Resolve: syscall.Exec im Shim sucht nicht in PATH.
	exe, err := exec.LookPath(spec.Argv[0])
	if err != nil {
		logFile.Close()
		os.Remove(childPath)
		return nil, fmt.Errorf("supervisor: argv[0] %q nicht auffindbar: %w", spec.Argv[0], err)
	}

	// Argument-Slice zuerst bauen, dann einmal spreaden: Go verbietet
	// das Mischen individueller variadic-Argumente mit einem
	// Slice-Spread im selben Aufruf.
	shimArgs := append([]string{"shim", "--cgroup", childPath, "--", exe}, spec.Argv[1:]...)
	cmd := exec.Command(b.selfExe, shimArgs...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Bewusst KEIN Setpgid: Containment laeuft ueber die Cgroup.
	//
	// Beitritt per CLONE_INTO_CGROUP (clone3 + cgroup-FD, Go:
	// SysProcAttr.UseCgroupFD): Der Kernel legt den neuen Prozess
	// DIREKT in die Kind-Cgroup. Das ist unter nsdelegate die einzige
	// erlaubte Variante — ein nachtraegliches Schreiben von PIDs in
	// cgroup.procs ist fuer unprivilegierte Nutzer verboten (EACCES),
	// auch wenn die Cgroup-Dateien dem Nutzer gehoeren. Der Shim
	// bleibt als Rueckfallebene fuer Systeme ohne nsdelegate in der
	// Pflicht, schreibt aber nur noch, wenn der Beitritt nicht schon
	// durch die Cgroup-FD passiert ist.
	cgFD, err := os.Open(childPath)
	if err != nil {
		logFile.Close()
		os.Remove(childPath)
		return nil, fmt.Errorf("supervisor: Cgroup %s nicht oeffnbar: %w", childPath, err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		UseCgroupFD: true,
		CgroupFD:    int(cgFD.Fd()),
	}

	if err := cmd.Start(); err != nil {
		cgFD.Close()
		logFile.Close()
		os.Remove(childPath)
		return nil, fmt.Errorf("supervisor: Start %q: %w", spec.Argv[0], err)
	}
	cgFD.Close() // clone3 hat den FD beim Fork konsumiert.
	// Auf den Cgroup-Beitritt warten, damit ein sofortiger Cancel den
	// Shim nicht verfehlt (sonst koennte er nach dem Kill eintreten).
	if err := waitCgroupJoin(childPath, cmd.Process.Pid); err != nil {
		syscall.Kill(cmd.Process.Pid, syscall.SIGKILL) // best effort
		_ = cmd.Wait()
		logFile.Close()
		os.Remove(childPath)
		return nil, fmt.Errorf("supervisor: Shim (PID %d) ist nicht in die Cgroup %s eingetreten: %w",
			cmd.Process.Pid, childPath, err)
	}

	h := &Handle{
		ExecID:     id,
		Backend:    "cgroup2",
		PGID:       cmd.Process.Pid, // Nach Exec bleibt die PID dieselbe.
		CgroupPath: childPath,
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

	// Reaper-Goroutine wie im setpgid-Backend: cmd.Wait() abwarten,
	// Ergebnis publizieren, Map-Eintrag Raeumen, done schliessen.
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
		b.publishResult(r, id, res)
	}()
	return h, nil
}

// publishResult ist der Publizierungs-Schritt der Reaper-Goroutine:
// Ergebnis an den Run haengen, Run aus runs[] nehmen, Ergebnis in den
// begrenzten Cache legen und aelteste Eintraege (inkl. statuses)
// evicten. Bewusst als eigene Methode, damit der Evict-Pfad testbar
// gegen finishKill geballotet werden kann (Race-Regressionstest).
func (b *cgroup2Backend) publishResult(r *run, id string, res runResult) {
	b.mu.Lock()
	r.result = res
	delete(b.runs, id)
	if _, ok := b.results[id]; !ok {
		b.order = append(b.order, id)
		for len(b.order) > resultCacheSize {
			old := b.order[0]
			b.order = b.order[1:]
			delete(b.results, old)
			// Invariante: b.statuses wird ausschliesslich unter
			// killMu beruehrt. Der Reaper-Evict nimmt killMu kurz;
			// Reihenfolge b.mu -> killMu ist die einzige benutzte
			// Ordnung (finishKill/Cleanup halten killMu ohne b.mu).
			b.killMu.Lock()
			delete(b.statuses, old)
			b.killMu.Unlock()
		}
	}
	b.results[id] = res
	b.mu.Unlock()
	close(r.done)
}

// waitCgroupJoin wartet bounded darauf, dass PID in der Cgroup
// eingetreten ist. Schnell beendete Prozesse (PID schon fort) sind
// ebenfalls ein ok.
func waitCgroupJoin(childPath string, pid int) error {
	deadline := time.Now().Add(joinWaitSec * time.Second)
	for time.Now().Before(deadline) {
		pids, err := cgroupProcs(childPath)
		if err == nil {
			for _, p := range pids {
				if p == pid {
					return nil
				}
			}
		}
		if _, serr := os.Stat("/proc/" + strconv.Itoa(pid)); serr != nil {
			return nil // Prozess schon fort — nichts mehr zu warten.
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("Timeout nach %ds", joinWaitSec)
}

// cgroupProcs listet die in der Cgroup eingetragenen PID(s).
func cgroupProcs(childPath string) ([]int, error) {
	data, err := os.ReadFile(filepath.Join(childPath, "cgroup.procs"))
	if err != nil {
		return nil, fmt.Errorf("cgroup.procs lesen (%s): %w", childPath, err)
	}
	var out []int
	for _, f := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			continue // defensive: unparsebare Zeile ignorieren
		}
		out = append(out, pid)
	}
	return out, nil
}

// killCgroup tötet alle Mitglieder einer Cgroup. Bevorzugt wird die
// cgroup.kill-Schnittstelle; fehlt die Datei aeltere Kernel, geht ein
// SIGKILL auf jedes PID aus cgroup.procs.
func killCgroup(childPath string) error {
	killFile := filepath.Join(childPath, "cgroup.kill")
	if err := os.WriteFile(killFile, []byte("1\n"), 0o644); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cgroup.kill schreiben (%s): %w", childPath, err)
	}
	pids, err := cgroupProcs(childPath)
	if err != nil {
		return err
	}
	for _, pid := range pids {
		if kerr := syscall.Kill(pid, syscall.SIGKILL); kerr != nil &&
			!errors.Is(kerr, syscall.ESRCH) {
			log.Printf("supervisor: WARN SIGKILL %d: %v", pid, kerr)
		}
	}
	return nil
}

// removeCgroupDir entfernt das Cgroup-Verzeichnis; faellt der Versuch
// wegen nicht gereapter Zombie-Prozessen fehl, wird bis zum Deadline
// wiederholt. Rueckgabe: true, wenn das Verzeichnis weg ist.
func removeCgroupDir(childPath string, deadline time.Time) bool {
	for {
		err := os.Remove(childPath)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return true
		}
		if !time.Now().Before(deadline) {
			log.Printf("supervisor: WARN Cgroup-Verzeichnis %s bleibt nach Grace stehen (Zombies?): %v",
				childPath, err)
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (b *cgroup2Backend) lookup(id string) (*run, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.runs[id]
	if !ok {
		return nil, fmt.Errorf("supervisor: ExecID %q unbekannt", id)
	}
	return r, nil
}

func (b *cgroup2Backend) cachedResult(id string) (runResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	res, ok := b.results[id]
	return res, ok
}

// Wait blockiert bis der Prozess endet (oder das Timeout faellt).
// TimeoutSec: nach Deadline wird per cgroup.kill getötet; der
// Timeout-Exit ist KEIN Fehler (Exit != 0, err == nil).
func (b *cgroup2Backend) Wait(h *Handle) (int, error) {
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
		// Moeglicherweise ist der Prozess zwischen Timer-Feuern und
		// Kill bereits regulär fertig: erst nachschauen.
		select {
		case <-r.done:
			return finishResult(r.result)
		default:
		}
		// Ziel ist die CGROUP (nicht die PID) — Recycling ist hier
		// kein Thema, der Pfad stammt aus dem eigenen Run-Eintrag.
		// ENOENT heisst: Verzeichnis schon weg, Prozess ist tot.
		if kerr := killCgroup(r.h.CgroupPath); kerr != nil &&
			!errors.Is(kerr, os.ErrNotExist) {
			return -1, fmt.Errorf("supervisor: Timeout-kill Cgroup %s: %w", r.h.CgroupPath, kerr)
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

// finishKill serialisiert Cancel und Cleanup und merkt sich das
// Ergebnis je ExecID: Der erste Aufrufer beweist das Containment
// (killAndVerify), jeder weitere erbt sein Ergebnis, statt durch das
// inzwischen entfernte Verzeichnis ein falsches Unverified zu ziehen.
func (b *cgroup2Backend) finishKill(execID, childPath string, graceSec int) CleanupStatus {
	b.killMu.Lock()
	defer b.killMu.Unlock()
	if st, ok := b.statuses[execID]; ok {
		return st
	}
	st := b.killAndVerify(childPath, graceSec, execID)
	b.statuses[execID] = st
	return st
}

// Cancel tötet die Job-Cgroup sofort und beweist die containment:
// cgroup.procs muss leer werden (Poll bis GraceSec, Default 10), dann
// wird das Verzeichnis entfernt => Verified. Survivors nach der
// Grace => Failed. Verzeichnis schon weg => Unverified (nicht
// beweisbar) mit lauter Meldung.
func (b *cgroup2Backend) Cancel(h *Handle) CleanupStatus {
	child := h.CgroupPath
	grace := 0
	if r, err := b.lookup(h.ExecID); err == nil {
		child = r.h.CgroupPath
		grace = r.spec.GraceSec
	} else if child == "" {
		log.Printf("supervisor: WARN Cancel fuer unbekannte ExecID %q ohne CgroupPath — nichts zu töten", h.ExecID)
		return Unverified
	} else {
		log.Printf("supervisor: WARN Cancel fuer ExecID %q ohne Run-Eintrag — töte ueber CgroupPath %s", h.ExecID, child)
	}
	return b.finishKill(h.ExecID, child, grace)
}

// Cleanup prüft nach NORMALEM Ende: leere Cgroup + entfernbares
// Verzeichnis => Verified. Uebrige Mitglieder werden nachgetötet;
// Survivors danach => Failed. Der gesamte Pfad laeuft unter killMu —
// sonst kann Cleanup parallel zum laufenden Cancel dieselbe Cgroup
// leerraeumen und entfernen und Cancel pollt in ein verschwundenes
// Verzeichnis (Abnahme-Fund 21.12.2026: falsches Unverified).
func (b *cgroup2Backend) Cleanup(h *Handle) CleanupStatus {
	child := h.CgroupPath
	grace := 0
	if r, err := b.lookup(h.ExecID); err == nil {
		child = r.h.CgroupPath
		grace = r.spec.GraceSec
	}
	if child == "" {
		log.Printf("supervisor: FEHLER Cleanup fuer %q ohne CgroupPath", h.ExecID)
		return Unverified
	}
	b.killMu.Lock()
	defer b.killMu.Unlock()
	if st, ok := b.statuses[h.ExecID]; ok {
		// Verzeichnis schon weg und Cancel/Cleanup hat das
		// Containment bereits bewiesen — Ergebnis erben.
		return st
	}
	if _, err := os.Stat(child); err != nil {
		if os.IsNotExist(err) {
			log.Printf("supervisor: WARN Cleanup %q: Cgroup-Verzeichnis %s ist schon weg — nicht beweisbar", h.ExecID, child)
			return Unverified
		}
		log.Printf("supervisor: FEHLER Cleanup %q: %s nicht prüfbar: %v", h.ExecID, child, err)
		return Failed
	}
	pids, err := cgroupProcs(child)
	if err != nil {
		log.Printf("supervisor: FEHLER Cleanup %q: %v", h.ExecID, err)
		return Failed
	}
	if len(pids) == 0 {
		// Leer: Raeumen (Retry bei Zombies), dann erst Verified.
		if !removeCgroupDir(child, time.Now().Add(removeRetrySec*time.Second)) {
			return Failed
		}
		b.statuses[h.ExecID] = Verified
		return Verified
	}
	// Survivors nach normalem Ende: nachtoeten wie bei Cancel
	// (killAndVerify erwartet die killMu bereits gehalten).
	st := b.killAndVerify(child, grace, h.ExecID)
	b.statuses[h.ExecID] = st
	return st
}

// removeRetrySec ist das EIGENE Retry-Budget von removeCgroupDir:
// der Poll-Deadline von killAndVerify ist an dieser Stelle bereits
// erschöpft, daher ein frisches Fenster statt des Rests (M-1).
const removeRetrySec = 2

// decideStatus ist die reine Entscheidungslogik von killAndVerify und
// Cleanup: Verified gibt es NUR, wenn cgroup.procs leer war UND das
// Verzeichnis entfernt wurde (Versprechen aus Commit a063f48).
// Ein Entferne-Fehler => Failed (I-1), ein fremder Lesefehler =>
// Failed (M-2 — aus einem Fehler kann man "leer" nicht ableiten),
// ENOENT => Unverified (Cgroup weg, nicht beweisbar).
func decideStatus(readErr error, procsEmpty, removeOK bool) CleanupStatus {
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return Unverified
		}
		return Failed
	}
	if !procsEmpty || !removeOK {
		return Failed
	}
	return Verified
}

// killAndVerify ist der gemeinsame Kern von Cancel und Cleanup:
// cgroup.kill, bis cgroup.procs leer ist pollen (grace, Default 10),
// Verzeichnis mit eigenem Remove-Budget entfernen => Verified nur
// wenn leer UND entfernt; Survivors, Entferne-Fehler oder fremde
// Lesefehler => Failed.
func (b *cgroup2Backend) killAndVerify(childPath string, graceSec int, id string) CleanupStatus {
	if graceSec <= 0 {
		graceSec = 10
	}
	if _, err := os.Stat(childPath); err != nil {
		if os.IsNotExist(err) {
			log.Printf("supervisor: WARN %q: Cgroup-Verzeichnis %s ist schon weg — Containment nicht beweisbar", id, childPath)
			return Unverified
		}
		log.Printf("supervisor: FEHLER %q: Cgroup-Verzeichnis %s nicht prüfbar: %v", id, childPath, err)
		return Failed
	}
	if err := killCgroup(childPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			log.Printf("supervisor: WARN %q: Cgroup %s waehrend dem Kill verschwunden — nicht beweisbar", id, childPath)
			return Unverified
		}
		log.Printf("supervisor: FEHLER %q: Killen von %s: %v", id, childPath, err)
		return Failed
	}
	deadline := time.Now().Add(time.Duration(graceSec) * time.Second)
	for it := 0; time.Now().Before(deadline); it++ {
		pids, err := cgroupProcs(childPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				log.Printf("supervisor: WARN %q: Cgroup %s waehrend dem Pollen verschwunden (Iteration %d) — nicht beweisbar", id, childPath, it)
				return Unverified
			}
			log.Printf("supervisor: FEHLER %q: cgroup.procs-Poll: %v", id, err)
			return Failed
		}
		if len(pids) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Nachlese mit eigenem Fehler-Verhalten: leer ist nur, was auch
	// gelesen werden kann. ENOENT => nicht beweisbar (Unverified),
	// jeder andere Lesefehler => Failed (M-2, wie im Poll-Loop oben) —
	// ein Fehler darf niemals als "leer" durchgehen.
	pids, err := cgroupProcs(childPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("supervisor: FEHLER %q: cgroup.procs-Nachlese in %s: %v", id, childPath, err)
		return Failed
	}
	procsEmpty := err == nil && len(pids) == 0
	if err == nil && !procsEmpty {
		log.Printf("supervisor: FEHLER %q: Survivors nach %ds in %s: %v", id, graceSec, childPath, pids)
	}
	// Verzeichnis mit EIGENEM frischem Remove-Budget entfernen (M-1):
	// die Poll-Deadline ist hier erschöpft. Entferne-Fehler => Failed
	// (I-1) — Verified nur mit leerer cgroup.procs UND entferntem
	// Verzeichnis.
	removeOK := removeCgroupDir(childPath, time.Now().Add(removeRetrySec*time.Second))
	return decideStatus(err, procsEmpty, removeOK)
}
