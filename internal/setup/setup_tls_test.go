package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/config"
	"agenten-diener/internal/tlscerts"
)

func TestAskTLS(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		yes   bool
		isTTY bool
		want  bool
		wantL string // erwartete Zeile im Nicht-TTY-Zweig
	}{
		{"J", "J\n", false, true, true, ""},
		{"j", "j\n", false, true, true, ""},
		{"Ja", "Ja\r\n", false, true, true, ""},
		{"N", "N\n", false, true, false, ""},
		{"Enter-Default", "\n", false, true, false, ""},
		{"Mull gilt als N", "maybe\n", false, true, false, ""},
		{"EOF gilt als N", "", false, true, false, ""},
		{"kein TTY", "J\n", false, false, false, "install: TLS nicht aktiviert (Default)"},
		{"--yes", "J\n", true, true, false, "install: TLS nicht aktiviert (Default)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			got := AskTLS(strings.NewReader(c.in), &out, c.yes, func() bool { return c.isTTY })
			if got != c.want {
				t.Errorf("AskTLS = %v, erwartet %v", got, c.want)
			}
			if c.wantL != "" && !strings.Contains(out.String(), c.wantL) {
				t.Errorf("Ausgabe nennt %q nicht: %q", c.wantL, out.String())
			}
			if c.isTTY && !c.yes && !strings.Contains(out.String(), "TLS aktivieren? (J/N) [N]") {
				t.Errorf("interaktiver Zweig fragt nicht: %q", out.String())
			}
		})
	}
}

func TestSetTLSField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// Fehlende Datei: Skelett wird angelegt, tls-Feld landets drin.
	if err := SetTLSField(path, "/x/ca.crt", "/x/server.key"); err != nil {
		t.Fatalf("SetTLSField: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("kein JSON: %v", err)
	}
	if _, ok := fields["tls"]; !ok {
		t.Errorf("tls-Feld fehlt: %s", data)
	}
	// Bestehende Felder bleiben unangetastet.
	before, _ := os.ReadFile(path)
	if err := SetTLSField(path, "/y/ca.crt", "/y/server.key"); err != nil {
		t.Fatalf("SetTLSField 2: %v", err)
	}
	after, _ := os.ReadFile(path)
	var f1, f2 map[string]json.RawMessage
	json.Unmarshal(before, &f1)
	json.Unmarshal(after, &f2)
	if len(f1) != len(f2) {
		t.Errorf("Feldanzahl changed %d -> %d", len(f1), len(f2))
	}
	if !strings.Contains(string(after), "/y/ca.crt") {
		t.Errorf("tls-Feld nicht aktualisiert: %s", after)
	}
}

