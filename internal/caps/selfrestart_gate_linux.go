//go:build linux

package caps

import (
	"fmt"
	"os"
	"strings"
)

// SelfRestartExitCode: auf Linux exitet self_restart mit 0 — systemd
// Restart=always greift bei jedem Exit-Code.
const SelfRestartExitCode = 0

// gateProcOneComm ist der Pfad zu /proc/1/comm; Package-Variable, damit
// die Gate-Tabelle im Test einen Fake-Pfad setzen kann.
var gateProcOneComm = "/proc/1/comm"

// supervisorGate ist das Linux-Gate VOR Annahme: /proc/1/comm muss
// "systemd" sein UND der Daemon muss als systemd-Unit laufen
// (INVOCATION_ID oder NOTIFY_SOCKET in seiner eigenen Umgebung). Sonst
// lauter Fehler mit Hinweis auf setup --install — ein self_restart ohne
// Supervisor waere ein Selbstmord ohne Rueckholung.
func supervisorGate() error {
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
