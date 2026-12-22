package setup

import "path/filepath"

// service.go — NSSM-Dienst (Betreiberentscheid 22.12.202.: 'machen wir es
// doch als Dienst'). Die bisherige ONLOGON-Zeitplan-Aufgabe brauchte immer
// eine Anmeldesitzung und RestartOnFailure als Kruecke; NSSM fuehrt den
// Daemon als echten Windows-Dienst beim Boot, ueberwacht ihn und startet
// ihn bei Exit selbsttaetig neu (Event-Log statt eigener Task-Tricks).
// Voraussetzung: nssm.exe auf dem PATH (winget install NSSM.NSSM) — fehlt
// es, bricht der Installer laut ab und installiert es NICHT heimlich nach.

// TaskName ist der Name des Windows-Dienstes — identisch mit dem der
// alten Zeitplan-Aufgabe, damit Firewall-Regel, ARP-Eintrag und
// Migrationsloeschung denselben Namen tragen.
const TaskName = "agenten-diener"

// nssmInstallArgs: der Dienst fuehrt den Daemon mit --home aus — als
// LocalSystem waere das Home des Daemons C:\Windows\System32, die Config
// liegt aber im Profil des Maschinenbenutzers.
func nssmInstallArgs(nssm, exe, home string) []string {
	return []string{nssm, "install", TaskName, exe, "--home", home}
}

func nssmSetArgs(nssm, key string, values ...string) []string {
	return append([]string{nssm, "set", TaskName, key}, values...)
}

func nssmStartArgs(nssm string) []string  { return []string{nssm, "start", TaskName} }
func nssmStopArgs(nssm string) []string   { return []string{nssm, "stop", TaskName} }
func nssmRemoveArgs(nssm string) []string { return []string{nssm, "remove", TaskName, "confirm"} }

// nssmServiceSetupArgs: Install-Zeile plus alle Einstellungen, in einer
// Folge. Bedeutung:
//   - AppDirectory: relatives Logging/Scripts arbeiten im Datenordner.
//   - AppStdout/AppStderr + CreationDisposition 4 (append): NSSM haelt
//     die Konsole des Daemons in Logs — kein spurloser Crash (Realbefund
//     22.12.: ONLOGON-Crash ohne jede Ausgabe).
//   - AppEnvironmentExtra DIENER_SUPERVISED=1: self_restart-Gate — der
//     Daemon exitet bei self_restart mit 3 und NSSM holt ihn zurueck.
//   - Start SERVICE_AUTO_START: Boot ohne Anmeldung (der Kern des
//     Betreiberentscheids).
//   - AppExit Default Restart + AppRestartDelay 15 s: uberwachter
//     Neustart statt Task-Scheduler-RestartOnFailure.
func nssmServiceSetupArgs(nssm, exe, home, base string) [][]string {
	logs := filepath.Join(base, "logs")
	return [][]string{
		nssmInstallArgs(nssm, exe, home),
		nssmSetArgs(nssm, "AppDirectory", base),
		nssmSetArgs(nssm, "AppStdout", filepath.Join(logs, "service.log")),
		nssmSetArgs(nssm, "AppStderr", filepath.Join(logs, "service-error.log")),
		nssmSetArgs(nssm, "AppStdoutCreationDisposition", "4"),
		nssmSetArgs(nssm, "AppStderrCreationDisposition", "4"),
		nssmSetArgs(nssm, "AppEnvironmentExtra", "DIENER_SUPERVISED=1"),
		nssmSetArgs(nssm, "Start", "SERVICE_AUTO_START"),
		nssmSetArgs(nssm, "AppExit", "Default", "Restart"),
		nssmSetArgs(nssm, "AppRestartDelay", "15000"),
	}
}