func TestCheckTLS(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.json")

	// 1) deaktiviert.
	cfg := config.Defaults()
	cfg.Home = home
	c := CheckTLS(cfg)
	if c.Status != "ok" || !strings.Contains(c.Detail, "deaktiviert") {
		t.Errorf("ohne tls-Feld: %+v, erwartet ok/deaktiviert", c)
	}

	// 2) tls gesetzt, Cert fehlt.
	cfg.TLS = &config.TLSConfig{Cert: filepath.Join(home, "tls", "server.crt"), Key: filepath.Join(home, "tls", "server.key")}
	c = CheckTLS(cfg)
	if c.Status != "fehlt" || !strings.Contains(c.FixCmd, "tls-init") {
		t.Errorf("tls ohne Cert: %+v, erwartet fehlt + tls-init-Behebung", c)
	}

	// 3) tls-init -> aktiv mit Gueltigkeit.
	res, err := tlscerts.Init(filepath.Join(home, "tls"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TLS = &config.TLSConfig{Cert: res.CertPath, Key: res.KeyPath}
	c = CheckTLS(cfg)
	if c.Status != "ok" || !strings.Contains(c.Detail, "gueltig bis") {
		t.Errorf("tls aktiv: %+v, erwartet ok + Gueltigkeit", c)
	}
	_ = cfgPath
}

func TestCheckTLSInRunChecks(t *testing.T) {
	home := t.TempDir()
	cfg := config.Defaults()
	cfg.Home = home
	cfg.AllowedRoots = []string{home}
	checks := RunChecks(cfg, "/bin/true")
	var tlsChecks []Check
	for _, c := range checks {
		if c.Name == "tls" {
			tlsChecks = append(tlsChecks, c)
		}
	}
	if len(tlsChecks) != 1 {
		t.Fatalf("RunChecks enthaelt %d tls-Punkte, erwartet 1", len(tlsChecks))
	}
	if tlsChecks[0].Status != "ok" || !strings.Contains(tlsChecks[0].Detail, "deaktiviert") {
		t.Errorf("RunChecks tls: %+v", tlsChecks[0])
	}
}

// TestInstallTLSQuestion treibt die ganze Installation mit injizierten
// io.Reader/Writer: J erzeugt die Materialien + tls-Feld in der Config,
// N (Default) laesst beides. Systemd/tmux-Lautsprecher sind egal — der
// Exit-Code wird nicht geprueft, nur der TLS-Zweig.
func TestInstallTLSQuestion(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  string
		wantTLS bool
	}{
		{"J aktiviert TLS", "J\n", true},
		{"N laesst es", "N\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.json")
			cfg := config.Defaults()
			cfg.Home = home
			var out, errOut bytes.Buffer
			Install(cfg, "", cfgPath, InstallOpts{
				In:    strings.NewReader(c.answer),
				Out:   &out,
				Err:   &errOut,
				IsTTY: func() bool { return true },
			})
			loaded, err := config.Load(cfgPath)
			if err != nil {
				t.Fatalf("config.Load nach Install: %v", err)
			}
			if c.wantTLS && loaded.TLS == nil {
				t.Fatalf("tls-Feld fehlt nach J-Antwort; Output:\n%s\nFehler:\n%s", out.String(), errOut.String())
			}
			if !c.wantTLS && loaded.TLS != nil {
				t.Errorf("tls-Feld gesetzt trotz N; Output:\n%s", out.String())
			}
			if c.wantTLS {
				if _, err := os.Stat(loaded.TLS.Cert); err != nil {
					t.Errorf("cert fehlt: %v", err)
				}
				if _, err := os.Stat(loaded.TLS.Key); err != nil {
					t.Errorf("key fehlt: %v", err)
				}
				if !strings.Contains(out.String(), "TLS aktiviert") {
					t.Errorf("Ausgabe meldet Aktivierung nicht:\n%s", out.String())
				}
			} else if !strings.Contains(out.String(), "TLS aktivieren? (J/N) [N]") {
				// Interaktiver N-Zweig: die Frage wurde gestellt und
				// mit N beantwortet (die Default-Zeile gehoert in den
				// Nicht-TTY-/--yes-Zweig, nicht hierher).
				t.Errorf("N-Zweig stellte die Frage nicht:\n%s", out.String())
			}
		})
	}
}

// TestInstallTLSYesNonInteractive: --yes bzw. kein TTY -> N + Zeile.
func TestInstallTLSYesNonInteractive(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.json")
	cfg := config.Defaults()
	cfg.Home = home
	var out, errOut bytes.Buffer
	Install(cfg, "", cfgPath, InstallOpts{
		In:    strings.NewReader("J\n"), // wg. --yes muss IGNORIERT werden
		Out:   &out,
		Err:   &errOut,
		IsTTY: func() bool { return true },
		Yes:   true,
	})
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.TLS != nil {
		t.Errorf("--yes: tls-Feld wurde trotzdem geschrieben: %+v", loaded.TLS)
	}
	if !strings.Contains(out.String(), "install: TLS nicht aktiviert (Default)") {
		t.Errorf("--yes-Zeile fehlt:\n%s", out.String())
	}
}
