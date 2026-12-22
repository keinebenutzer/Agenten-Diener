package main

import "testing"

// Die argv-Konstrukteure sind die Vertragszeilen des Installers:
// jeder Test schreibt die exakte Argumentliste fest.

func TestSetupInstallArgs(t *testing.T) {
	got := setupInstallArgs(`C:\Users\x\AppData\Local\agenten-diener\agenten-diener.exe`)
	want := []string{`C:\Users\x\AppData\Local\agenten-diener\agenten-diener.exe`, "setup", "--install"}
	eq(t, got, want)
}

func TestSchtasksArgs(t *testing.T) {
	eq(t, schtasksRunArgs(), []string{"schtasks", "/Run", "/TN", "agenten-diener"})
	eq(t, schtasksEndArgs(), []string{"schtasks", "/End", "/TN", "agenten-diener"})
	eq(t, schtasksDeleteArgs(), []string{"schtasks", "/Delete", "/TN", "agenten-diener", "/F"})
	eq(t, nssmStartArgs("nssm"), []string{"nssm", "start", "agenten-diener"})
	eq(t, nssmStopArgs("nssm"), []string{"nssm", "stop", "agenten-diener"})
	eq(t, nssmRemoveArgs("nssm"), []string{"nssm", "remove", "agenten-diener", "confirm"})
}

func TestAddAgentArgs(t *testing.T) {
	got := addAgentArgs(`C:\a\diener.exe`, `C:\a\diener.db`, `C:\a\token`, "rechner-i")
	want := []string{`C:\a\diener.exe`, "admin", "add-agent",
		"--agent-id", "hermes", "--type", "agent", "--host", "rechner-i",
		"--token-file", `C:\a\token`, "-db", `C:\a\diener.db`}
	eq(t, got, want)
}

func TestFirewallArgs(t *testing.T) {
	eq(t, firewallAddArgs(8471), []string{"netsh", "advfirewall", "firewall", "add", "rule",
		"name=agenten-diener", "dir=in", "action=allow", "protocol=TCP", "localport=8471"})
	eq(t, firewallDeleteArgs(), []string{"netsh", "advfirewall", "firewall", "delete", "rule", "name=agenten-diener"})
}

func TestARPArgs(t *testing.T) {
	got := arpInstallArgs("Agenten-Diener", "0.9.9", `C:\x\setup.exe --uninstall`, `C:\x`)
	// Ein reg add pro Wert; alle unter dem ARP-Schluessel.
	if len(got) != 5 {
		t.Fatalf("fuenf reg-add-Aufrufe erwartet, kam %d: %v", len(got), got)
	}
	for _, argv := range got {
		if argv[0] != "reg" || argv[1] != "add" {
			t.Fatalf("reg add erwartet: %v", argv)
		}
		if argv[2] != `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\AgentenDiener` {
			t.Errorf("falscher Schluessel: %v", argv)
		}
	}
	joined := ""
	for _, argv := range got {
		for _, a := range argv {
			joined += a + " "
		}
	}
	for _, want := range []string{"/v DisplayName", "/v DisplayVersion", "/v UninstallString", "/v InstallLocation", "/v NoModify", "/f"} {
		if !contains(joined, want) {
			t.Errorf("ARP-Wert %s fehlt in: %s", want, joined)
		}
	}
	eq(t, arpDeleteArgs(), []string{"reg", "delete", `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\AgentenDiener`, "/f"})
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func contains(hay, needle string) bool {
	for i := 0; i+len(needle) <= len(hay); i++ {
		if hay[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
