//go:build linux

package caps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/registry"
)

// mitGate setzt die Gate-Variablen auf einen Fake-/proc/1-Pfad und eine
// Fake-Umgebung und raeumt danach hinter sich auf.
func mitGate(t *testing.T, commDatei string, env map[string]string) {
	t.Helper()
	altComm, altEnv := gateProcOneComm, gateGetenv
	gateProcOneComm = commDatei
	gateGetenv = func(key string) string { return env[key] }
	t.Cleanup(func() { gateProcOneComm, gateGetenv = altComm, altEnv })
}

// schreibeComm legt eine Fake-/proc/1/comm-Datei an.
func schreibeComm(t *testing.T, inhalt string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "comm")
	if err := os.WriteFile(p, []byte(inhalt), 0o644); err != nil {
		t.Fatalf("comm schreiben: %v", err)
	}
	return p
}

// TestSelfRestartPayloadGrenzen: drain_sec 0 und 301 werden LAUT an der
// Payload-Pruefung abgelehnt; 1, 300 und nicht-gesetzt (Default 30)
// gehen durch; unbekannte Felder sind ein Fehler.
func TestSelfRestartPayloadGrenzen(t *testing.T) {
	cap := SelfRestart()
	faelle := []struct {
		name    string
		payload string
		sollErr string
	}{
		{"leer_ok", `{}`, ""},
		{"nur_reason_ok", `{"reason":"update"}`, ""},
		{"drain_1_ok", `{"drain_sec":1}`, ""},
		{"drain_300_ok", `{"drain_sec":300}`, ""},
		{"drain_0_laut", `{"drain_sec":0}`, "drain_sec=0 abgelehnt"},
		{"drain_301_laut", `{"drain_sec":301}`, "drain_sec=301 abgelehnt"},
		{"drain_negativ_laut", `{"drain_sec":-5}`, "abgelehnt"},
		{"unbekanntes_feld", `{"quark":1}`, "payload ungueltig"},
	}
	for _, f := range faelle {
		t.Run(f.name, func(t *testing.T) {
			err := cap.Validate(json.RawMessage(f.payload))
			if f.sollErr == "" {
				if err != nil {
					t.Errorf("Validate(%s): unerwarteter Fehler %v", f.payload, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), f.sollErr) {
				t.Errorf("Validate(%s) = %v, soll %q enthalten", f.payload, err, f.sollErr)
			}
		})
	}
}

// TestSelfRestartGateTabelle: Gate VOR Annahme — kein systemd / keine
// Unit-Umgebung ist jeweils ein lauter Fehler mit dem Hinweis auf
// setup --install; beides zusammen geht durch.
func TestSelfRestartGateTabelle(t *testing.T) {
	faelle := []struct {
		name    string
		comm    string // "" = Datei fehlt
		env     map[string]string
		sollErr string
	}{
		{"comm_fehlt", "", nil, "nicht lesbar"},
		{"kein_systemd", "init\n", nil, "PID 1 ist \"init\""},
		{"systemd_ohne_unit_env", "systemd\n", nil, "laeuft nicht als systemd-Unit"},
		{"systemd_mit_invocation", "systemd\n", map[string]string{"INVOCATION_ID": "abc"}, ""},
		{"systemd_mit_notify", "systemd\n", map[string]string{"NOTIFY_SOCKET": "/run/x"}, ""},
		{"systemd_ohne_comm_newline", "systemd", map[string]string{"INVOCATION_ID": "abc"}, ""},
	}
	for _, f := range faelle {
		t.Run(f.name, func(t *testing.T) {
			pfad := schreibeComm(t, f.comm)
			if f.comm == "" {
				pfad = filepath.Join(t.TempDir(), "gibts-nicht")
			}
			mitGate(t, pfad, f.env)
			err := supervisorGate()
			if f.sollErr == "" {
				if err != nil {
					t.Errorf("Gate: unerwarteter Fehler %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Gate: erwarteten Fehler %q, bekam keinen", f.sollErr)
			}
			if !strings.Contains(err.Error(), f.sollErr) {
				t.Errorf("Gate-Fehler = %q, soll %q enthalten", err, f.sollErr)
			}
			if !strings.Contains(err.Error(), "setup --install") {
				t.Errorf("Gate-Fehler = %q — soll auf setup --install hinweisen", err)
			}
		})
	}
}

// TestSelfRestartHandleOhneVerdrahtung: RunCtx.SelfRestart nil und
// leere JobID sind jeweils laute Fehler, kein stiller Durchlauf.
func TestSelfRestartHandleOhneVerdrahtung(t *testing.T) {
	mitGate(t, schreibeComm(t, "systemd\n"), map[string]string{"INVOCATION_ID": "abc"})
	run := registry.RunCtx{}
	if _, err := SelfRestart().Handle(json.RawMessage(`{"reason":"x"}`), run); err == nil || !strings.Contains(err.Error(), "nicht verdrahtet") {
		t.Errorf("ohne Verdrahtung: %v, soll laut abbrechen", err)
	}
	run.SelfRestart = func(string, string, int) (int, string, error) { return 0, "", nil }
	if _, err := SelfRestart().Handle(json.RawMessage(`{}`), run); err == nil || !strings.Contains(err.Error(), "JobID") {
		t.Errorf("ohne JobID: %v, soll laut abbrechen", err)
	}
}

// TestSelfRestartHandleHappy: Gate gruen, Hook liefert drained=2 —
// Detail nennt reason, drain_sec und drained; Status done.
func TestSelfRestartHandleHappy(t *testing.T) {
	mitGate(t, schreibeComm(t, "systemd\n"), map[string]string{"NOTIFY_SOCKET": "/run/x"})
	gotJobID := ""
	run := registry.RunCtx{JobID: "j-rs"}
	run.SelfRestart = func(jobID, reason string, drainSec int) (int, string, error) {
		gotJobID = jobID
		return 2, "", nil
	}
	res, err := SelfRestart().Handle(json.RawMessage(`{"reason":"update","drain_sec":7}`), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Status != "done" || res.ExitCode != 0 {
		t.Errorf("Result = %+v, wollen done/0", res)
	}
	if gotJobID != "j-rs" {
		t.Errorf("Hook bekam jobID %q, wollen j-rs", gotJobID)
	}
	for _, want := range []string{`"reason":"update"`, `"drain_sec":7`, `"drained":2`} {
		if !strings.Contains(res.Detail, want) {
			t.Errorf("Detail = %q, soll %q enthalten", res.Detail, want)
		}
	}
}

// TestSelfRestartHandleHookFehler: ein Fehler des Hooks (z. B. Drain
// nicht moeglich) bricht den Job laut ab.
func TestSelfRestartHandleHookFehler(t *testing.T) {
	mitGate(t, schreibeComm(t, "systemd\n"), map[string]string{"INVOCATION_ID": "abc"})
	run := registry.RunCtx{JobID: "j-rs"}
	run.SelfRestart = func(string, string, int) (int, string, error) { return 0, "", os.ErrPermission }
	if _, err := SelfRestart().Handle(json.RawMessage(`{}`), run); err == nil {
		t.Error("Hook-Fehler muss laut durchreichen")
	}
}

// TestSupervisorGateWindowsMarker: auf Windows ist der Marker
// DIENER_SUPERVISED=1 aus der Aufgaben-Aktion das Gate — ohne ihn ist
// self_restart ein Selbstmord ohne Rueckholung und muss laut abgelehnt
// werden. Die Regel ist neutral aufrufbar (getenv als Parameter).
func TestSupervisorGateWindowsMarker(t *testing.T) {
	env := map[string]string{}
	if err := supervisorGateWindows(func(k string) string { return env[k] }); err == nil {
		t.Error("ohne DIENER_SUPERVISED muss das Gate laut ablehnen")
	} else if !strings.Contains(err.Error(), "DIENER_SUPERVISED") {
		t.Errorf("Fehler muss den Marker nennen, kam: %v", err)
	}
	env["DIENER_SUPERVISED"] = "1"
	if err := supervisorGateWindows(func(k string) string { return env[k] }); err != nil {
		t.Errorf("mit DIENER_SUPERVISED=1 muss das Gate durchlassen, kam: %v", err)
	}
	env["DIENER_SUPERVISED"] = "0"
	if err := supervisorGateWindows(func(k string) string { return env[k] }); err == nil {
		t.Error("DIENER_SUPERVISED=0 ist kein Supervisor-Marker")
	}
}

// TestSelfRestartExitCodeLinux: auf Linux exitet self_restart mit 0
// (systemd Restart=always greift bei jedem Exit); der Windows-Wert 3
// steht in der windows-Datei (RestartOnFailure braucht Exit != 0).
func TestSelfRestartExitCodeLinux(t *testing.T) {
	if SelfRestartExitCode != 0 {
		t.Errorf("linux SelfRestartExitCode = %d, erwartet 0", SelfRestartExitCode)
	}
}
