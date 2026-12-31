package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadGIDefaults prueft die GUI-Defaults (Phase 2): enable_gui ist
// Opt-In (Default AUS), gui_failsafe_corner ist Default AN.
func TestLoadGIDefaults(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "Machen"), 0o755); err != nil {
		t.Fatalf("Machen-Ordner anlegen: %v", err)
	}
	t.Setenv("HOME", home)

	// Leere Config = Defaults.
	p := writeTempConfig(t, "{}")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load(%q): %v", p, err)
	}
	if cfg.EnableGUI {
		t.Errorf("EnableGUI = true, erwartet Default false (Opt-In)")
	}
	if !cfg.GUIFailsafeCorner {
		t.Errorf("GUIFailsafeCorner = false, erwartet Default true")
	}
}

// TestLoadGUIExplicit uebersteuert beide GUI-Felder explizit.
func TestLoadGUIExplicit(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "Machen"), 0o755); err != nil {
		t.Fatalf("Machen-Ordner anlegen: %v", err)
	}
	t.Setenv("HOME", home)

	p := writeTempConfig(t, `{"enable_gui": true, "gui_failsafe_corner": false}`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load(%q): %v", p, err)
	}
	if !cfg.EnableGUI {
		t.Errorf("EnableGUI = false, erwartet true")
	}
	if cfg.GUIFailsafeCorner {
		t.Errorf("GUIFailsafeCorner = true, erwartet false")
	}

	// Zuruecksetzen auf explizit false: Feld da, Wert false.
	p2 := writeTempConfig(t, `{"enable_gui": false}`)
	cfg2, err := Load(p2)
	if err != nil {
		t.Fatalf("Load(%q): %v", p2, err)
	}
	if cfg2.EnableGUI {
		t.Errorf("EnableGUI = true, erwartet false")
	}
	if !cfg2.GUIFailsafeCorner {
		t.Errorf("GUIFailsafeCorner = false, erwartet Default true")
	}
}