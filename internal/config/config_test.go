package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTempConfig schreibt content in eine temporäre Datei und gibt den
// Pfad zurück.
func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("Config-Datei schreiben: %v", err)
	}
	return p
}

func TestLoadDefaults(t *testing.T) {
	home := t.TempDir()
	// ~/Machen anlegen, damit der optionale Default-Root existiert.
	if err := os.Mkdir(filepath.Join(home, "Machen"), 0o755); err != nil {
		t.Fatalf("Machen-Ordner anlegen: %v", err)
	}
	t.Setenv("HOME", home)

	p := writeTempConfig(t, "{}")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load(%q): %v", p, err)
	}

	if cfg.Port != 8471 {
		t.Errorf("Port = %d, erwartet 8471", cfg.Port)
	}
	if cfg.MaxConcurrency != 1 {
		t.Errorf("MaxConcurrency = %d, erwartet 1", cfg.MaxConcurrency)
	}
	if cfg.Backend != "auto" {
		t.Errorf("Backend = %q, erwartet %q", cfg.Backend, "auto")
	}
	if cfg.DropWindowSec != 900 {
		t.Errorf("DropWindowSec = %d, erwartet 900", cfg.DropWindowSec)
	}
	if cfg.MaxDropBytes != 1048576 {
		t.Errorf("MaxDropBytes = %d, erwartet 1048576", cfg.MaxDropBytes)
	}
	if cfg.JobDefaultTimeoutSec != 3600 {
		t.Errorf("JobDefaultTimeoutSec = %d, erwartet 3600", cfg.JobDefaultTimeoutSec)
	}
	if cfg.Home != home {
		t.Errorf("Home = %q, erwartet %q", cfg.Home, home)
	}

	// Defaults: Home + ~/Machen (existent), plus optionale system roots,
	// die nur existieren, wenn sie vor Ort tatsächlich da sind.
	want := map[string]bool{home: true, filepath.Join(home, "Machen"): true}
	for _, r := range cfg.AllowedRoots {
		if _, ok := want[r]; ok {
			delete(want, r)
			continue
		}
		fi, err := os.Stat(r)
		if err != nil || !fi.IsDir() {
			t.Errorf("Default-Root %q existiert nicht, gehört nicht in AllowedRoots", r)
		}
	}
	if len(want) != 0 {
		t.Errorf("erwartete Default-Roots fehlen: %v", want)
	}
}

func TestLoadDefaultsSkipMissingOptionalRoots(t *testing.T) {
	home := t.TempDir() // bewusst OHNE Machen-Ordner
	t.Setenv("HOME", home)

	p := writeTempConfig(t, "{}")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load(%q): %v", p, err)
	}
	for _, r := range cfg.AllowedRoots {
		if r == filepath.Join(home, "Machen") {
			t.Errorf("AllowedRoots enthaelt %q, obwohl er nicht existiert", r)
		}
	}
	if len(cfg.AllowedRoots) == 0 || cfg.AllowedRoots[0] != home {
		t.Errorf("AllowedRoots[0] = %v, erwartet Home zuerst", cfg.AllowedRoots)
	}
}

func TestLoadExplicitOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	content := `{
		"port": 9000,
		"allowed_roots": ["` + home + `", "~/Machen", "/nonexistent-root-xyz"],
		"max_concurrency": 4,
		"backend": "setpgid",
		"diener_id": "test-host",
		"drop_window_sec": 60,
		"max_drop_bytes": 2048,
		"job_default_timeout_sec": 120
	}`
	p := writeTempConfig(t, content)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load(%q): %v", p, err)
	}

	if cfg.Port != 9000 {
		t.Errorf("Port = %d, erwartet 9000", cfg.Port)
	}
	if cfg.MaxConcurrency != 4 {
		t.Errorf("MaxConcurrency = %d, erwartet 4", cfg.MaxConcurrency)
	}
	if cfg.Backend != "setpgid" {
		t.Errorf("Backend = %q, erwartet setpgid", cfg.Backend)
	}
	if cfg.DienerID != "test-host" {
		t.Errorf("DienerID = %q, erwartet test-host", cfg.DienerID)
	}
	if cfg.DropWindowSec != 60 {
		t.Errorf("DropWindowSec = %d, erwartet 60", cfg.DropWindowSec)
	}
	if cfg.MaxDropBytes != 2048 {
		t.Errorf("MaxDropBytes = %d, erwartet 2048", cfg.MaxDropBytes)
	}
	if cfg.JobDefaultTimeoutSec != 120 {
		t.Errorf("JobDefaultTimeoutSec = %d, erwartet 120", cfg.JobDefaultTimeoutSec)
	}
	if cfg.Home != home {
		t.Errorf("Home = %q, erwartet %q", cfg.Home, home)
	}
	// Explicit allowed_roots werden uebernommen (Tilde expandiert),
	// ohne Existenzfilter.
	wantRoots := []string{home, filepath.Join(home, "Machen"), "/nonexistent-root-xyz"}
	if len(cfg.AllowedRoots) != len(wantRoots) {
		t.Fatalf("AllowedRoots = %v, erwartet %v", cfg.AllowedRoots, wantRoots)
	}
	for i, r := range wantRoots {
		if cfg.AllowedRoots[i] != r {
			t.Errorf("AllowedRoots[%d] = %q, erwartet %q", i, cfg.AllowedRoots[i], r)
		}
	}
}

