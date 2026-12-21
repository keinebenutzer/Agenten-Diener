package worker

// Restart-Kill: Beim Daemon-Neustart laufen die Prozesse der alten
// Instanz oft weiter. Diese Datei entscheidet pro unterbrochenem Job, ob
// der alte Prozess noch identifizierbar ist und getötet werden darf —
// BEVOR der Job als interrupted erklaert wird.
//
// Hartregeln:
//   - Cgroup-Jobs werden NIE per nackter PID getötet, nur ueber die
//     Cgroup (cgroup.kill) — eine recycelte PID duerfe keinen
//     Unschuldigen erwischen.
//   - Der setpgid-Pfad tötet nur, wenn die Startzeit des Prozesses
//     (Feld 22 von /proc/<pid>/stat) zu den aufgezeichneten StartTicks
//     passt; sonst ist die PID recycelt und es wird NICHTS getötet.
//   - Der setpgid-Pfad kann niemals "verified" behaupten: containment
//     einer Prozessgruppe ist aus /proc nicht beweisbar (Hartregel).
//
// Die Entscheidung selbst (existiert etwas? passt die Identität?) ist
// eine reine Funktion auf restartObs — keine Syscalls — und wird als
// Tabellentest geprueft; das Einsammeln der Fakten und das Ausfuehren
// der Kills liegen daneben.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agenten-diener/internal/store"
	"agenten-diener/internal/supervisor"
)

// restartAction ist die Entscheidung des Restart-Kills.
type restartAction int

const (
	// actNone: kein Prozess-Record — nichts zu tun.
	actNone restartAction = iota
	// actStalePID: aufgezeichneter Prozess ist weg oder die Identitaet
	// ist nicht beweisbar — kein Kill (stale_pid).
	actStalePID
	// actCgroupKill: die Cgroup ueber cgroup.kill töten.
	actCgroupKill
	// actPGIDKill: die Prozessgruppe per SIGKILL töten (erst wenn das
	// StartTicks-Gate passt).
	actPGIDKill
)

// restartObs traegt die aufgezeichneten Fakten (aus dem Job-Record) und
// die beobachteten Fakten (aus Cgroup//proc) in die Entscheidung.
type restartObs struct {
	// Aufgezeichnet (Job-Record):
	CgroupPath string
	PGID       int
	StartTicks uint64
	// Beobachtet (Systemzustand):
	CgroupDirExists bool
	CgroupProcs     int    // Prozessanzahl in cgroup.procs
	ProcExists      bool   // /proc/<pgid> vorhanden
	ProcTicks       uint64 // Feld 22 von /proc/<pgid>/stat
}

// decideRestartKill ist die reine Entscheidung: aus aufgezeichneten und
// beobachteten Fakten folgt, was zu tun ist. Keine Syscalls — damit als
// Tabellentest pruefbar. Cgroup-Jobs bekommen Vorrang: sie werden nie
// per nackter PID getötet.
func decideRestartKill(obs restartObs) (restartAction, string) {
	if obs.CgroupPath != "" {
		if !obs.CgroupDirExists {
			return actStalePID, fmt.Sprintf("cgroup-Verzeichnis %s ist weg — nichts zu töten", obs.CgroupPath)
		}
		if obs.CgroupProcs == 0 {
			return actStalePID, fmt.Sprintf("cgroup %s ist leer — Prozess schon beendet", obs.CgroupPath)
		}
		return actCgroupKill, fmt.Sprintf("cgroup %s hat %d Prozess(e) — cgroup.kill", obs.CgroupPath, obs.CgroupProcs)
	}
	if obs.PGID == 0 {
		return actNone, "kein Prozess-Record (cgroup_path leer, pgid 0)"
	}
	if obs.StartTicks == 0 {
		return actStalePID, fmt.Sprintf("pgid %d ohne aufgezeichnete start_ticks — Identitaet nicht beweisbar, kein Kill (Recycling-Schutz)", obs.PGID)
	}
	if !obs.ProcExists {
		return actStalePID, fmt.Sprintf("/proc/%d ist weg — Prozess fort, kein Kill", obs.PGID)
	}
	if obs.ProcTicks != obs.StartTicks {
		return actStalePID, fmt.Sprintf("/proc/%d Startticks %d != aufgezeichnet %d — PID recycelt, kein Kill", obs.PGID, obs.ProcTicks, obs.StartTicks)
	}
	return actPGIDKill, fmt.Sprintf("Startticks von /proc/%d passen (%d) — SIGKILL auf Gruppe %d", obs.PGID, obs.ProcTicks, obs.PGID)
}

// Cleanup-Status fuer Restart-Kills ohne Kill-Ergebnis. verified,
// unverified und failed kommen vom Supervisor-Cleanup-Verzeichnis.
const (
	// cleanupStalePID: aufgezeichneter Prozess ist weg oder die
	// Identitaet ist nicht beweisbar — kein Kill versucht.
	cleanupStalePID = "stale_pid"
	// cleanupNoProcess: der Job ueberhaupt keinen Prozess-Record hat.
	cleanupNoProcess = "no_process"
)

