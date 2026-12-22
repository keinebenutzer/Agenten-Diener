//go:build linux

package setup

import (
	"encoding/xml"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTmuxVersion(t *testing.T) {
	cases := []struct {
		out   string
		major int
		ok    bool
	}{
		{"tmux 3.2a\n", 3, true},
		{"tmux 3.4\n", 3, true},
		{"tmux 2.9a\n", 2, true},
		{"tmux next-3.4\n", 3, true},
		{"", 0, false},
		{"tmux\n", 0, false},
		{"kein tmux\n", 0, false},
	}
	for _, c := range cases {
		major, ok := ParseTmuxVersion(c.out)
		if ok != c.ok || major != c.major {
			t.Errorf("ParseTmuxVersion(%q) = (%d, %v), erwartet (%d, %v)", c.out, major, ok, c.major, c.ok)
		}
	}
}

func TestFormatCheck(t *testing.T) {
	got := FormatCheck(Check{Name: "tmux", Status: "fehlt", Detail: "tmux nicht gefunden", FixCmd: "sudo apt-get install -y tmux"})
	want := "FEHLT tmux: tmux nicht gefunden [Behebung: sudo apt-get install -y tmux]"
	if got != want {
		t.Errorf("FormatCheck = %q, erwartet %q", got, want)
	}
	got = FormatCheck(Check{Name: "port", Status: "ok", Detail: "Port 8471 frei"})
	want = "OK port: Port 8471 frei"
	if got != want {
		t.Errorf("FormatCheck = %q, erwartet %q", got, want)
	}
	got = FormatCheck(Check{Name: "backend", Status: "warnung", Detail: "setpgid-Notbackend", FixCmd: "x"})
	want = "WARNUNG backend: setpgid-Notbackend [Behebung: x]"
	if got != want {
		t.Errorf("FormatCheck = %q, erwartet %q", got, want)
	}
}

func TestAnyFehlt(t *testing.T) {
	if AnyFehlt([]Check{{Status: "ok"}, {Status: "warnung"}}) {
		t.Error("ohne fehlt darf AnyFehlt nicht true sein")
	}
	if !AnyFehlt([]Check{{Status: "ok"}, {Status: "fehlt"}}) {
		t.Error("mit fehlt muss AnyFehlt true sein")
	}
}

func TestCheckPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("test-listener: %v", err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	c := CheckPort(port)
	if c.Status != "fehlt" || !strings.Contains(c.Detail, "in Benutzung") {
		t.Errorf("belegter Port: %+v, erwartet fehlt mit 'in Benutzung'", c)
	}
	// Nach dem Schliessen muss derselbe Port frei sein.
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	c = CheckPort(port)
	if c.Status != "ok" {
		t.Errorf("freier Port: %+v, erwartet ok", c)
	}
}

func TestCheckRoots(t *testing.T) {
	tmp := t.TempDir()
	existing := filepath.Join(tmp, "da")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	checks := CheckRoots([]string{existing, filepath.Join(tmp, "fehlt-nirgendwo")})
	if len(checks) != 2 {
		t.Fatalf("erwartet 2 Checks, hat %d", len(checks))
	}
	if checks[0].Status != "ok" {
		t.Errorf("existierender Root: %+v, erwartet ok", checks[0])
	}
	if checks[1].Status != "fehlt" || !strings.Contains(checks[1].Detail, "fehlt-nirgendwo") {
		t.Errorf("fehlender Root: %+v, erwartet fehlt mit Namen", checks[1])
	}
}

func TestCheckDirs(t *testing.T) {
	tmp := t.TempDir()
	checks := CheckDirs(tmp)
	if len(checks) != 4 {
		t.Fatalf("erwartet 4 Checks (home + 3 Unterverzeichnisse), hat %d", len(checks))
	}
	// Home existiert in t.TempDir und ist beschreibbar.
	if checks[0].Status != "ok" {
		t.Errorf("beschreibbares Home: %+v, erwartet ok", checks[0])
	}
	// Die Daemon-Unterverzeichnisse existieren in einem frischen
	// Home nicht — das ist ein fehlt mit dem Install-Hinweis.
	for i := 1; i < 4; i++ {
		c := checks[i]
		if c.Status != "fehlt" || c.FixCmd != "diener setup --install" {
			t.Errorf("fehlendes Unterverzeichnis: %+v, erwartet fehlt + setup --install", c)
		}
		if !strings.Contains(c.Detail, ".agenten-diener") {
			t.Errorf("fehlendes Unterverzeichnis nennt Pfad nicht: %+v", c)
		}
	}
	// Probe-Dateien duerfen nicht liegen bleiben.
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".diener-probe-") {
			t.Errorf("Probedatei blieb liegen: %s", e.Name())
		}
	}
	// Fehlender Home-Ordner -> fehlt (Name muss im Detail stehen).
	c := CheckDirs(filepath.Join(tmp, "gibtsnicht"))[0]
	if c.Status != "fehlt" || !strings.Contains(c.Detail, "gibtsnicht") {
		t.Errorf("fehlendes Home: %+v, erwartet fehlt mit Pfadnamen", c)
	}
}

