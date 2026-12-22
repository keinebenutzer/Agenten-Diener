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

import "fmt"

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

// restartOutcome ist das Ergebnis des Restart-Kills fuer einen
// unterbrochenen Job: der Status (verified|unverified|failed|stale_pid|
// no_process) und ein Detail, das in Journal und Outbox wandert.
type restartOutcome struct {
	action restartAction
	status string
	detail string
}
