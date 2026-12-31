// Package config laedt und validiert die Diener-Config. Grundsatz: laute
// Fehler, keine versteckten Fallbacks — jede Ablehnung nennt pfad, feld
// und konkreten wert.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agenten-diener/internal/paths"
)

// TLSConfig sind die Pfade zum Server-Zertifikat und zum Schluessel,
// mit denen der Daemon per ListenAndServeTLS lauscht. Zeigt das tls-
// Feld in der Config auf so ein Paar (oder auf ein unvollstaendiges),
// ist TLS AN — beide Pfade sind dann Pflicht.
type TLSConfig struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

// Config ist die vollstaendige Diener-Konfiguration.
type Config struct {
	Port           int      `json:"port"`
	AllowedRoots   []string `json:"allowed_roots"`
	MaxConcurrency int      `json:"max_concurrency"`
	Backend        string   `json:"backend"`
	Home           string   `json:"home"`
	DienerID       string   `json:"diener_id"`
	DropWindowSec  int      `json:"drop_window_sec"`
	MaxDropBytes   int      `json:"max_drop_bytes"`
	// TLS ist nil, solange das tls-Feld fehlt (Default: nacktes HTTP).
	// Ist es gesetzt, sind cert und key Pflicht — fehlt eines, ist es
	// ein lauter Konfigurationsfehler (kein HTTP-Notbetrieb).
	TLS *TLSConfig `json:"tls,omitempty"`
	// JobDefaultTimeoutSec ist der Ersatz-Timeout fuer Jobs ohne
	// timeout_sec (I-2: 0 wuerde "fuer immer blockieren" bedeuten).
	// Muss > 0 sein.
	JobDefaultTimeoutSec int `json:"job_default_timeout_sec"`

	// EnableGUI schaltet die gui_*-Faehigkeiten (gui_screenshot,
	// gui_mouse, gui_keyboard) frei. Default AUS (Opt-In): ohne das
	// Feld verweigert Validate jeden gui_*-Job mit "enable_gui ist
	// aus". Doku-Kopplung: TLS-Empfehlung.
	EnableGUI bool `json:"enable_gui"`
	// GUIFailsafeCorner schaltet die Eck-Ueberwachung ab (x <= 2 &&
	// y <= 2 => laufende Maus-/Keyboard-Aktion wird 'interrupted').
	// Default AN — nur Headless-Testrechner ohne physische Maus
	// brauchen es aus.
	GUIFailsafeCorner bool `json:"gui_failsafe_corner"`

	// PortSource nennt, woher der effektive Port stammt: "variable"
	// (DIENER_PORT), "config" (config.json) oder "default" (8471).
	// Reine Laufzeitinfo, kein JSON-Feld.
	PortSource string `json:"-"`
}

// fileConfig spiegelt die JSON-Datei mit Pointern, damit "feld fehlt"
// von "feld ist null/leer" unterscheidbar bleibt.
type fileConfig struct {
	Port                 *int      `json:"port"`
	AllowedRoots         *[]string `json:"allowed_roots"`
	MaxConcurrency       *int      `json:"max_concurrency"`
	Backend              *string   `json:"backend"`
	Home                 *string   `json:"home"`
	DienerID             *string   `json:"diener_id"`
	DropWindowSec        *int      `json:"drop_window_sec"`
	MaxDropBytes         *int      `json:"max_drop_bytes"`
	JobDefaultTimeoutSec *int      `json:"job_default_timeout_sec"`
	EnableGUI            *bool     `json:"enable_gui"`
	GUIFailsafeCorner    *bool     `json:"gui_failsafe_corner"`
	TLS                  *fileTLS  `json:"tls"`
}

// fileTLS ist die tls-Unterschrift der JSON-Datei: null/fehlend = TLS
// aus; ein Objekt (auch ein leeres oder halbstaendiges) = TLS an und
// cert+key Pflicht.
type fileTLS struct {
	Cert *string `json:"cert"`
	Key  *string `json:"key"`
}

// Defaults gemäss Phase-1-Plan (Task 1, Step 3).
const (
	defaultPort              = 8471
	defaultMaxConcurrency    = 1
	defaultBackend           = "auto"
	defaultDropWindowSec     = 900
	defaultMaxDropBytes      = 1048576
	defaultJobDefaultTimeout = 3600

	// GUI-Defaults (Phase 2): enable_gui ist Opt-In (AUS),
	// gui_failsafe_corner ist an (Eck-Ueberwachung nur bei
	// Headless-Testrechnern abschaltbar).
	defaultEnableGUI         = false
	defaultGUIFailsafeCorner = true
)