func TestWriteConfigSkeletonNotOverwrite(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "config.json")
	if err := os.WriteFile(path, []byte(`{"sentinel":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wrote, err := WriteConfigSkeleton(path)
	if err != nil {
		t.Fatalf("WriteConfigSkeleton: %v", err)
	}
	if wrote {
		t.Error("bestehende Config darf nicht ueberschrieben werden (wrote=true)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"sentinel":true}` {
		t.Errorf("bestehende Config wurde veraendert: %q", data)
	}
	// Fehlende Datei: schreiben, gueltiges JSON.
	wrote, err = WriteConfigSkeleton(filepath.Join(tmp, "neu", "config.json"))
	if err != nil {
		t.Fatalf("WriteConfigSkeleton (neu): %v", err)
	}
	if !wrote {
		t.Error("fehlende Config muss geschrieben werden (wrote=false)")
	}
}

func TestRenderUnit(t *testing.T) {
	unit := RenderUnit()
	for _, want := range []string{
		"[Unit]",
		"[Service]",
		"Restart=always",
		"RestartSec=2",
		"ExecStart=%h/.local/bin/agenten-diener --config %h/.agenten-diener/config.json",
		"[Install]",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("Unit fehlt %q:\n%s", want, unit)
		}
	}
}

// TestRenderTaskXMLInhalt: die Windows-Aufgabe ist der Supervisor —
// ONLOGON, RestartOnFailure PT1M, kein Timeout. RunLevel bleibt
// ungeschrieben (Schema-Default Limited; ein explizites
// <RunLevel>Limited</RunLevel> verwirft schtasks laut Realbefund).
// Der Marker DIENER_SUPERVISED=1 kommt per cmd.exe in die Aktion —
// Task-XML kennt kein EnvironmentVariable-Feld.
func TestRenderTaskXMLInhalt(t *testing.T) {
	exe := `C:\Program Files\agenten-diener\agenten-diener.exe`
	body := RenderTaskXML(exe, `C:\Users\testmann`, `C:\Users\testmann\.agenten-diener`)
	for _, want := range []string{
		"<LogonTrigger>",
		"<RestartOnFailure>",
		"<Interval>PT1M</Interval>",
		"DIENER_SUPERVISED=1",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
		"agenten-diener",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Task-XML fehlt: %s\n---\n%s", want, body)
		}
	}
	if strings.Contains(body, "<RunLevel>") {
		t.Errorf("Task-XML enthaelt RunLevel — schtasks verwirft das Element (Schema-Default ist Limited):\n%s", body)
	}
	// Parse-Rundflug: wohlgeformt und die Aktion trifft die exe.
	var task struct {
		Actions struct {
			Exec struct {
				Command          string `xml:"Command"`
				Arguments        string `xml:"Arguments"`
				WorkingDirectory string `xml:"WorkingDirectory"`
			} `xml:"Exec"`
		} `xml:"Actions"`
	}
	if err := xml.Unmarshal([]byte(body), &task); err != nil {
		t.Fatalf("Task-XML nicht wohlgeformt: %v", err)
	}
	if task.Actions.Exec.Command != "cmd.exe" {
		t.Errorf("Command = %q, erwartet cmd.exe", task.Actions.Exec.Command)
	}
	if !strings.Contains(task.Actions.Exec.Arguments, "DIENER_SUPERVISED=1") ||
		!strings.Contains(task.Actions.Exec.Arguments, exe) {
		t.Errorf("Arguments verliert Marker oder exe: %q", task.Actions.Exec.Arguments)
	}
	// Der Daemon-Ausgabe muss ein Ziel haben: ohne Redirect verpufft ein
	// Crash bei Anmeldung spurlos (Realbefund .51: ONLOGON ohne Daemon).
	if !strings.Contains(task.Actions.Exec.Arguments, ">> logs\\daemon.log 2>&1") {
		t.Errorf("Arguments verliert Daemon-Log-Redirect: %q", task.Actions.Exec.Arguments)
	}
}
