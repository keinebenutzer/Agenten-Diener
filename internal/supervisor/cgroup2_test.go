//go:build linux

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testDienerBin ist das gebaute diener-Binary, mit dem die Shim-Tests
// und alle cgroup2-Tests laufen (der Backend startet Jobs als
// "diener shim --cgroup <pfad> -- <argv...>").
var testDienerBin string

// TestMain baut cmd/diener einmal fuer die Tests und stellt das
// Binary als testDienerBin bereit.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "diener-test-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain: Tempdir nicht anlegbar:", err)
		os.Exit(1)
	}
	bin := filepath.Join(dir, "diener")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/diener")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: Build von cmd/diener fehlgeschlagen: %v\n%s\n", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	testDienerBin = bin
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// requireCgroup2 bricht den Test ab, wenn echtes cgroup v2 mit
// schreibbarer eigener Cgroup fehlt. In diesem Container ist
// /sys/fs/cgroup read-only — der Beweis des Backends erfolgt auf einem echten cgroup2-System
// (Task 13). SKIP zaehlt hier NICHT als Fehler, der Guard muss aber
// zeigen, dass die Pruefung laeuft.
func requireCgroup2(t *testing.T) {
	t.Helper()
	ok, reason := NewCgroup2(testDienerBin).Available()
	if !ok {
		t.Skipf("cgroup-v2 nicht verfuegbar (%s) — Beweis auf echtem cgroup2-System", reason)
	}
}

// TestCgroupAvailableAussagekraeftig prueft die Verfuegbarkeits-Aussage
// selbst: ok => leerer Grund und Probe-Ordner wieder weg; nicht ok =>
// ein lauter Grund. Laeuft auch ohne schreibbares cgroup (der Guard).
func TestCgroupAvailableAussagekraeftig(t *testing.T) {
	b := NewCgroup2(testDienerBin)
	if b.Name() != "cgroup2" {
		t.Fatalf("Name() = %q, erwartet %q", b.Name(), "cgroup2")
	}
	ok, reason := b.Available()
	if ok && reason != "" {
		t.Fatalf("bei ok darf der Grund nicht gefuellt sein, bekam %q", reason)
	}
	if !ok {
		t.Logf("cgroup2 hier nicht verfuegbar: %s", reason)
		return
	}
	// Probe-Ordner muss von Available() wieder entfernt worden sein.
	own, err := ownCgroupPath()
	if err != nil {
		t.Fatalf("eigene Cgroup-Pfad nicht ermittelbar: %v", err)
	}
	probe := filepath.Join(cgroup2Mount, own, "diener-probe")
	if _, err := os.Stat(probe); !os.IsNotExist(err) {
		t.Fatalf("Probe-Ordner %s existiert nach Available() weiter: %v", probe, err)
	}
}

