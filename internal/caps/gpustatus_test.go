package caps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nvidiaSmiPath ist der Pfad, den der Handler via LookPath sucht. Der Test
// bestimmt ihn ueber die Test-PATH-Umgebung; ausserhalb eines Tests mit
// leerem PATH greift der available:false-Pfad.
func TestGPUStatusValidateEmptyObject(t *testing.T) {
	c := GPUStatus()
	if err := c.Validate(json.RawMessage(`{}`)); err != nil {
		t.Fatalf("leeres Objekt muss gueltig sein: %v", err)
	}
	for _, bad := range []string{`{"limit":3}`, `[]`, `null`} {
		if err := c.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("Validate(%s): Ablehnung erwartet", bad)
		}
	}
}

// TestGPUStatusNoSmi verifies the available:false path: ohne nvidia-smi im
// PATH ist das ein sauberer Report, KEIN Fehler.
func TestGPUStatusNoSmi(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	// Leeres PATH: LookPath findet nvidia-smi nicht.
	t.Setenv("PATH", "")
	res, err := GPUStatus().Handle(json.RawMessage(`{}`), run)
	if err != nil {
		t.Fatalf("fehlendes nvidia-smi darf kein Fehler sein: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, erwartet 0", res.ExitCode)
	}
	var detail struct {
		Available bool   `json:"available"`
		Grund     string `json:"grund"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if detail.Available || detail.Grund == "" {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
	if fb.id() != "" {
		t.Fatalf("kein Prozess gestartet werden: lastID = %q", fb.id())
	}
}

// TestGPUParseSmiCSV unit-testet den CSV-Parser mit einem Fixture-String.
func TestGPUParseSmiCSV(t *testing.T) {
	fixture := "111, 512 MiB\n222, 1024 MiB\n"
	got, err := parseSmiComputeApps(fixture)
	if err != nil {
		t.Fatalf("parseSmiComputeApps: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("erwartet 2 Apps, bekam %d: %+v", len(got), got)
	}
	if got[0].PID != 111 || got[0].UsedMemory != "512 MiB" {
		t.Fatalf("App 0 falsch: %+v", got[0])
	}
	if got[1].PID != 222 || got[1].UsedMemory != "1024 MiB" {
		t.Fatalf("App 1 falsch: %+v", got[1])
	}
	// Leerer Input -> keine Apps, kein Fehler; das Ergebnis muss als
	// [] serialisierbar sein, nicht als null.
	got, err = parseSmiComputeApps("")
	if err != nil || len(got) != 0 {
		t.Fatalf("leerer Input: %v %+v", err, got)
	}
	if got == nil {
		t.Fatal("leerer Input: Slice ist nil — JSON muesste [] sein, nicht null")
	}
	enc, err := json.Marshal(got)
	if err != nil || string(enc) != "[]" {
		t.Fatalf("leerer Input: Marshal = %s, %v — erwartet []", enc, err)
	}
	// Kaputte Zeile -> lauter Fehler.
	if _, err := parseSmiComputeApps("kaputt\n"); err == nil {
		t.Fatal("kaputte Zeile: Fehler erwartet")
	}
}

// TestGPUStatusWithFakeSmi prueft den available:true-Pfad: ein Fake-
// nvidia-smi (Shell-Script) liefert CSV, der Handler liest /proc/<pid>/comm.
func TestGPUStatusWithFakeSmi(t *testing.T) {
	fakeDir := t.TempDir()
	smi := filepath.Join(fakeDir, "nvidia-smi")
	script := "#!/bin/sh\nprintf '1, 128 MiB\\n2, 256 MiB\\n'\n"
	if err := os.WriteFile(smi, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeDir)

	fb := &fakeBackend{}
	fb.exitCode = 0
	// fakeBackend fuehrt argv nicht aus — es liefert den Log-Inhalt,
	// den das echte nvidia-smi geschrieben haeette.
	fb.logContent = "4200000, 128 MiB\n4200001, 256 MiB\n"
	run := execRunCtx(t, fb)
	// LogDir muss existieren, damit der Spec dorthin schreiben kann.
	if err := os.MkdirAll(run.LogDir, 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := GPUStatus().Handle(json.RawMessage(`{}`), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.ExitCode != 0 || res.Status != "done" {
		t.Fatalf("ExitCode/Status = %d/%q", res.ExitCode, res.Status)
	}
	var detail struct {
		Available bool `json:"available"`
		Apps      []struct {
			PID        int    `json:"pid"`
			UsedMemory string `json:"used_memory"`
			Comm       string `json:"comm"`
		} `json:"apps"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if !detail.Available || len(detail.Apps) != 2 {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
	// PID 111/222 existieren nicht -> comm muss "unknown" sein.
	for _, app := range detail.Apps {
		if app.Comm != "unknown" {
			t.Errorf("comm fuer PID %d = %q, erwartet unknown", app.PID, app.Comm)
		}
	}
	// Supervisor-Disziplin: der Start muss ueber run.Sup gelaufen sein.
	if fb.id() == "" {
		t.Fatal("Prozess nicht ueber run.Sup gestartet")
	}
	spec := fb.spec()
	if len(spec.Argv) == 0 || !strings.Contains(spec.Argv[0], "nvidia-smi") {
		t.Fatalf("Argv falsch: %v", spec.Argv)
	}
	if spec.TimeoutSec != 10 {
		t.Fatalf("TimeoutSec = %d, erwartet 10", spec.TimeoutSec)
	}
	if !strings.HasPrefix(filepath.Base(spec.LogPath), fb.id()) {
		t.Fatalf("LogPath nicht unter LogDir/ExecID: %s", spec.LogPath)
	}
}

// TestGPUStatusSmiFails prueft: nvidia-smi existiert, exits != 0 ->
// {"available":true,"fehler":...,"exit":N}.
func TestGPUStatusSmiFails(t *testing.T) {
	fakeDir := t.TempDir()
	smi := filepath.Join(fakeDir, "nvidia-smi")
	if err := os.WriteFile(smi, []byte("#!/bin/sh\necho 'boom' >&2\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeDir)

	fb := &fakeBackend{}
	fb.exitCode = 7
	fb.logContent = "nvidia-smi: CUDA-Aufruf fehlgeschlagen\n"
	run := execRunCtx(t, fb)
	if err := os.MkdirAll(run.LogDir, 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := GPUStatus().Handle(json.RawMessage(`{}`), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.ExitCode != 7 {
		t.Fatalf("ExitCode = %d, erwartet 7", res.ExitCode)
	}
	var detail struct {
		Available bool   `json:"available"`
		Fehler    string `json:"fehler"`
		Exit      int    `json:"exit"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if !detail.Available || detail.Exit != 7 || detail.Fehler == "" {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
}
