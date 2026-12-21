// Package config laedt und validiert die Diener-Config. Grundsatz: laute
// Fehler, keine versteckten Fallbacks — jede Ablehnung nennt pfad, feld
// und konkreten wert.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"agenten-diener/internal/paths"
)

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
	// JobDefaultTimeoutSec ist der Ersatz-Timeout fuer Jobs ohne
	// timeout_sec (I-2: 0 wuerde "fuer immer blockieren" bedeuten).
	// Muss > 0 sein.
	JobDefaultTimeoutSec int `json:"job_default_timeout_sec"`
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
}

// Defaults gemäss Phase-1-Plan (Task 1, Step 3).
const (
	defaultPort              = 8471
	defaultMaxConcurrency    = 1
	defaultBackend           = "auto"
	defaultDropWindowSec     = 900
	defaultMaxDropBytes      = 1048576
	defaultJobDefaultTimeout = 3600
)

// validBackends sind die erlaubten Supervisor-Backends. Kein stiller
// Fallback: ein unbekannter wert ist ein lauter fehler.
var validBackends = map[string]bool{"auto": true, "cgroup2": true, "setpgid": true}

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
		return fmt.Errorf("config %s: backend=%q ist ungueltig, erlaubt: auto, cgroup2, setpgid", path, c.Backend)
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
