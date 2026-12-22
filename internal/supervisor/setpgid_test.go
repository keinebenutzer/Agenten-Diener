//go:build linux

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStartWaitExit(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "run.log")
	b := NewSetpgid()
	if ok, reason := b.Available(); !ok {
		t.Fatalf("Backend nicht verfuegbar: %s", reason)
	}
	h, err := b.Start("wait-exit", ExecSpec{
		Argv:    []string{"/bin/sleep", "0.1"},
		Dir:     dir,
		LogPath: logPath,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if h.PGID <= 0 {
		t.Fatalf("PGID fehlt: %d", h.PGID)
	}
	code, err := b.Wait(h)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if code != 0 {
		t.Fatalf("erwartet Exit 0, bekam %d", code)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("Logdatei fehlt: %v", err)
	}
}

func TestCancelKillsGroup(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid()
	h, err := b.Start("cancel-group", ExecSpec{
		Argv:     []string{"/bin/sh", "-c", "sleep 30 & sleep 30"},
		Dir:      dir,
		LogPath:  filepath.Join(dir, "cancel.log"),
		GraceSec: 5,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // Kinder sicher anwerfen lassen
	st := b.Cancel(h)
	if st != Unverified {
		t.Fatalf("setpgid darf nie Verified melden, bekam %q", st)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(groupMembers(h.PGID)) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("Gruppe %d ueberlebt Cancel: %v", h.PGID, groupMembers(h.PGID))
}

func TestTimeout(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid()
	h, err := b.Start("timeout-run", ExecSpec{
		Argv:       []string{"/bin/sleep", "30"},
		Dir:        dir,
		LogPath:    filepath.Join(dir, "timeout.log"),
		TimeoutSec: 1,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	start := time.Now()
	code, err := b.Wait(h)
	if err != nil {
		t.Fatalf("Timeout ist ein normaler Ausgang, Wait darf nicht scheitern: %v", err)
	}
	if code == 0 {
		t.Fatal("Timeout muss Exit != 0 liefern")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Timeout brauchte zu lange: %v", elapsed)
	}
}

func TestStartTicksRecorded(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid()
	h, err := b.Start("ticks", ExecSpec{
		Argv:    []string{"/bin/sleep", "5"},
		Dir:     dir,
		LogPath: filepath.Join(dir, "ticks.log"),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Cancel(h)
	if h.StartTicks == 0 {
		t.Fatal("StartTicks wurde nicht gesetzt")
	}
	if h.Backend != "setpgid" {
		t.Fatalf("Backend-Name falsch: %q", h.Backend)
	}
}

func TestCleanupSurvivors(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid()
	h, err := b.Start("cleanup-run", ExecSpec{
		Argv:    []string{"/bin/sleep", "30"},
		Dir:     dir,
		LogPath: filepath.Join(dir, "cleanup.log"),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := b.Cleanup(h); st != Unverified {
		t.Fatalf("erwartet Unverified (nie Verified), bekam %q", st)
	}
	if members := groupMembers(h.PGID); len(members) != 0 {
		t.Fatalf("Cleanup liess Gruppe %d leben: %v", h.PGID, members)
	}
}

// TestNoMapGrowth prueft den Lifecycle-Fix: nach 20 sequentiellen
// Start+Wait-Jobs darf die interne runs-Map nicht waachsen.
func TestNoMapGrowth(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid().(*setpgidBackend)
	for i := 0; i < 20; i++ {
		h, err := b.Start(fmt.Sprintf("growth-%d", i), ExecSpec{
			Argv:    []string{"/bin/true"},
			Dir:     dir,
			LogPath: filepath.Join(dir, "growth.log"),
		})
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		if code, err := b.Wait(h); err != nil || code != 0 {
			t.Fatalf("Wait %d: code=%d err=%v", i, code, err)
		}
	}
	b.mu.Lock()
	n := len(b.runs)
	b.mu.Unlock()
	if n > 2 {
		t.Fatalf("runs-Map waechst: %d Eintraege nach 20 Jobs", n)
	}
}

// TestWaitAfterCancelReturnsKilled: Cancel tötet, Wait liefert danach
// den Killer-Exit-Code zurueck — auch wenn die Map-Eintraege schon
// aufgeraeumt sind.
func TestWaitAfterCancelReturnsKilled(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid()
	h, err := b.Start("cancel-then-wait", ExecSpec{
		Argv:     []string{"/bin/sh", "-c", "sleep 30"},
		Dir:      dir,
		LogPath:  filepath.Join(dir, "cancel-wait.log"),
		GraceSec: 2,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := b.Cancel(h); st != Unverified {
		t.Fatalf("Cancel meldete %q, erwartet Unverified", st)
	}
	code, err := b.Wait(h)
	if err != nil {
		t.Fatalf("Wait nach Cancel: %v", err)
	}
	if code == 0 {
		t.Fatal("Wait nach Cancel muss Killer-Exit-Code (!= 0) liefern")
	}
}

// TestWaitNonZeroExitIsNoError: Regression (Betriebsbefund rechner-a 22.12.).
// Ein regulaerer Exit ungleich 0 darf NICHT als Wait-Fehler durchkommen —
// sonst deutet die caps-Schicht ihn als Capability-Fehler, der Worker
// schreibt exit=-1 ohne LogPath und stdout_tail ist verloren.
func TestWaitNonZeroExitIsNoError(t *testing.T) {
	dir := t.TempDir()
	b := NewSetpgid()
	h, err := b.Start("exit-3", ExecSpec{
		Argv:    []string{"/bin/sh", "-c", "echo fehlgeschlagen; exit 3"},
		Dir:     dir,
		LogPath: filepath.Join(dir, "exit3.log"),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	code, err := b.Wait(h)
	if err != nil {
		t.Fatalf("Wait bei Exit 3 darf kein Fehler sein, bekam: %v", err)
	}
	if code != 3 {
		t.Fatalf("erwartet Exit 3, bekam %d", code)
	}
}

// TestFinishResultExitError: die Uebersetzung direkt gepinnt — ExitError
// mit Code >= 0 wird zu (code, nil); Nicht-ExitError bleibt Fehler.
func TestFinishResultExitError(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 7")
	waitErr := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(waitErr, &ee) {
		t.Fatalf("Testaufbau: kein ExitError bekommen: %v", waitErr)
	}
	code, err := finishResult(runResult{code: 7, err: waitErr})
	if err != nil {
		t.Fatalf("ExitError(7) als Wait-Fehler durchgelassen: %v", err)
	}
	if code != 7 {
		t.Fatalf("erwartet 7, bekam %d", code)
	}
	sentinel := errors.New("echte Wait-Panne")
	if _, err := finishResult(runResult{code: -1, err: sentinel}); err == nil {
		t.Fatal("Nicht-ExitError muss Fehler bleiben")
	}
}
