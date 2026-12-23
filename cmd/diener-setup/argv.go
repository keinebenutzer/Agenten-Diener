package main

import "strconv"

// argv.go: reine Befehls-Konstrukteure — jede Zeile ist table-getestet.

const taskName = "agenten-diener"
const arpKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\AgentenDiener`

// setupInstallArgs: die Delegation an den Diener selbst — Verzeichnisse,
// Config-Skelett und Zeitplan-Aufgabe leben ausschliesslich in
// internal/setup (Builder-Check #3). Kein zweiter Task-XML-Pfad.
func setupInstallArgs(exePath string) []string {
	return []string{exePath, "setup", "--install"}
}

// tlsInitArgs: TLS-Variante — der Installer delegiert die TLS-Aktivierung
// an den Diener selbst (setup --tls-init), kein zweiter Zertifikatspfad.
func tlsInitArgs(exePath string) []string {
	return []string{exePath, "setup", "--tls-init"}
}

func schtasksRunArgs() []string {
	return []string{"schtasks", "/Run", "/TN", taskName}
}

// nssm*-Args: der NSSM-Dienst ist seit dem Betreiberentscheid 22.12. der
// Supervisor des Daemons (Boot-Autostart ohne Anmeldung, ueberwachter
// Neustart). Die schtasks-Zeilen bleiben fuer die Migration alter
// ONLOGON-Installationen in Betrieb/Entfernung.
func nssmStartArgs(nssm string) []string  { return []string{nssm, "start", taskName} }
func nssmStopArgs(nssm string) []string   { return []string{nssm, "stop", taskName} }
func nssmRemoveArgs(nssm string) []string { return []string{nssm, "remove", taskName, "confirm"} }

func schtasksEndArgs() []string {
	return []string{"schtasks", "/End", "/TN", taskName}
}

func schtasksDeleteArgs() []string {
	return []string{"schtasks", "/Delete", "/TN", taskName, "/F"}
}

// addAgentArgs: exakte Flags aus cmd/diener/main.go (add-agent). Die
// agents-Zeile entsteht nur hierdurch — ohne sie kennt der Daemon
// keinen Token-Hash und jeder Auftrag scheitert an der Auth.
func addAgentArgs(exePath, dbPath, tokenPath, host string) []string {
	return []string{exePath, "admin", "add-agent",
		"--agent-id", "hermes", "--type", "agent", "--host", host,
		"--token-file", tokenPath, "-db", dbPath}
}

func firewallAddArgs(port int) []string {
	return []string{"netsh", "advfirewall", "firewall", "add", "rule",
		"name=" + taskName, "dir=in", "action=allow", "protocol=TCP",
		"localport=" + strconv.Itoa(port)}
}

func firewallDeleteArgs() []string {
	return []string{"netsh", "advfirewall", "firewall", "delete", "rule", "name=" + taskName}
}

// arpInstallArgs: Eintrag in der Windows-Programmliste (fuenf Werte,
// einer pro reg-add — kein Getrickse mit Mehrfachwerten).
func arpInstallArgs(displayName, version, uninstallCmd, installLocation string) [][]string {
	mk := func(valueName, typ, data string) []string {
		return []string{"reg", "add", arpKey, "/v", valueName, "/t", typ, "/d", data, "/f"}
	}
	return [][]string{
		mk("DisplayName", "REG_SZ", displayName),
		mk("DisplayVersion", "REG_SZ", version),
		mk("UninstallString", "REG_SZ", uninstallCmd),
		mk("InstallLocation", "REG_SZ", installLocation),
		mk("NoModify", "REG_DWORD", "1"),
	}
}

func arpDeleteArgs() []string {
	return []string{"reg", "delete", arpKey, "/f"}
}
