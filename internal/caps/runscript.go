package caps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"agenten-diener/internal/registry"
)

// RunScript liefert die Faehigkeit "run_script": ein Script aus
// ScriptsDir per argv ausfuehren. Der Name wird ZWEIMAL geprueft
// (Validate und Handle), damit auch ein direkt aufgerufeneter Handler
// nicht durchrutscht.
func RunScript() *registry.Capability {
	return &registry.Capability{
		Name:       "run_script",
		SchemaJSON: `{"type":"object","name":"run_script","description":"Fuehrt ein Script aus ScriptsDir aus.","fields":{"script_name":"erforderlich; ^[A-Za-z0-9._-]+$; keine Pfad-Separatoren, kein ..","args":"optional; Array von Strings","working_dir":"optional; wie bei exec","env":"optional","timeout_sec":"optional; >= 0","grace_sec":"optional; >= 0"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parsePayload(raw)
			if err != nil {
				return err
			}
			if err := validateCommon(p, false); err != nil {
				return err
			}
			if p.ScriptName == "" {
				return fmt.Errorf("script_name fehlt oder ist leer")
			}
			if !scriptNameRE.MatchString(p.ScriptName) {
				return fmt.Errorf("script_name %q ungueltig: erlaubt sind nur Buchstaben, Ziffern, . _ - (keine Pfad-Separatoren, kein ..)", p.ScriptName)
			}
			if strings.Contains(p.ScriptName, "..") {
				return fmt.Errorf("script_name %q enthaelt .. — Pfad-Traversal abgelehnt", p.ScriptName)
			}
			if p.Argv != nil {
				return fmt.Errorf("run_script versteht kein argv-Feld — Skript und args statt dessen")
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parsePayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateCommon(p, false); err != nil {
				return nil, err
			}
			if p.ScriptName == "" {
				return nil, fmt.Errorf("script_name fehlt oder ist leer")
			}
			if !scriptNameRE.MatchString(p.ScriptName) || strings.Contains(p.ScriptName, "..") {
				return nil, fmt.Errorf("script_name %q ungueltig: erlaubt sind nur Buchstaben, Ziffern, . _ - (kein .., keine Pfad-Separatoren)", p.ScriptName)
			}
			scriptPath := filepath.Join(run.ScriptsDir, p.ScriptName)
			info, err := os.Stat(scriptPath)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, fmt.Errorf("script %q existiert nicht (erwartet: %s)", p.ScriptName, scriptPath)
				}
				return nil, fmt.Errorf("script %q nicht pruefbar: %w", p.ScriptName, err)
			}
			if info.IsDir() {
				return nil, fmt.Errorf("script %q ist ein Verzeichnis, kein Script: %s", p.ScriptName, scriptPath)
			}
			if err := execBitCheck(p.ScriptName, scriptPath, info); err != nil {
				return nil, err
			}
			dir, err := resolveDir(p, run)
			if err != nil {
				return nil, err
			}
			argv := append(interpreterPrefix(scriptPath), p.Args...)
			return runAndClean(p, dir, argv, run)
		},
	}
}