// TestCgroupStartWaitExit: Grundumschlag Start->Wait ueber den Shim.
func TestCgroupStartWaitExit(t *testing.T) {
	requireCgroup2(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "run.log")
	b := NewCgroup2(testDienerBin)
	h, err := b.Start("cg-exit", ExecSpec{
		Argv:    []string{"/bin/sh", "-c", "echo halter"},
		Dir:     dir,
		LogPath: logPath,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if h.Backend != "cgroup2" {
		t.Fatalf("Backend = %q, erwartet %q", h.Backend, "cgroup2")
	}
	if h.CgroupPath == "" {
		t.Fatal("CgroupPath fehlt im Handle")
	}
	if h.PGID <= 0 {
		t.Fatalf("PGID fehlt: %d", h.PGID)
	}
	if h.StartTicks == 0 {
		t.Fatal("StartTicks wurde nicht gesetzt")
	}
	code, err := b.Wait(h)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if code != 0 {
		t.Fatalf("erwartet Exit 0, bekam %d", code)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("Logdatei fehlt: %v", err)
	}
	if !strings.Contains(string(data), "halter") {
		t.Fatalf("Log enthaelt nicht 'halter': %q", string(data))
	}
	// Nach normalem Ende: Cleanup muss die leere Cgroup Raeumen und
	// containment beweisen — hier NICHT Unverified.
	if st := b.Cleanup(h); st != Verified {
		t.Fatalf("Cleanup nach normalem Ende: erwartet Verified, bekam %q", st)
	}
}

// TestCgroupEnvPassthrough: der Daemon setzt spec.Env am Shim-Process,
// der Shim erbt die Umgebung per syscall.Exec (dokumentierte
// Vereinfachung).
func TestCgroupEnvPassthrough(t *testing.T) {
	requireCgroup2(t)
	dir := t.TempDir()
	b := NewCgroup2(testDienerBin)
	h, err := b.Start("cg-env", ExecSpec{
		Argv:    []string{"/bin/sh", "-c", "echo $DIENER_TEST"},
		Dir:     dir,
		Env:     []string{"PATH=/usr/bin:/bin", "DIENER_TEST=diener-vererbt"},
		LogPath: filepath.Join(dir, "env.log"),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := b.Wait(h); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "env.log"))
	if err != nil {
		t.Fatalf("Logdatei fehlt: %v", err)
	}
	if !strings.Contains(string(data), "diener-vererbt") {
		t.Fatalf("Job-Env wurde nicht vererbt: %q", string(data))
	}
	b.Cleanup(h)
}

// TestCgroupCleanupVerified: zwei sleep-Kinder, Cancel => cgroup.kill,
// Cgroup muss leer sein und das Verzeichnis verschwinden => Verified.
func TestCgroupCleanupVerified(t *testing.T) {
	requireCgroup2(t)
	dir := t.TempDir()
	b := NewCgroup2(testDienerBin)
	h, err := b.Start("cg-cancel", ExecSpec{
		Argv:     []string{"/bin/sh", "-c", "sleep 30 & sleep 30; wait"},
		Dir:      dir,
		LogPath:  filepath.Join(dir, "cancel.log"),
		GraceSec: 5,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // Kinder sicher anwerfen lassen
	st := b.Cancel(h)
	if st != Verified {
		t.Fatalf("erwartet Verified, bekam %q", st)
	}
	if _, err := os.Stat(h.CgroupPath); !os.IsNotExist(err) {
		t.Fatalf("Cgroup-Verzeichnis %s existiert nach Verified weiter: %v", h.CgroupPath, err)
	}
}

// TestEscapedGrandchild: ein per setsid entkommendes Enkel bleibt in
// der CGROUP (setsid aendert die Prozessgruppe, nicht die Cgroup) und
// muss von cgroup.kill erfasst werden. Erwartet: Verified + Enkel tot.
func TestEscapedGrandchild(t *testing.T) {
	requireCgroup2(t)
	dir := t.TempDir()
	b := NewCgroup2(testDienerBin)
	h, err := b.Start("cg-grandchild", ExecSpec{
		Argv:     []string{"/bin/sh", "-c", "setsid sleep 27 & sleep 27"},
		Dir:      dir,
		LogPath:  filepath.Join(dir, "grandchild.log"),
		GraceSec: 5,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if st := b.Cancel(h); st != Verified {
		t.Fatalf("erwartet Verified, bekam %q", st)
	}
	// Enkel suchen: 'sleep 27' ist eindeutig (kein anderer Test nutzt es).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !procsWithCmdline("sleep 27") {
			return // Enkel tot — containment bewiesen
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("setsid-Enkel 'sleep 27' ueberlebt den Cancel")
}

// TestCgroupTimeout: TimeoutSec faellt => cgroup.kill, Wait liefert
// Exit != 0 mit err == nil; danach muss Cleanup die Cgroup
// wegraeumen koennen (Verified).
func TestCgroupTimeout(t *testing.T) {
	requireCgroup2(t)
	dir := t.TempDir()
	b := NewCgroup2(testDienerBin)
	h, err := b.Start("cg-timeout", ExecSpec{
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
	if st := b.Cleanup(h); st != Verified {
		t.Fatalf("Cleanup nach Timeout: erwartet Verified, bekam %q", st)
	}
}

// TestCgroupWaitAfterCancel: Cancel tötet, Wait liefert danach den
// Killer-Exit-Code zurueck — auch wenn der Reaper-Eintrag schon weg ist.
func TestCgroupWaitAfterCancel(t *testing.T) {
	requireCgroup2(t)
	dir := t.TempDir()
	b := NewCgroup2(testDienerBin)
	h, err := b.Start("cg-cancel-wait", ExecSpec{
		Argv:     []string{"/bin/sleep", "30"},
		Dir:      dir,
		LogPath:  filepath.Join(dir, "cancel-wait.log"),
		GraceSec: 2,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := b.Cancel(h); st != Verified {
		t.Fatalf("Cancel meldete %q, erwartet Verified", st)
	}
	code, err := b.Wait(h)
	if err != nil {
		t.Fatalf("Wait nach Cancel: %v", err)
	}
	if code == 0 {
		t.Fatal("Wait nach Cancel muss Killer-Exit-Code (!= 0) liefern")
	}
}

// TestShimExecsPayload laeuft OHNE echtes cgroup: der Shim schreibt
// seine PID in <cgroup>/cgroup.procs und exec't den Payload. In einem
// normalen Verzeichnis ist das die Mechanik, kein containment-Beweis.
func TestShimExecsPayload(t *testing.T) {
	dir := t.TempDir()
	fakeCgroup := filepath.Join(dir, "cgroup")
	if err := os.Mkdir(fakeCgroup, 0o755); err != nil {
		t.Fatalf("Fake-Cgroup-Ordner: %v", err)
	}
	out, err := exec.Command(testDienerBin, "shim", "--cgroup", fakeCgroup, "--",
		"/bin/echo", "shim-ok").CombinedOutput()
	if err != nil {
		t.Fatalf("Shim-Exec fehlgeschlagen: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "shim-ok" {
		t.Fatalf("Payload-Auswahl falsch: %q", string(out))
	}
	data, err := os.ReadFile(filepath.Join(fakeCgroup, "cgroup.procs"))
	if err != nil {
		t.Fatalf("cgroup.procs fehlt: %v", err)
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
	if perr != nil || pid <= 0 {
		t.Fatalf("cgroup.procs enthaelt keine gueltige PID: %q", string(data))
	}
}

// TestShimWriteErrorExit97: Schreibfehler auf cgroup.procs => Exit 97,
// laut auf stderr.
func TestShimWriteErrorExit97(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gibts-nicht", "cgroup")
	out, err := exec.Command(testDienerBin, "shim", "--cgroup", missing, "--",
		"/bin/true").CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("erwartet Exit-Fehler, bekam %v (stderr: %s)", err, out)
	}
	if ee.ExitCode() != 97 {
		t.Fatalf("erwartet Exit 97, bekam %d (stderr: %s)", ee.ExitCode(), out)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Fatal("Schreibfehler muss laut gemeldet werden (stderr leer)")
	}
}

// TestShimBadArgs: Argumentfehler (kein --cgroup, fehlendes "--",
// leerer Payload, unbekanntes Argument) => Exit 2, laut.
func TestShimBadArgs(t *testing.T) {
	cases := [][]string{
		{},
		{"--cgroup"},
		{"--cgroup", "/tmp/gibts-nicht"},
		{"--cgroup", "/tmp/gibts-nicht", "--"},
		{"kaputt", "--cgroup", "/tmp/gibts-nicht", "--", "/bin/true"},
	}
	for _, args := range cases {
		out, err := exec.Command(testDienerBin, append([]string{"shim"}, args...)...).CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			t.Fatalf("shim %v: erwartet Exit 2, bekam %v (stderr: %s)", args, err, out)
		}
		if strings.TrimSpace(string(out)) == "" {
			t.Fatalf("shim %v: Fehler muss laut sein (stderr leer)", args)
		}
	}
}

// TestDecideStatus prueft die reine Entscheidungslogik von
// killAndVerify/Cleanup OHNE echtes cgroup: Verified nur wenn
// cgroup.procs leer war UND das Verzeichnis entfernt wurde.
// Entferne-Fehler => Failed (I-1), fremder Lesefehler in der
// Nachlese => Failed (M-2), ENOENT => Unverified (nicht beweisbar).
func TestDecideStatus(t *testing.T) {
	cases := []struct {
		name       string
		readErr    error
		procsEmpty bool
		removeOK   bool
		want       CleanupStatus
	}{
		{"leer + entfernt => Verified", nil, true, true, Verified},
		{"leer + Entfernen fehlgeschlagen => Failed (I-1)", nil, true, false, Failed},
		{"ueberlebende Prozesse => Failed", nil, false, true, Failed},
		{"ueberlebende Prozesse + Entfernen fehlgeschlagen => Failed", nil, false, false, Failed},
		{"ENOENT-Lesefehler => Unverified (nicht beweisbar)", os.ErrNotExist, true, true, Unverified},
		{"fremder Lesefehler => Failed (M-2)", errors.New("Lesefehler"), true, true, Failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideStatus(tc.readErr, tc.procsEmpty, tc.removeOK); got != tc.want {
				t.Fatalf("decideStatus(%v, %v, %v) = %q, erwartet %q",
					tc.readErr, tc.procsEmpty, tc.removeOK, got, tc.want)
			}
		})
	}
}

// procsWithCmdline sucht einen lebenden Prozess, dessen cmdline den
// Substring enthaelt (fuer den Enkel-Test).
func procsWithCmdline(substr string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		args := strings.FieldsFunc(string(data), func(r rune) bool { return r == 0 })
		if strings.Contains(strings.Join(args, " "), substr) {
			return true
		}
	}
	return false
}
