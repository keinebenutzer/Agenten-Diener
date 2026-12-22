//go:build windows

package worker

import (
	"fmt"

	"agenten-diener/internal/store"
	"agenten-diener/internal/supervisor"
)

// restartKill ist auf Windows strukturell ein No-op (Spec 2b,
// Builder-Check #1): der tote Daemon hielt ein Job Object mit
// KILL_ON_JOB_CLOSE. Sein Prozess-Ende hat alle Handles geschlossen —
// die Kernel-Garantie hat die Mitglieder laengst getoetet, bevor eine
// neue Daemon-Generation hochkommt. Es wird NIE per nackter PID
// getoetet (PID-Recycling-Schutz, Hartregel wie auf Linux).
//
// Status ehrlich: unverified. Die Garantie ist logisch zwingend, aber
// posthart nicht beobachtbar — das Job-Handle existiert nicht mehr,
// Windows listet keine Job-Mitglieder, und ein Poll der Root-PID
// koennte ein recyceltes PID erwischen. verified bleibt dem Live-Pfad
// (Cancel/Cleanup mit offenem Handle) vorbehalten.
func (w *Worker) restartKill(job *store.JobRecord) (outcome restartOutcome) {
	defer func() {
		if r := recover(); r != nil {
			outcome = restartOutcome{status: string(supervisor.Failed), detail: fmt.Sprintf("Restart-Kill fuer Job %s ist gepanict: %v", job.JobID, r)}
		}
	}()

	if job.CgroupPath != "" {
		// Kann nicht vorkommen: pickBackend laesst auf Windows nur
		// jobobject. Waere ein Record mit Cgroup-Pfad da, ist die DB
		// auslaendisch — laut abbrechen, nicht raten.
		return restartOutcome{status: string(supervisor.Failed), detail: fmt.Sprintf("Job %s traegt eine Cgroup-Pfad (%s) — Record aus fremder Backend-Welt, kein Kill", job.JobID, job.CgroupPath)}
	}
	if job.PGID == 0 {
		return restartOutcome{status: cleanupNoProcess, detail: "kein Prozess-Record (jobobject: pgid 0)"}
	}
	return restartOutcome{status: string(supervisor.Unverified), detail: fmt.Sprintf("jobobject: Root-PID %d — Kinder starben mit dem Handle des toten Daemons (Kill-on-Close-Garantie); postharter Beweis nicht moeglich", job.PGID)}
}
