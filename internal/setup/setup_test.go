//go:build linux

package setup

import (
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

// TestNSSMDienstArgs: der Windows-Supervisor ist seit dem
// Betreiberentscheid 22.12. ein NSSM-Dienst. Die Builder-Zeilen sind die
// Auslieferungs-Vertragspunkte: --home (LocalSystem hat ein anderes
// Home), AppEnvironmentExtra DIENER_SUPERVISED=1 (self_restart-Gate),
// SERVICE_AUTO_START (Boot ohne Anmeldung — der Kern des Entscheids),
// AppExit Default Restart (NSSM ueberwacht), Log-Append (kein spurloser
// Crash).
func TestNSSMDienstArgs(t *testing.T) {
	argv := nssmServiceSetupArgs(`C:\Users\testmann\.agenten-diener\nssm.exe`, `C:\Users\testmann\.agenten-diener\agenten-diener.exe`, `C:\Users\testmann`, `C:\Users\testmann\.agenten-diener`)
	if !strings.HasSuffix(argv[0][0], "nssm.exe") || argv[0][1] != "install" || argv[0][2] != "agenten-diener" {
		t.Errorf("Install-Zeile falsch: %v", argv[0])
	}
	joined := strings.Join(argv[0], " ")
	if !strings.Contains(joined, `--home C:\Users\testmann`) {
		t.Errorf("Install-Zeile verliert --home: %s", joined)
	}
	flat := ""
	for _, a := range argv {
		flat += strings.Join(a, " ") + "\n"
	}
	for _, want := range []string{
		"set agenten-diener AppDirectory",
		"AppStdout",
		"AppStderr",
		"AppStdoutCreationDisposition 4",
		"AppEnvironmentExtra DIENER_SUPERVISED=1",
		"Start SERVICE_AUTO_START",
		"AppExit Default Restart",
		"AppRestartDelay",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("Dienst-Einstellung fehlt: %s\n---\n%s", want, flat)
		}
	}
	if got := strings.Join(nssmStartArgs("nssm"), " "); got != "nssm start agenten-diener" {
		t.Errorf("nssmStartArgs = %q", got)
	}
	if got := strings.Join(nssmStopArgs("nssm"), " "); got != "nssm stop agenten-diener" {
		t.Errorf("nssmStopArgs = %q", got)
	}
	if got := strings.Join(nssmRemoveArgs("nssm"), " "); got != "nssm remove agenten-diener confirm" {
		t.Errorf("nssmRemoveArgs = %q", got)
	}
}
