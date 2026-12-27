// Package caps liefert die konkreten Faehigkeiten des Agenten-Dieners:
// exec (beliebiger argv-Start) und run_script (Script aus ScriptsDir).
// Beide teilen sich dieselbe Start-/Wait-/Cleanup-Pipeline; Validation
// ist laut: jede Ablehnung nennt den konkreten Wert.
package caps

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"agenten-diener/internal/paths"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/supervisor"
	"agenten-diener/internal/ulid"
)

// scriptNameRE laesst nur einfache Namen zu: Buchstaben, Ziffern,
// Punkt, Unterstrich, Bindestrich. Keine Pfad-Separatoren, kein "..".
var scriptNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// payload ist die gemeinsame Payload-Struktur beider Faehigkeiten.
type payload struct {
	Argv       []string `json:"argv"`
	ScriptName string   `json:"script_name"`
	Args       []string `json:"args"`
	WorkingDir string   `json:"working_dir"`
	Env        []string `json:"env"`
	TimeoutSec int      `json:"timeout_sec"`
	GraceSec   int      `json:"grace_sec"`
}

// parsePayload dekodiert strikt: unbekannte Felder sind ein lauter
// Fehler, damit Tippfehler nicht still ignoriert werden.
func parsePayload(raw json.RawMessage) (payload, error) {
	var p payload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// validateCommon prueft die Felder, die beide Faehigkeiten teilen.
func validateCommon(p payload, requireArgv bool) error {
	if requireArgv {
		if len(p.Argv) == 0 {
			return fmt.Errorf("argv ist leer — mindestens ein Programm noetig")
		}
		for i, a := range p.Argv {
			if a == "" {
				return fmt.Errorf("argv[%d] ist leer", i)
			}
		}
	}
	if p.TimeoutSec < 0 {
		return fmt.Errorf("timeout_sec ist negativ: %d", p.TimeoutSec)
	}
	if p.GraceSec < 0 {
		return fmt.Errorf("grace_sec ist negativ: %d", p.GraceSec)
	}
	for i, e := range p.Env {
		if e == "" {
			return fmt.Errorf("env[%d] ist leer", i)
		}
	}
	for i, a := range p.Args {
		if a == "" {
			return fmt.Errorf("args[%d] ist leer", i)
		}
	}
	return nil
}

// resolveDir expandiert Tilde und validiert gegen die Roots. Leeres
// working_dir bedeutet Daemon-Home (run.Home). Der Fehler nennt den
// konkreten Pfad.
func resolveDir(p payload, run registry.RunCtx) (string, error) {
	dir := p.WorkingDir
	if dir == "" {
		return run.Home, nil
	}
	dir = paths.ExpandTilde(dir, run.Home)
	if err := paths.ValidateAgainstRoots(dir, run.AllowedRoots); err != nil {
		return "", fmt.Errorf("working_dir %q abgelehnt: %w", p.WorkingDir, err)
	}
	return dir, nil
}

// runAndClean ist die gemeinsame Pipeline: ULID, ExecSpec bauen,
// starten, warten, Cleanup-Status einsammeln, Result bilden.
func runAndClean(p payload, dir string, argv []string, run registry.RunCtx) (*registry.Result, error) {
	if run.Sup == nil {
		return nil, fmt.Errorf("kein supervisor.Backend im RunCtx gesetzt")
	}
	// Effektiver Timeout (I-2): das Payload gewinnt; 0 (nicht gesetzt)
	// faellt auf run.DefaultTimeoutSec zurueck — ohne das heisst 0 in
	// beiden Backends "fuer immer blockieren" (Haenger-Falle). Die
	// Supervisor-Semantik bleibt unveraendert (0 = forever fuer direkte
	// Aufrufer); die caps-Schicht schliesst die Falle, der Worker fuellt
	// DefaultTimeoutSec aus der Config.
	timeoutSec := p.TimeoutSec
	timeoutDefault := false
	if timeoutSec == 0 && run.DefaultTimeoutSec > 0 {
		timeoutSec = run.DefaultTimeoutSec
		timeoutDefault = true
	}
	execID := ulid.New()
	logPath := filepath.Join(run.LogDir, execID+".log")
	spec := supervisor.ExecSpec{
		Argv:       argv,
		Dir:        dir,
		Env:        p.Env,
		TimeoutSec: timeoutSec,
		GraceSec:   p.GraceSec,
		LogPath:    logPath,
	}
	h, err := run.Sup.Start(execID, spec)
	if err != nil {
		return nil, fmt.Errorf("Start %q fehlgeschlagen: %w", strings.Join(argv, " "), err)
	}
	code, err := run.Sup.Wait(h)
	if err != nil {
		return nil, fmt.Errorf("Wait fuer %q fehlgeschlagen: %w", execID, err)
	}
	res := &registry.Result{
		ExitCode: code,
		Cleanup:  run.Sup.Cleanup(h),
		LogPath:  logPath,
	}
	switch {
	case code == 0:
		res.Status = "done"
		res.Detail = "Exit-Code 0"
	case code == 137 && timeoutSec > 0:
		// Das Backend meldet Timeout-Kills als 137 (128+SIGKILL).
		// Vertragsfix 27.12. (Fehlerprotokoll 26.12.): Status ist
		// "timeout", nicht "failed" — der Worker fuehrt es als eigenen
		// terminalen Zustand, Outbox und Journal bleiben unterscheidbar
		// von einem echten Programm-Exit (README: done/failed/timeout/
		// cancelled/interrupted). Cancel hat im Worker Vorrang vor
		// dieser Deutung (live.cancelled), ein Cancel-Kill endet also
		// cancelled, nicht timeout.
		res.Status = "timeout"
		res.Detail = fmt.Sprintf("Timeout nach %ds: Prozess per SIGKILL beendet (Exit 137)", timeoutSec)
	default:
		res.Status = "failed"
		res.Detail = fmt.Sprintf("Exit-Code %d", code)
	}
	if timeoutDefault {
		// Laute Sichtbarmachung: der Timeout kam aus dem Default, nicht
		// aus dem Payload.
		res.Detail += fmt.Sprintf(" timeout_default=%ds", timeoutSec)
	}
	return res, nil
}
