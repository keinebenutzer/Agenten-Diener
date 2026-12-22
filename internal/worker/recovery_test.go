//go:build linux

package worker

// Tests des Restart-Kills (I-1): die Entscheidungslogik als reiner
// Tabellentest, plus Integrationstests mit echten setpgid-Prozessen —
// ein Kind muss sterben, eine recycelte/weggefallene PID darf NICHT
// getötet werden.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"agenten-diener/internal/store"
	"agenten-diener/internal/supervisor"
)

// TestDecideRestartKill: die reine Entscheidungslogik — existiert etwas
// und passt die Identität, wird getötet; sonst stale_pid (nie per
// nackter PID bei Cgroup-Jobs, nie bei recycelter PID).
func TestDecideRestartKill(t *testing.T) {
	faelle := []struct {
		name string
		obs  restartObs
		want restartAction
	}{
		// Cgroup-Jobs: nur ueber die Cgroup, nie per nackter PID.
		{"cgroup_mit_procesen", restartObs{CgroupPath: "/sys/fs/cgroup/diener/j-1", CgroupDirExists: true, CgroupProcs: 2, PGID: 4242, StartTicks: 7}, actCgroupKill},
		{"cgroup_verzeichnis_weg", restartObs{CgroupPath: "/sys/fs/cgroup/diener/j-1"}, actStalePID},
		{"cgroup_leer", restartObs{CgroupPath: "/sys/fs/cgroup/diener/j-1", CgroupDirExists: true, CgroupProcs: 0}, actStalePID},
		// Cgroup hat Vorrang: auch mit aufgezeichneter PGID wird nie
		// per nackter PID getötet.
		{"cgroup_schlaegt_pgid", restartObs{CgroupPath: "/cg", CgroupDirExists: true, CgroupProcs: 1, PGID: 99, ProcExists: true, ProcTicks: 1}, actCgroupKill},
		// Kein Prozess-Record ueberhaupt.
		{"kein_record", restartObs{}, actNone},
		// setpgid-Pfad mit StartTicks-Gate.
		{"setpgid_ticks_passen", restartObs{PGID: 4242, StartTicks: 77, ProcExists: true, ProcTicks: 77}, actPGIDKill},
		{"setpgid_proc_weg", restartObs{PGID: 4242, StartTicks: 77}, actStalePID},
		{"setpgid_pid_recycelt", restartObs{PGID: 4242, StartTicks: 77, ProcExists: true, ProcTicks: 12345}, actStalePID},
		{"setpgid_ticks_unbekannt", restartObs{PGID: 4242, ProcExists: true, ProcTicks: 77}, actStalePID},
	}
	for _, f := range faelle {
		t.Run(f.name, func(t *testing.T) {
			action, reason := decideRestartKill(f.obs)
			if action != f.want {
				t.Errorf("decideRestartKill(%+v) = %d (%q), wollen %d", f.obs, action, reason, f.want)
			}
			if reason == "" {
				t.Error("reason ist leer — jede Entscheidung muss erklaerbar sein")
			}
		})
	}
}

// seedProcJob legt einen running-Job mit eigener BootID und Prozess-
// spalten (pgid, start_ticks) an — der Ausgangspunkt des Restart-Kills.
func seedProcJob(t *testing.T, st *store.Store, jobID, bootID string, pgid int, startTicks uint64) {
	t.Helper()
	r := &store.JobRecord{
		JobID:       jobID,
		AgentID:     "agent-1",
		RequestID:   "req-" + jobID,
		Capability:  "exec",
		PayloadJSON: `{"argv":["sleep","60"]}`,
		State:       "running",
		BootID:      bootID,
		PGID:        pgid,
		StartTicks:  startTicks,
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	if _, _, conflict, err := st.CreateJobIdempotent(r, r.PayloadJSON); err != nil || conflict {
		t.Fatalf("seedProcJob %s: %v (conflict=%v)", jobID, err, conflict)
	}
}

// freePID liefert eine garantiert nicht existierende PID: ueber der
// kernel-eigenen pid_max liegt nie eine vergebene PID.
func freePID(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile("/proc/sys/kernel/pid_max")
	if err != nil {
		t.Skipf("pid_max nicht lesbar: %v", err)
	}
	max, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Skipf("pid_max nicht parsebar: %v", err)
	}
	pid := max + 1
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !os.IsNotExist(err) {
		t.Skipf("PID %d existiert doch — Testumgebung unerwartet", pid)
	}
	return pid
}

// procAlive meldet, ob /proc/<pid> existiert.
func procAlive(pid int) bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