func TestLoadMissingFileIsLoud(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gibts-nicht.json")
	_, err := Load(p)
	if err == nil {
		t.Fatalf("Load(%q) = nil, erwartet Fehler", p)
	}
	if !strings.Contains(err.Error(), p) {
		t.Errorf("Fehlermeldung nennt den pfad %q nicht: %v", p, err)
	}
}

func TestLoadMalformedJSONIsLoud(t *testing.T) {
	p := writeTempConfig(t, "{port: 8471") // kein gueltiges JSON
	_, err := Load(p)
	if err == nil {
		t.Fatalf("Load(%q) = nil, erwartet Fehler", p)
	}
	if !strings.Contains(err.Error(), p) {
		t.Errorf("Fehlermeldung nennt den pfad %q nicht: %v", p, err)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	tests := []struct {
		name, content, wantInMsg string
	}{
		{"port 0", `{"port": 0}`, "port"},
		{"port ausserhalb", `{"port": 70000}`, "port"},
		{"max_concurrency 0", `{"max_concurrency": 0}`, "max_concurrency"},
		{"unbekanntes backend", `{"backend": "quasi"}`, "backend"},
		{"drop_window_sec 0", `{"drop_window_sec": 0}`, "drop_window_sec"},
		{"max_drop_bytes 0", `{"max_drop_bytes": 0}`, "max_drop_bytes"},
		{"job_default_timeout_sec 0", `{"job_default_timeout_sec": 0}`, "job_default_timeout_sec"},
		{"job_default_timeout_sec negativ", `{"job_default_timeout_sec": -5}`, "job_default_timeout_sec"},
		{"leere allowed_roots", `{"allowed_roots": []}`, "allowed_roots"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempConfig(t, tc.content)
			_, err := Load(p)
			if err == nil {
				t.Fatalf("Load(%q) mit %s = nil, erwartet Fehler", p, tc.content)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.wantInMsg) {
				t.Errorf("Fehlermeldung %q nennt %q nicht", err.Error(), tc.wantInMsg)
			}
		})
	}
}

// --- Task 21: DIENER_PORT-Umgebungs-Override ---

func TestPortSourceDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIENER_PORT", "")
	p := writeTempConfig(t, "{}")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 8471 {
		t.Errorf("Port = %d, erwartet 8471", cfg.Port)
	}
	if cfg.PortSource != "default" {
		t.Errorf("PortSource = %q, erwartet %q", cfg.PortSource, "default")
	}
}

func TestPortSourceConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIENER_PORT", "")
	p := writeTempConfig(t, `{"port": 9000}`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 {
		t.Errorf("Port = %d, erwartet 9000", cfg.Port)
	}
	if cfg.PortSource != "config" {
		t.Errorf("PortSource = %q, erwartet %q", cfg.PortSource, "config")
	}
}

func TestPortSourceVariableWins(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIENER_PORT", "7777")
	p := writeTempConfig(t, `{"port": 9000}`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 7777 {
		t.Errorf("Port = %d, erwartet 7777 (Variable gewinnt)", cfg.Port)
	}
	if cfg.PortSource != "variable" {
		t.Errorf("PortSource = %q, erwartet %q", cfg.PortSource, "variable")
	}
}

func TestPortSourceVariableInvalid(t *testing.T) {
	for _, bad := range []string{"0", "abc", "-5", "65536"} {
		t.Run(bad, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("DIENER_PORT", bad)
			p := writeTempConfig(t, `{"port": 9000}`)
			cfg, err := Load(p)
			if err == nil {
				t.Fatalf("Load mit DIENER_PORT=%q: erwartet Fehler, bekommen Port=%d", bad, cfg.Port)
			}
			if !strings.Contains(err.Error(), "DIENER_PORT") {
				t.Errorf("Fehler nennt DIENER_PORT nicht: %v", err)
			}
		})
	}
}

func TestPortSourceVariableEmptyIgnored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIENER_PORT", "")
	p := writeTempConfig(t, `{"port": 9000}`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 {
		t.Errorf("Port = %d, erwartet 9000 (leere Variable = nicht gesetzt)", cfg.Port)
	}
	if cfg.PortSource != "config" {
		t.Errorf("PortSource = %q, erwartet %q", cfg.PortSource, "config")
	}
}

func TestBackendJobobjectGueltig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p := writeTempConfig(t, `{"backend": "jobobject"}`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load backend=jobobject: %v", err)
	}
	if cfg.Backend != "jobobject" {
		t.Errorf("Backend = %q, erwartet jobobject", cfg.Backend)
	}
}

func TestBackendUnbekanntListetErlaubte(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p := writeTempConfig(t, `{"backend": "quasi"}`)
	_, err := Load(p)
	if err == nil {
		t.Fatalf("Load backend=quasi = nil, erwartet Fehler")
	}
	for _, want := range []string{"auto", "cgroup2", "setpgid", "jobobject"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Fehlermeldung %q nennt %q nicht", err.Error(), want)
		}
	}
}
