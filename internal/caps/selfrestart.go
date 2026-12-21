package caps

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"agenten-diener/internal/registry"
)

// self_restart (Task 18): der Diener beendet sich SELBST, der Supervisor
// (systemd Restart=always) holt ihn zurueck. Niemals systemctl restart
// als Job — ein Kind im eigenen cgroup-Baum wuerde das Ergebnis
// ersticken. Der Handler prueft das Supervisor-Gate, fordert beim Worker
// den geordneten Neustart an (Pause + Drain) und kehrt erst zurueck,
// wenn das Drain-Fenster um ist: sein eigenes Ergebnis (status done,
// Detail mit reason und drained) landet danach als ERSTES in der
// Outbox. Den echten Exit (os.Exit(0)) loest der vom main verdrahtete
// Shutdown-Hook aus — nie der Handler selbst.

// gateProcOneComm ist der Pfad zu /proc/1/comm; Package-Variable, damit
// die Gate-Tabelle im Test einen Fake-Pfad setzen kann.
var gateProcOneComm = "/proc/1/comm"

// gateGetenv liest die Prozessumgebung des Daemons; Package-Variable,
// damit die Gate-Tabelle im Test die Umgebung vortaeuschen kann.
var gateGetenv = os.Getenv

// selfRestartPayload ist die Payload von self_restart: beides optional.
// drain_sec ist ein Zeiger, weil 0 und "nicht gesetzt" verschiedene
// Dinge sind — 0 ist ein lauter Fehler, nicht gesetzt heisst Default 30.
type selfRestartPayload struct {
	Reason   string `json:"reason"`
	DrainSec *int   `json:"drain_sec"`
}

// parseSelfRestartPayload dekodiert strikt: unbekannte Felder sind ein
// lauter Fehler, damit Tippfehler nicht still ignoriert werden.
func parseSelfRestartPayload(raw json.RawMessage) (selfRestartPayload, error) {
	var p selfRestartPayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// validateSelfRestartPayload prueft drain_sec: nil (Default 30) oder
// 1..300. 0 und 301 sind laute Ablehnungen an der Payload-Pruefung —
// nie ein stilles Klammern auf irgendeinen Wert.
func validateSelfRestartPayload(p selfRestartPayload) error {
	if p.DrainSec != nil {
		n := *p.DrainSec
		if n < 1 || n > 300 {
			return fmt.Errorf("drain_sec=%d abgelehnt — erlaubt ist 1..300 (Default 30, wenn nicht gesetzt)", n)
		}
	}
	return nil
}

// pruefeSupervisorGate ist das Supervisor-Gate VOR Annahme: /proc/1/comm
// muss "systemd" sein UND der Daemon muss als systemd-Unit laufen
// (INVOCATION_ID oder NOTIFY_SOCKET in seiner eigenen Umgebung). Sonst
// lauter Fehler mit Hinweis auf setup --install — ein self_restart ohne
// Supervisor waere ein Selbstmord ohne Rueckholung.
func pruefeSupervisorGate() error {
	data, err := os.ReadFile(gateProcOneComm)
	if err != nil {
		return fmt.Errorf("kein Supervisor, der mich zurueckholt — /proc/1/comm nicht lesbar (%v): setup --install richtet die systemd-Unit ein", err)
	}
	comm := strings.TrimSpace(string(data))
	if comm != "systemd" {
		return fmt.Errorf("kein Supervisor, der mich zurueckholt — PID 1 ist %q, nicht systemd: setup --install richtet die systemd-Unit ein", comm)
	}
	if gateGetenv("INVOCATION_ID") == "" && gateGetenv("NOTIFY_SOCKET") == "" {
		return fmt.Errorf("kein Supervisor, der mich zurueckholt — der Daemon laeuft nicht als systemd-Unit (weder INVOCATION_ID noch NOTIFY_SOCKET in der Umgebung): setup --install richtet die Unit ein")
	}
	return nil
}

// SelfRestart liefert die Faehigkeit "self_restart".
func SelfRestart() *registry.Capability {
	return &registry.Capability{
		Name:       "self_restart",
		SchemaJSON: `{"type":"object","name":"self_restart","description":"Beendet den Diener geordnet selbst; der Supervisor (systemd Restart=always) holt ihn zurueck. Neue Aufnahme stoppt, laufende Jobs werden drainiert, das eigene Ergebnis landet zuerst in der Outbox.","fields":{"reason":"optional; Grund fuer den Neustart (landet in Detail und Journal)","drain_sec":"optional; 1..300, Default 30; Sekunden zum Warten auf laufende Jobs"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parseSelfRestartPayload(raw)
			if err != nil {
				return err
			}
			return validateSelfRestartPayload(p)
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseSelfRestartPayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateSelfRestartPayload(p); err != nil {
				return nil, err
			}
			if err := pruefeSupervisorGate(); err != nil {
				return nil, err
			}
			if run.SelfRestart == nil {
				return nil, fmt.Errorf("self_restart ist nur ueber den Daemon-Worker verfuegbar (RunCtx.SelfRestart ist nicht verdrahtet)")
			}
			if run.JobID == "" {
				return nil, fmt.Errorf("self_restart braucht eine JobID im RunCtx — ohne sie kann das eigene Ergebnis nicht zugeordnet werden")
			}
			drainSec := 30
			if p.DrainSec != nil {
				drainSec = *p.DrainSec
			}
			// Blockiert bis zum Ende des Drain-Fensters (oder bis alle
			// anderen Jobs fertig sind). Danach schreibt der Worker das
			// EIGENE Ergebnis zuerst in die Outbox und feuert erst dann
			// den Exit-Hook.
			drained, note, err := run.SelfRestart(run.JobID, p.Reason, drainSec)
			if err != nil {
				return nil, fmt.Errorf("self_restart anfordern fehlgeschlagen: %w", err)
			}
			detail, err := json.Marshal(map[string]any{
				"reason":    p.Reason,
				"drain_sec": drainSec,
				"drained":   drained,
				"hinweis":   note,
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{
				ExitCode: 0,
				Status:   "done",
				Detail:   string(detail),
			}, nil
		},
	}
}
