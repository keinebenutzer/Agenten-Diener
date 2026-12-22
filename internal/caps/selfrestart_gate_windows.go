//go:build windows

package caps

// SelfRestartExitCode: auf Windows muss der Exit != 0 sein, damit
// RestartOnFailure der Aufgabe greift (Spec 2). 3 ist unsere Marke —
// kein Kollaps mit einem reguLaeren Job-Exit-Code verwechselbar, weil
// der Daemon-Prozess keine Job-Codes exitet.
const SelfRestartExitCode = 3

// supervisorGate: Windows nimmt den Marker aus der Aufgaben-Aktion
// (Regel neutral in updatestage_rules.go, dort getestet).
func supervisorGate() error {
	return supervisorGateWindows(gateGetenv)
}
