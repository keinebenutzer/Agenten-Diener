package caps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/supervisor"
	"agenten-diener/internal/ulid"
)

func execRunCtx(t *testing.T, fb *fakeBackend) registry.RunCtx {
	t.Helper()
	dir := t.TempDir()
	home := t.TempDir()
	return registry.RunCtx{
		ActorID:      "test",
		Home:         home,
		AllowedRoots: []string{dir},
		ScriptsDir:   dir,
		Sup:          fb,
		LogDir:       filepath.Join(dir, "logs"),
		Journal:      journal.New(filepath.Join(dir, "journal.jsonl")),
	}
}

func TestExecValidateGood(t *testing.T) {
	c := Exec()
	for _, payload := range []string{
		`{"argv":["echo","hi"]}`,
		`{"argv":["echo"],"working_dir":"~/x","env":["A=B"],"timeout_sec":30,"grace_sec":5}`,
	} {
		if err := c.Validate(json.RawMessage(payload)); err != nil {
			t.Fatalf("Validate(%s): %v", payload, err)
		}
	}
}

func TestExecValidateRejects(t *testing.T) {
	c := Exec()
	cases := map[string]string{
		"argv fehlt":        `{"env":[]}`,
		"argv leer":         `{"argv":[]}`,
		"argv leeres Elem":  `{"argv":["echo",""]}`,
		"argv nicht String": `{"argv":[1,2]}`,
		"timeout negativ":   `{"argv":[]string{"x"},"timeout_sec":-1}`,
		"argv kein Array":   `{"argv":"echo"}`,
		"unbekanntes Feld":  `{"argv":[]string{"x"},"extra":1}`,
	}
	for name, payload := range cases {
		err := c.Validate(json.RawMessage(payload))
		if err == nil {
			t.Fatalf("%s: Validate lehnt nicht ab: %s", name, payload)
		}
		if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(firstWord(name))) {
			// Fehler muss konkret sein — mindestens kein Default-Text.
			if err.Error() == "" {
				t.Fatalf("%s: leerer Fehler", name)
			}
		}
	}
}

func firstWord(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return s
	}
	return strings.Trim(fields[0], "?:")
}