// TestRestartKillSetpgidChildDies: Integrationstest mit einem echten
// setpgid-gestarteten sleep-Kind: Start ueber den Supervisor, Handle
// "leaken" (kein Cancel/Wait — als waere der Daemon gestorben), pgid/
// start_ticks als running-Job mit eigener BootID aufzeichnen und den
// Recovery-Pfad laufen lassen. Das Kind muss sterben, der Job
// interrupted + cleanup=unverified sein (Hartregel: setpgid behauptet
// niemals verified).
func TestRestartKillSetpgidChildDies(t *testing.T) {
	be := supervisor.NewSetpgid()
	if ok, reason := be.Available(); !ok {
		t.Skipf("setpgid-Backend nicht verfuegbar: %s", reason)
	}
	logDir := t.TempDir()
	h, err := be.Start("leak-1", supervisor.ExecSpec{
		Argv:    []string{"sleep", "60"},
		LogPath: filepath.Join(logDir, "leak.log"),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Handle leaken: kein Cancel/Wait — wie beim Daemon-Tod. Falls der
	// Test vorher scheitert, tötet der Cleanup das Kind nach.
	t.Cleanup(func() { _ = syscall.Kill(-h.PGID, syscall.SIGKILL) })
	if h.PGID == 0 || h.StartTicks == 0 {
		t.Skipf("Handle ohne Prozess-Identitaet (PGID=%d, StartTicks=%d) — Integration nicht moeglich", h.PGID, h.StartTicks)
	}
	if !procAlive(h.PGID) {
		t.Skipf("Kind %d ist schon fort — Integration nicht moeglich", h.PGID)
	}

	env := newWorkerEnv(t)
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	seedProcJob(t, env.st, "j-leak", w.bootID, h.PGID, h.StartTicks)

	if err := w.Startup(); err != nil {
		t.Fatalf("Startup: %v", err)
	}

	// Das Kind muss sterben: /proc/<pgid> verschwindet (der Reaper-
	// Goroutine des Backends reappt das Zombie nach dem SIGKILL).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && procAlive(h.PGID) {
		time.Sleep(50 * time.Millisecond)
	}
	if procAlive(h.PGID) {
		t.Fatalf("Kind %d lebt nach dem Restart-Kill weiter", h.PGID)
	}

	waitForState(t, env.st, "j-leak", "interrupted")
	got := readResult(t, env, "j-leak")
	if got.Cleanup != string(supervisor.Unverified) {
		t.Errorf("outbox Cleanup = %q, wollen unverified (Hartregel setpgid)", got.Cleanup)
	}
	if !strings.Contains(got.Detail, "cleanup=unverified") {
		t.Errorf("outbox Detail nennt den Cleanup-Status nicht: %q", got.Detail)
	}
	if !strings.Contains(got.Detail, "daemon neu gestartet") {
		t.Errorf("outbox Detail = %q", got.Detail)
	}
	ev := findEvent(t, env.j, "interrupted", "j-leak")
	if !strings.Contains(ev.Detail, "cleanup=unverified") {
		t.Errorf("Journal-Event nennt den Cleanup-Status nicht: %q", ev.Detail)
	}
}

// TestRestartKillStalePIDNoKill: eine PID, die nicht passt, wird NIE
// getötet — der Job wird trotzdem als interrupted gemeldet, mit
// cleanup=stale_pid. (a) bogus pgid: /proc-Eintrag existiert nicht;
// (b) echtes Kind mit falschen Startticks im Record (PID recycelt
// simuliert): das Kind muss ueberleben.
func TestRestartKillStalePIDNoKill(t *testing.T) {
	t.Run("bogus_pgid", func(t *testing.T) {
		pid := freePID(t)
		env := newWorkerEnv(t)
		w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
		seedProcJob(t, env.st, "j-bogus", w.bootID, pid, 12345)

		if err := w.Startup(); err != nil {
			t.Fatalf("Startup: %v", err)
		}
		waitForState(t, env.st, "j-bogus", "interrupted")
		got := readResult(t, env, "j-bogus")
		if got.Cleanup != cleanupStalePID {
			t.Errorf("Cleanup = %q, wollen stale_pid", got.Cleanup)
		}
		// Kein Kill: die bogus-PID existiert weiterhin nicht und es
		// wurde nichts getötet.
		if procAlive(pid) {
			t.Errorf("bogus PID %d existiert jetzt doch", pid)
		}
	})

	t.Run("recycelte_pid_ueberlebt", func(t *testing.T) {
		be := supervisor.NewSetpgid()
		if ok, reason := be.Available(); !ok {
			t.Skipf("setpgid-Backend nicht verfuegbar: %s", reason)
		}
		logDir := t.TempDir()
		h, err := be.Start("stale-1", supervisor.ExecSpec{
			Argv:    []string{"sleep", "60"},
			LogPath: filepath.Join(logDir, "stale.log"),
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-h.PGID, syscall.SIGKILL) })
		if h.PGID == 0 || h.StartTicks == 0 {
			t.Skipf("Handle ohne Prozess-Identitaet (PGID=%d, StartTicks=%d)", h.PGID, h.StartTicks)
		}

		env := newWorkerEnv(t)
		w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
		// Bewusst FALSCHE Startticks: die Identität passt nicht, die
		// PID waere recycelt — kein Kill.
		seedProcJob(t, env.st, "j-stale", w.bootID, h.PGID, h.StartTicks+12345)

		if err := w.Startup(); err != nil {
			t.Fatalf("Startup: %v", err)
		}
		waitForState(t, env.st, "j-stale", "interrupted")
		got := readResult(t, env, "j-stale")
		if got.Cleanup != cleanupStalePID {
			t.Errorf("Cleanup = %q, wollen stale_pid", got.Cleanup)
		}
		// Das Kind muss ueberleben — bei recycelter PID wird NICHT
		// getötet.
		if !procAlive(h.PGID) {
			t.Fatalf("Kind %d wurde trotz Tick-Mismatch getötet", h.PGID)
		}
	})
}