// validBackends sind die erlaubten Supervisor-Backends. Kein stiller
// Fallback: ein unbekannter wert ist ein lauter fehler.
var validBackends = map[string]bool{"auto": true, "cgroup2": true, "setpgid": true, "jobobject": true}

// Load liest die JSON-Config aus path, ergaenzt fehlende felder mit
// Defaults und validiert das Ergebnis. Erlaubte Roots werden mit
// Tilde-Expandiert; die Default-Liste enthaelt nur Wurzeln, die
// tatsaechlich existieren.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config %s nicht lesbar: %w", path, err)
	}
	var file fileConfig
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("config %s ist kein gueltiges JSON: %w", path, err)
	}

	cfg := &Config{
		Port:                 defaultPort,
		MaxConcurrency:       defaultMaxConcurrency,
		Backend:              defaultBackend,
		DropWindowSec:        defaultDropWindowSec,
		MaxDropBytes:         defaultMaxDropBytes,
		JobDefaultTimeoutSec: defaultJobDefaultTimeout,
		// enable_gui: Opt-In (Default AUS). gui_failsafe_corner:
		// Default AN (Eck-Ueberwachung nur bei Headless abschaltbar).
		EnableGUI:         defaultEnableGUI,
		GUIFailsafeCorner: defaultGUIFailsafeCorner,
	}

	// Home: explizit oder aus der Umgebung.
	if file.Home != nil {
		cfg.Home = *file.Home
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("config %s: home fehlt und nicht ermittelbar: %w", path, err)
		}
		cfg.Home = home
	}
	if cfg.Home == "" {
		return nil, fmt.Errorf("config %s: home ist leer", path)
	}

	if file.Port != nil {
		cfg.Port = *file.Port
		cfg.PortSource = "config"
	} else {
		cfg.PortSource = "default"
	}

	// DIENER_PORT (Task 21): Umgebungs-Override mit hoechster Prioritaet
	// (DIENER_PORT > config.json > Default 8471). Leere Variable zaehlt
	// als nicht gesetzt. Ungueltig (kein Integer, <1, >65535) ist ein
	// lauter Fehler — stilles Retten gibt es keins; der Aufrufer (main)
	// beendet mit Exit != 0.
	if raw, ok := os.LookupEnv("DIENER_PORT"); ok && raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil {
			return nil, fmt.Errorf("DIENER_PORT=%q ist keine gueltige Zahl: %w", raw, err)
		}
		if p < 1 || p > 65535 {
			return nil, fmt.Errorf("DIENER_PORT=%q liegt nicht in 1..65535", raw)
		}
		cfg.Port = p
		cfg.PortSource = "variable"
	}
	if file.MaxConcurrency != nil {
		cfg.MaxConcurrency = *file.MaxConcurrency
	}
	if file.Backend != nil {
		cfg.Backend = *file.Backend
	}
	if file.DienerID != nil {
		cfg.DienerID = *file.DienerID
	}
	if file.DropWindowSec != nil {
		cfg.DropWindowSec = *file.DropWindowSec
	}
	if file.MaxDropBytes != nil {
		cfg.MaxDropBytes = *file.MaxDropBytes
	}
	if file.JobDefaultTimeoutSec != nil {
		cfg.JobDefaultTimeoutSec = *file.JobDefaultTimeoutSec
	}
	if file.EnableGUI != nil {
		cfg.EnableGUI = *file.EnableGUI
	}
	if file.GUIFailsafeCorner != nil {
		cfg.GUIFailsafeCorner = *file.GUIFailsafeCorner
	}

	// TLS (Addon): Feld fehlt oder null -> nil (HTTP wie bisher). Ein
	// Objekt — auch {"tls":{}} oder halbstaendig — schaltet TLS an und
	// verlangt cert UND key. Leere Werte oder fehlende Haelfte sind ein
	// lauter Fehler, kein stiller HTTP-Rueckfall.
	if file.TLS != nil {
		cert, key := "", ""
		if file.TLS.Cert != nil {
			cert = *file.TLS.Cert
		}
		if file.TLS.Key != nil {
			key = *file.TLS.Key
		}
		if cert == "" || key == "" {
			fehlend := make([]string, 0, 2)
			if cert == "" {
				fehlend = append(fehlend, "cert")
			}
			if key == "" {
				fehlend = append(fehlend, "key")
			}
			return nil, fmt.Errorf("config %s: tls ist gesetzt, aber feld/felder %s fehlen (leer) — tls braucht BEIDE pfade (cert und key); zum Deaktivieren das tls-Feld ganz entfernen oder mit \"diener setup --tls-init\" erzeugen", path, strings.Join(fehlend, " und "))
		}
		cfg.TLS = &TLSConfig{
			Cert: paths.ExpandTilde(cert, cfg.Home),
			Key:  paths.ExpandTilde(key, cfg.Home),
		}
	}

	// AllowedRoots: explizite Liste (Tilde expandiert, kein
	// Existenzfilter) oder Defaults (nur existierende Roots).
	if file.AllowedRoots != nil {
		if len(*file.AllowedRoots) == 0 {
			return nil, fmt.Errorf("config %s: allowed_roots ist leer — mindestens eine wurzel noetig", path)
		}
		cfg.AllowedRoots = make([]string, 0, len(*file.AllowedRoots))
		for _, r := range *file.AllowedRoots {
			cfg.AllowedRoots = append(cfg.AllowedRoots, paths.ExpandTilde(r, cfg.Home))
		}
	} else {
		cfg.AllowedRoots = defaultRoots(cfg.Home)
	}

	if err := cfg.validate(path); err != nil {
		return nil, err
	}
	return cfg, nil
}