// Poll-Budgets des Restart-Kills. Variablen, damit Tests sie kurz
// stellen koennen; das 5s-Budget fuer die Cgroup kommt aus dem Auftrag.
var (
	restartCgroupPollBudget = 5 * time.Second
	restartSurvivorBudget   = 2 * time.Second
	restartPollStep         = 100 * time.Millisecond
)

// restartOutcome ist das Ergebnis des Restart-Kills fuer einen
// unterbrochenen Job: der Status (verified|unverified|failed|stale_pid|
// no_process) und ein Detail, das in Journal und Outbox wandert.
type restartOutcome struct {
	action restartAction
	status string
	detail string
}

// restartKill raeumt den noch laufenden alten Prozess eines
// unterbrochenen Jobs auf — bevor der Job als interrupted erklaert
// wird. Die Entscheidung (killen oder stale_pid?) ist die reine
// decideRestartKill; hier werden die Fakten eingesammelt und der
// Entschluss ausgefuehrt. Panic-sicher: ein kaputter Kill bringt den
// Startup nicht um.
func (w *Worker) restartKill(job *store.JobRecord) (outcome restartOutcome) {
	defer func() {
		if r := recover(); r != nil {
			outcome = restartOutcome{status: string(supervisor.Failed), detail: fmt.Sprintf("Restart-Kill fuer Job %s ist gepanict: %v", job.JobID, r)}
		}
	}()

	obs := restartObs{CgroupPath: job.CgroupPath, PGID: job.PGID, StartTicks: job.StartTicks}

	// Cgroup beobachten (nur wenn aufgezeichnet):
	if obs.CgroupPath != "" {
		if _, err := os.Stat(obs.CgroupPath); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return restartOutcome{status: string(supervisor.Failed), detail: fmt.Sprintf("cgroup-Verzeichnis %s nicht pruefbar: %v", obs.CgroupPath, err)}
			}
			// Verzeichnis weg: nichts zu töten (stale_pid).
		} else {
			obs.CgroupDirExists = true
			pids, err := readCgroupProcs(obs.CgroupPath)
			if err != nil {
				return restartOutcome{status: string(supervisor.Failed), detail: fmt.Sprintf("cgroup.procs in %s nicht lesbar: %v", obs.CgroupPath, err)}
			}
			obs.CgroupProcs = len(pids)
		}
	} else if obs.PGID != 0 {
		// /proc beobachten (setpgid-Pfad):
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", obs.PGID)); err == nil {
			obs.ProcExists = true
			if ticks, err := procStartTicks(obs.PGID); err == nil {
				obs.ProcTicks = ticks
			}
			// Stat unlesbar: ProcTicks bleibt 0 -> die Entscheidung
			// passt nicht -> kein Kill (sichere Richtung).
		}
	}

	action, reason := decideRestartKill(obs)
	switch action {
	case actCgroupKill:
		status, detail := killCgroupRecovered(obs.CgroupPath)
		return restartOutcome{action: action, status: status, detail: detail}
	case actPGIDKill:
		status, detail := killPGIDRecovered(obs.PGID)
		return restartOutcome{action: action, status: status, detail: detail}
	case actStalePID:
		return restartOutcome{action: action, status: cleanupStalePID, detail: reason}
	default:
		return restartOutcome{action: action, status: cleanupNoProcess, detail: reason}
	}
}

// killCgroupRecovered tötet eine Cgroup ueber cgroup.kill (Fallback:
// SIGKILL auf jedes PID aus cgroup.procs, wie supervisor.killCgroup),
// pollt bis procs leer ist und entfernt das Verzeichnis. Verified nur
// mit leerer cgroup.procs UND entferntem Verzeichnis — das
// Supervisor-Versprechen.
func killCgroupRecovered(path string) (string, string) {
	if err := writeCgroupKill(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return string(supervisor.Unverified), fmt.Sprintf("cgroup %s ist waehrend dem Kill verschwunden — nicht beweisbar", path)
		}
		return string(supervisor.Failed), fmt.Sprintf("Killen von %s: %v", path, err)
	}
	deadline := time.Now().Add(restartCgroupPollBudget)
	for {
		pids, err := readCgroupProcs(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return string(supervisor.Unverified), fmt.Sprintf("cgroup %s ist waehrend dem Pollen verschwunden — nicht beweisbar", path)
			}
			return string(supervisor.Failed), fmt.Sprintf("cgroup.procs-Poll in %s: %v", path, err)
		}
		if len(pids) == 0 {
			break
		}
		if !time.Now().Before(deadline) {
			return string(supervisor.Failed), fmt.Sprintf("Survivors nach %s in %s: %v", restartCgroupPollBudget, path, pids)
		}
		time.Sleep(restartPollStep)
	}
	// procs leer: Verzeichnis entfernen (Zombies koennen es kurz
	// besetzt halten).
	if !removeDirRetry(path, restartSurvivorBudget) {
		return string(supervisor.Failed), fmt.Sprintf("cgroup %s ist leer, aber das Verzeichnis bleibt stehen", path)
	}
	return string(supervisor.Verified), fmt.Sprintf("cgroup %s geleert und Verzeichnis entfernt", path)
}