// TestRestartKillCgroupFakeDir: Cgroup-Pfad in einem Temp-Verzeichnis —
// cgroup.kill wird geschrieben, ein Helfer leert cgroup.procs (Kill-
// Simulation) und entfernt danach die Dateien (wie es echte cgroupfs-
// Dateien tun, wenn die Cgroup leer ist): verified + Verzeichnis weg.
// Die Poll-Budgets werden fuer den Test kurz gestellt.
func TestRestartKillCgroupFakeDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fake-cgroup")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	procsFile := filepath.Join(dir, "cgroup.procs")
	if err := os.WriteFile(procsFile, []byte("4242\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// Kill-Simulation: nach 100 ms wird cgroup.procs leer, nach 600 ms
	// verschwinden die (virtual) Dateien — wie in einer echten,
	// geleerten Cgroup.
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(procsFile, nil, 0o644)
		time.Sleep(500 * time.Millisecond)
		_ = os.Remove(procsFile)
		_ = os.Remove(filepath.Join(dir, "cgroup.kill"))
	}()

	oldPoll, oldSurv := restartCgroupPollBudget, restartSurvivorBudget
	restartCgroupPollBudget, restartSurvivorBudget = 3*time.Second, 3*time.Second
	t.Cleanup(func() { restartCgroupPollBudget, restartSurvivorBudget = oldPoll, oldSurv })

	status, detail := killCgroupRecovered(dir)
	if status != string(supervisor.Verified) {
		t.Errorf("status = %q (%s), wollen verified", status, detail)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("cgroup-Verzeichnis %s ist noch da: %v", dir, err)
	}
}

// TestRestartKillCgroupSurvivors: eine Cgroup, deren procs nie leer
// wird, meldet failed (Survivors) — das Verzeichnis bleibt stehen.
func TestRestartKillCgroupSurvivors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fake-cgroup")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	procsFile := filepath.Join(dir, "cgroup.procs")
	if err := os.WriteFile(procsFile, []byte("4242\n4243\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	oldPoll := restartCgroupPollBudget
	restartCgroupPollBudget = 300 * time.Millisecond
	t.Cleanup(func() { restartCgroupPollBudget = oldPoll })

	status, detail := killCgroupRecovered(dir)
	if status != string(supervisor.Failed) {
		t.Errorf("status = %q (%s), wollen failed", status, detail)
	}
	if !strings.Contains(detail, "4242") {
		t.Errorf("detail nennt die Survivors nicht: %q", detail)
	}
	if _, err := os.Stat(procsFile); err != nil {
		t.Errorf("cgroup.procs wurde verloren: %v", err)
	}
}

// TestRestartKillNoRecord: ein Job ohne jeglichen Prozess-Record
// (keine cgroup, keine pgid) wird nicht angefasst — cleanup=no_process.
func TestRestartKillNoRecord(t *testing.T) {
	env := newWorkerEnv(t)
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	seedProcJob(t, env.st, "j-ohne", w.bootID, 0, 0)

	if err := w.Startup(); err != nil {
		t.Fatalf("Startup: %v", err)
	}
	waitForState(t, env.st, "j-ohne", "interrupted")
	got := readResult(t, env, "j-ohne")
	if got.Cleanup != cleanupNoProcess {
		t.Errorf("Cleanup = %q, wollen no_process", got.Cleanup)
	}
}

// TestProcStartTicks: die /proc-Leser fuer die Identitaets-Pruefung —
// Feld 22 des eigenen Prozesses muss lesbar und plausibel sein.
func TestProcStartTicks(t *testing.T) {
	if got, err := procStartTicks(os.Getpid()); err != nil || got == 0 {
		t.Errorf("Startticks des eigenen Prozesses = %d, %v — /proc-Leser kaputt?", got, err)
	}
	if _, err := procStartTicks(999999999); err == nil {
		t.Error("procStartTicks auf fehlende PID: wollen Fehler")
	}
}