// defaultRoots baut die Startliste: Home + /workspace + ~/Machen + /work,
// jeweils nur wenn der Ordner existiert.
func defaultRoots(home string) []string {
	candidates := []string{home, "/workspace", filepath.Join(home, "Machen"), "/work"}
	roots := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		fi, err := os.Stat(c)
		if err != nil || !fi.IsDir() {
			continue
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		roots = append(roots, c)
	}
	return roots
}

// Defaults liefert eine Config mit den Phase-1-Defaults (port 8471,
// max_concurrency 1, backend auto, 1h Job-Timeout, 15-Minuten-Drop-
// Fenster) und den existierenden Default-Roots. Fuer `setup --check`,
// wenn noch keine Config-Datei existiert.
func Defaults() *Config {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	roots := defaultRoots(home)
	if len(roots) == 0 {
		// Pruefung muss ohne Config trotzdem laufen koennen: Home als
		// minimale Wurzel, auch wenn es (noch) nicht existiert.
		roots = []string{home}
	}
	return &Config{
		Port:                 defaultPort,
		MaxConcurrency:       defaultMaxConcurrency,
		Backend:              defaultBackend,
		Home:                 home,
		DropWindowSec:        defaultDropWindowSec,
		MaxDropBytes:         defaultMaxDropBytes,
		JobDefaultTimeoutSec: defaultJobDefaultTimeout,
		AllowedRoots:         roots,
		PortSource:           "default",
	}
}

// MarshalJSON schreibt die Config als eingeruecktes JSON (fuer das
// Config-Skelett von `setup --install`). Der Alias-Typ verhindert die
// Rekursion (sonst ruft MarshalIndent die eigene MarshalJSON wieder
// auf).
func (c *Config) MarshalJSON() ([]byte, error) {
	type plain Config
	return json.MarshalIndent((*plain)(c), "", "  ")
}

// validate prueft alle werte und meldet jeden problem laut mit feldname
// und konkretem wert.
func (c *Config) validate(path string) error {
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("config %s: port=%d liegt nicht in 1..65535", path, c.Port)
	}
	if c.MaxConcurrency < 1 {
		return fmt.Errorf("config %s: max_concurrency=%d muss >= 1 sein", path, c.MaxConcurrency)
	}
	if !validBackends[c.Backend] {
		return fmt.Errorf("config %s: backend=%q ist ungueltig, erlaubt: auto, cgroup2, setpgid, jobobject", path, c.Backend)
	}
	if c.DropWindowSec < 1 {
		return fmt.Errorf("config %s: drop_window_sec=%d muss >= 1 sein", path, c.DropWindowSec)
	}
	if c.MaxDropBytes < 1 {
		return fmt.Errorf("config %s: max_drop_bytes=%d muss >= 1 sein", path, c.MaxDropBytes)
	}
	if c.JobDefaultTimeoutSec < 1 {
		// 0 wuerde heissen "ohne timeout_sec fuer immer blockieren" —
		// genau die Haenger-Falle (I-2), die das Feld schliessen soll.
		return fmt.Errorf("config %s: job_default_timeout_sec=%d muss > 0 sein (0 hiesse 'ohne timeout_sec fuer immer blockieren')", path, c.JobDefaultTimeoutSec)
	}
	if len(c.AllowedRoots) == 0 {
		return fmt.Errorf("config %s: allowed_roots ist leer — kein pfad waere erlaubt", path)
	}
	return nil
}