// killPGIDRecovered tötet eine Prozessgruppe per SIGKILL (wird nur nach
// passendem StartTicks-Gate aufgerufen) und sucht danach Survivors in
// /proc — wie setpgid Cancel. Hartregel: dieser Pfad kann niemals
// verified behaupten; hoehstens unverified (keine Survivor gefunden).
func killPGIDRecovered(pgid int) (string, string) {
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return cleanupStalePID, fmt.Sprintf("Gruppe %d war schon fort (ESRCH) — kein Kill mehr moeglich", pgid)
		}
		return string(supervisor.Failed), fmt.Sprintf("SIGKILL auf Gruppe %d: %v", pgid, err)
	}
	deadline := time.Now().Add(restartSurvivorBudget)
	for {
		if len(procGroupMembers(pgid)) == 0 {
			return string(supervisor.Unverified), fmt.Sprintf("Gruppe %d per SIGKILL beendet, keine Survivor mehr — containment bleibt unbelegt (Hartregel setpgid)", pgid)
		}
		if !time.Now().Before(deadline) {
			return string(supervisor.Failed), fmt.Sprintf("Survivors nach %s in Gruppe %d: %v", restartSurvivorBudget, pgid, procGroupMembers(pgid))
		}
		time.Sleep(restartPollStep)
	}
}

// readCgroupProcs liest cgroup.procs (eine PID pro Zeile).
func readCgroupProcs(path string) ([]int, error) {
	data, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	var out []int
	for _, f := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(f); err == nil {
			out = append(out, pid)
		}
	}
	return out, nil
}

// writeCgroupKill tötet eine Cgroup ueber die cgroup.kill-Schnittstelle;
// aeltere Kernel ohne diese Datei bekommen ein SIGKILL auf jedes PID
// aus cgroup.procs (gleicher Fallback wie supervisor.killCgroup — die
// PIDs kommen aus der Cgroup selbst, nicht aus einer aufgezeichneten
// PGID).
func writeCgroupKill(path string) error {
	killFile := filepath.Join(path, "cgroup.kill")
	if err := os.WriteFile(killFile, []byte("1\n"), 0o644); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	pids, err := readCgroupProcs(path)
	if err != nil {
		return err
	}
	var kerrs []string
	for _, pid := range pids {
		if kerr := syscall.Kill(pid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
			kerrs = append(kerrs, fmt.Sprintf("SIGKILL %d: %v", pid, kerr))
		}
	}
	if len(kerrs) > 0 {
		return errors.New(strings.Join(kerrs, "; "))
	}
	return nil
}

// removeDirRetry entfernt ein Verzeichnis und wiederholt bis zum Budget
// (nicht gereapte Zombies koennen es kurz besetzt halten).
func removeDirRetry(path string, budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		err := os.Remove(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(restartPollStep)
	}
}

// procStatFields liefert die Felder von /proc/<pid>/stat nach dem
// comm-Teil (Index 0 = State/Feld 3). comm kann Leerzeichen und Klammern
// enthalten, deshalb wird am letzten ')' geschnitten.
func procStatFields(pid int) ([]string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return nil, fmt.Errorf("/proc/%d/stat ohne comm-Klammer", pid)
	}
	return strings.Fields(string(data[i+1:])), nil
}

// procStartTicks liest Feld 22 (Startzeit in Clock-Ticks) aus
// /proc/<pid>/stat — das Identitaets-Gate des Restart-Kills.
func procStartTicks(pid int) (uint64, error) {
	fields, err := procStatFields(pid)
	if err != nil {
		return 0, err
	}
	// Nach ')': Feld 3=State ... Feld 22=Starttime => Index 19.
	if len(fields) <= 19 {
		return 0, fmt.Errorf("/proc/%d/stat zu kurz", pid)
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

// procGroupMembers listet alle lebenden (nicht-Zombie-)Prozesse mit
// Gruppen-ID pgid — derselbe Scan wie setpgid Cancel, worker-lokal,
// weil nach dem Neustart die runs des alten Daemons nirgends mehr
// registriert sind.
func procGroupMembers(pgid int) []int {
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
		fields, err := procStatFields(pid)
		if err != nil || len(fields) < 3 {
			continue
		}
		if fields[0] == "Z" {
			continue // Zombie ist bereits tot, wird nur noch gereapt
		}
		if pgrp, err := strconv.Atoi(fields[2]); err == nil && pgrp == pgid { // Feld 5 = PGID
			out = append(out, pid)
		}
	}
	return out
}