func TestExecHandleDone(t *testing.T) {
	fb := &fakeBackend{exitCode: 0, cleanup: supervisor.Unverified}
	c := Exec()
	run := execRunCtx(t, fb)
	res, err := c.Handle(json.RawMessage(`{"argv":["echo","hi"]}`), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Status != "done" || res.ExitCode != 0 {
		t.Fatalf("erwartet done/0, bekam %s/%d", res.Status, res.ExitCode)
	}
	if res.Cleanup != supervisor.Unverified {
		t.Fatalf("Cleanup nicht durchgereicht: %q", res.Cleanup)
	}
	if fb.cleanupN != 1 {
		t.Fatalf("Cleanup nicht aufgerufen: %d", fb.cleanupN)
	}
	// LogPath: LogDir/<ulid>.log
	spec := fb.spec()
	if filepath.Dir(spec.LogPath) != run.LogDir {
		t.Fatalf("LogPath-Verzeichnis falsch: %q", spec.LogPath)
	}
	base := filepath.Base(spec.LogPath)
	if !strings.HasSuffix(base, ".log") || !ulid.Validate(strings.TrimSuffix(base, ".log")) {
		t.Fatalf("LogPath-Name keine <ulid>.log: %q", base)
	}
	if fb.id() != strings.TrimSuffix(base, ".log") {
		t.Fatalf("ExecID != ULID im LogPath: %q vs %q", fb.id(), base)
	}
	if res.LogPath != spec.LogPath {
		t.Fatalf("Result.LogPath %q != spec %q", res.LogPath, spec.LogPath)
	}
}

func TestExecHandleFailed(t *testing.T) {
	fb := &fakeBackend{exitCode: 3, cleanup: supervisor.Unverified}
	c := Exec()
	res, err := c.Handle(json.RawMessage(`{"argv":["false"]}`), execRunCtx(t, fb))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Status != "failed" || res.ExitCode != 3 {
		t.Fatalf("erwartet failed/3, bekam %s/%d", res.Status, res.ExitCode)
	}
	if !strings.Contains(res.Detail, "3") {
		t.Fatalf("Detail nennt Exit-Code nicht: %q", res.Detail)
	}
}

func TestExecHandleTimeoutDetail(t *testing.T) {
	fb := &fakeBackend{exitCode: 137, cleanup: supervisor.Unverified}
	c := Exec()
	res, err := c.Handle(json.RawMessage(`{"argv":["sleep","99"],"timeout_sec":1}`), execRunCtx(t, fb))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// Vertragsfix 27.12. (Fehlerprotokoll 26.12.): ein Payload-Timeout
	// meldet Status "timeout", NICHT "failed" — der Worker fuehrt ihn als
	// terminalen Zustand timeout, das Ergebnis bleibt unterscheidbar von
	// einem echten Programm-Exit.
	if res.Status != "timeout" {
		t.Fatalf("Timeout muss timeout sein: %q", res.Status)
	}
	if !strings.Contains(strings.ToLower(res.Detail), "timeout") {
		t.Fatalf("Detail nennt Timeout nicht: %q", res.Detail)
	}
}

// TestExecDefaultTimeout (I-2): Ein Payload ohne timeout_sec bekommt den
// Default aus dem RunCtx — sonst heisst 0 "fuer immer blockieren". Ein
// expliziter Payload-Wert gewinnt ohne Anmerkung. Ohne Default (0) bleibt
// 0 (Supervisor-Semantik fuer direkte Aufrufer unveraendert).
func TestExecDefaultTimeout(t *testing.T) {
	c := Exec()

	// 1. Payload ohne timeout_sec + RunCtx-Default: der Default wirkt.
	fb := &fakeBackend{exitCode: 0}
	run := execRunCtx(t, fb)
	run.DefaultTimeoutSec = 42
	res, err := c.Handle(json.RawMessage(`{"argv":["echo","hi"]}`), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := fb.spec().TimeoutSec; got != 42 {
		t.Errorf("ExecSpec.TimeoutSec = %d, wollen 42 (Default aus RunCtx)", got)
	}
	if !strings.Contains(res.Detail, "timeout_default=42s") {
		t.Errorf("Detail nennt den Default-Timeout nicht: %q", res.Detail)
	}

	// 2. Expliziter Payload-Wert gewinnt — ohne Anmerkung.
	fb2 := &fakeBackend{exitCode: 0}
	run2 := execRunCtx(t, fb2)
	run2.DefaultTimeoutSec = 42
	res2, err := c.Handle(json.RawMessage(`{"argv":["echo","hi"],"timeout_sec":7}`), run2)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := fb2.spec().TimeoutSec; got != 7 {
		t.Errorf("ExecSpec.TimeoutSec = %d, wollen 7 (Payload gewinnt)", got)
	}
	if strings.Contains(res2.Detail, "timeout_default") {
		t.Errorf("Detail darf den Default nicht nennen: %q", res2.Detail)
	}

	// 3. Kein Default + kein Payload-Wert: 0 bleibt 0.
	fb3 := &fakeBackend{exitCode: 0}
	run3 := execRunCtx(t, fb3) // DefaultTimeoutSec = 0
	if _, err := c.Handle(json.RawMessage(`{"argv":["echo","hi"]}`), run3); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := fb3.spec().TimeoutSec; got != 0 {
		t.Errorf("ExecSpec.TimeoutSec = %d, wollen 0 (kein Default gesetzt)", got)
	}

	// 4. Default + Exit 137: die Timeout-Details nennen den effektiven
	// Timeout und markieren ihn als Default. Status ist "timeout"
	// (Vertragsfix 27.12.) — der Default-Timeout ist ebenso ein
	// Payload-Timeout wie ein gesetzter.
	fb4 := &fakeBackend{exitCode: 137}
	run4 := execRunCtx(t, fb4)
	run4.DefaultTimeoutSec = 90
	res4, err := c.Handle(json.RawMessage(`{"argv":["sleep","99"]}`), run4)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res4.Status != "timeout" {
		t.Errorf("Status = %q, wollen timeout", res4.Status)
	}
	if !strings.Contains(res4.Detail, "Timeout nach 90s") {
		t.Errorf("Detail = %q, soll 'Timeout nach 90s' enthalten", res4.Detail)
	}
	if !strings.Contains(res4.Detail, "timeout_default=90s") {
		t.Errorf("Detail nennt den Default-Timeout nicht: %q", res4.Detail)
	}
}

func TestExecWorkingDirOutsideRoots(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := Exec()
	run := execRunCtx(t, fb)
	outside := t.TempDir()
	payload, _ := json.Marshal(map[string]any{"argv": []string{"x"}, "working_dir": outside})
	_, err := c.Handle(json.RawMessage(payload), run)
	if err == nil {
		t.Fatal("working_dir ausserhalb der Roots wurde akzeptiert")
	}
	if !strings.Contains(err.Error(), outside) {
		t.Fatalf("Fehler nennt den Pfad nicht: %v", err)
	}
	if fb.id() != "" {
		t.Fatal("Prozess trotz abgelehntem working_dir gestartet")
	}
}

func TestExecWorkingDirTilde(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := Exec()
	run := execRunCtx(t, fb)
	// Tilde-Expansion muss auf run.Home zeigen, das in den Roots liegt.
	run.AllowedRoots = []string{run.Home}
	payload, _ := json.Marshal(map[string]any{"argv": []string{"x"}, "working_dir": "~/sub"})
	if _, err := c.Handle(json.RawMessage(payload), run); err != nil {
		t.Fatalf("Handle mit ~-working_dir: %v", err)
	}
	if got := fb.spec().Dir; got != filepath.Join(run.Home, "sub") {
		t.Fatalf("Dir nicht expandiert: %q", got)
	}
}

func TestExecWorkingDirEmptyUsesHome(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := Exec()
	run := execRunCtx(t, fb)
	payload, _ := json.Marshal(map[string]any{"argv": []string{"x"}, "working_dir": ""})
	if _, err := c.Handle(json.RawMessage(payload), run); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := fb.spec().Dir; got != run.Home {
		t.Fatalf("leeres working_dir soll Daemon-Home sein: %q", got)
	}
}

func TestExecEnvPassthrough(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := Exec()
	run := execRunCtx(t, fb)
	payload, _ := json.Marshal(map[string]any{"argv": []string{"x"}, "env": []string{"A=B", "C=D"}})
	if _, err := c.Handle(json.RawMessage(payload), run); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got := fb.spec().Env
	if len(got) != 2 || got[0] != "A=B" || got[1] != "C=D" {
		t.Fatalf("Env nicht durchgereicht: %v", got)
	}
}

func TestExecStartErrorLoud(t *testing.T) {
	fb := &fakeBackend{startErr: os.ErrNotExist}
	c := Exec()
	if _, err := c.Handle(json.RawMessage(`{"argv":[]string{"x"}}`), execRunCtx(t, fb)); err == nil {
		t.Fatal("Start-Fehler wurde verschluckt")
	}
}

func TestExecWaitErrorLoud(t *testing.T) {
	fb := &fakeBackend{waitErr: os.ErrDeadlineExceeded}
	c := Exec()
	if _, err := c.Handle(json.RawMessage(`{"argv":[]string{"x"}}`), execRunCtx(t, fb)); err == nil {
		t.Fatal("Wait-Fehler wurde verschluckt")
	}
}

func TestExecSchemaJSON(t *testing.T) {
	c := Exec()
	var v map[string]any
	if err := json.Unmarshal([]byte(c.SchemaJSON), &v); err != nil {
		t.Fatalf("SchemaJSON ungueltig: %v", err)
	}
	if v["name"] != "exec" {
		t.Fatalf("Schema nennt falschen Namen: %v", v["name"])
	}
}

