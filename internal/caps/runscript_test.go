package caps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/supervisor"
)

func TestRunScriptValidateGood(t *testing.T) {
	c := RunScript()
	for _, payload := range []string{
		`{"script_name":"build.sh"}`,
		`{"script_name":"a-b_c.1","args":["x","y"]}`,
	} {
		if err := c.Validate(json.RawMessage(payload)); err != nil {
			t.Fatalf("Validate(%s): %v", payload, err)
		}
	}
}

func TestRunScriptValidateRejects(t *testing.T) {
	c := RunScript()
	cases := map[string]string{
		"name fehlt":         `{"args":[]}`,
		"name leer":          `{"script_name":""}`,
		"pfad-separator":     `{"script_name":"a/b"}`,
		"backslash":          `{"script_name":"a\\b"}`,
		"doppelpunkt":        `{"script_name":".."}`,
		"dotdot im namen":    `{"script_name":"a..b"}`,
		" Leerzeichen":       `{"script_name":"a b"}`,
		"name nicht string":  `{"script_name":42}`,
		"args kein array":    `{"script_name":"a","args":"x"}`,
		"args nicht strings": `{"script_name":"a","args":[1]}`,
		"unbekanntes feld":   `{"script_name":"a","extra":1}`,
		"timeout negativ":    `{"script_name":"a","timeout_sec":-5}`,
	}
	for name, payload := range cases {
		if err := c.Validate(json.RawMessage(payload)); err == nil {
			t.Fatalf("%s: Validate lehnt nicht ab: %s", name, payload)
		}
	}
}

func writeScript(t *testing.T, dir, name string, executable bool) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if executable {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestRunScriptHandleOK(t *testing.T) {
	fb := &fakeBackend{exitCode: 0, cleanup: supervisor.Unverified}
	c := RunScript()
	run := execRunCtx(t, fb)
	writeScript(t, run.ScriptsDir, "go.sh", true)
	payload, _ := json.Marshal(map[string]any{"script_name": "go.sh", "args": []string{"-v"}})
	res, err := c.Handle(json.RawMessage(payload), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Status != "done" {
		t.Fatalf("Status: %q", res.Status)
	}
	got := fb.spec().Argv
	if len(got) != 2 || got[0] != filepath.Join(run.ScriptsDir, "go.sh") || got[1] != "-v" {
		t.Fatalf("Argv falsch: %v", got)
	}
}

func TestRunScriptMissingFile(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := RunScript()
	run := execRunCtx(t, fb)
	payload, _ := json.Marshal(map[string]any{"script_name": "gibtsnicht.sh"})
	_, err := c.Handle(json.RawMessage(payload), run)
	if err == nil {
		t.Fatal("fehlendes Script wurde akzeptiert")
	}
	if !strings.Contains(err.Error(), "gibtsnicht.sh") {
		t.Fatalf("Fehler nennt den Script-Namen nicht: %v", err)
	}
}

func TestRunScriptNotExecutable(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := RunScript()
	run := execRunCtx(t, fb)
	p := writeScript(t, run.ScriptsDir, "noexec.sh", false)
	payload, _ := json.Marshal(map[string]any{"script_name": "noexec.sh"})
	_, err := c.Handle(json.RawMessage(payload), run)
	if err == nil {
		t.Fatal("nicht ausfuehrbares Script wurde akzeptiert")
	}
	if !strings.Contains(err.Error(), p) && !strings.Contains(err.Error(), "noexec.sh") {
		t.Fatalf("Fehler nennt den Pfad nicht: %v", err)
	}
	// Kein chmod-Versuch: Datei muss weiter 0644 sein.
	info, statErr := os.Stat(p)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("Perms geaendert: %v", info.Mode().Perm())
	}
}

func TestRunScriptNameTraversalRejected(t *testing.T) {
	fb := &fakeBackend{exitCode: 0}
	c := RunScript()
	run := execRunCtx(t, fb)
	for _, name := range []string{"../evil.sh", "a/../../etc/passwd", ".."} {
		payload, _ := json.Marshal(map[string]any{"script_name": name})
		if _, err := c.Handle(json.RawMessage(payload), run); err == nil {
			t.Fatalf("Traversal %q durchgegangen", name)
		}
	}
	if fb.id() != "" {
		t.Fatal(" trots Traversal gestartet")
	}
}

func TestRunScriptSchemaJSON(t *testing.T) {
	c := RunScript()
	var v map[string]any
	if err := json.Unmarshal([]byte(c.SchemaJSON), &v); err != nil {
		t.Fatalf("SchemaJSON ungueltig: %v", err)
	}
	if v["name"] != "run_script" {
		t.Fatalf("Schema nennt falschen Namen: %v", v["name"])
	}
}

// TestInterpreterPrefixWindows: auf Windows gibt es kein Exec-Bit;
// die Endung waehlt den Interpreter. Die Regel ist plattformneutral
// aufrufbar, damit sie auf Linux getestet werden kann.
func TestInterpreterPrefixWindows(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{`C:\scripts\a.ps1`, []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", `C:\scripts\a.ps1`}},
		{`C:\scripts\A.PS1`, []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", `C:\scripts\A.PS1`}},
		{`C:\scripts\b.cmd`, []string{"cmd.exe", "/C", `C:\scripts\b.cmd`}},
		{`C:\scripts\B.BAT`, []string{"cmd.exe", "/C", `C:\scripts\B.BAT`}},
		{`C:\scripts\c.exe`, []string{`C:\scripts\c.exe`}},
		{`C:\scripts\ohneendung`, []string{`C:\scripts\ohneendung`}},
	}
	for _, tc := range cases {
		got := interpreterPrefixWindows(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("interpreterPrefixWindows(%q) = %v, wollen %v", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("interpreterPrefixWindows(%q) = %v, wollen %v", tc.in, got, tc.want)
				break
			}
		}
	}
}
