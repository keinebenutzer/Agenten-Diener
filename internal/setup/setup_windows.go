//go:build windows

package setup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"agenten-diener/internal/config"
	"agenten-diener/internal/supervisor"
)

// fileSHA ist der SHA-256-Hex einer Datei — der Beweis nach dem Kopieren.
func fileSHA(pfad string) (string, error) {
	f, err := os.Open(pfad)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// runLoudCapture fuehrt einen Befehl aus und liefert seine stdout
// (stderr laeuft durch). Fuer Schritte, deren Ausgabe dem Nutzer
// gezeigt werden muss (Daemon-Stop-Quittung).
func runLoudCapture(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	return out.String(), err
}

// queryTask und showFirewallRule sind die Abfragehaken der Pruefung —
// Package-Variablen, damit Tests sie vortaeuschen koennen.
var queryTask = func() error {
	return runLoud("schtasks", "/Query", "/TN", TaskName)
}
var showFirewallRule = func() error {
	return runLoud("netsh", "advfirewall", "firewall", "show", "rule", "name="+TaskName)
}

// RunChecks: Windows-Pruefpunkte. tmux/systemd gibt es hier nicht —
// dafuer Aufgabe und Firewall.
func RunChecks(cfg *config.Config, selfExe string) []Check {
	checks := make([]Check, 0)
	checks = append(checks, checkBackendWindows(selfExe))
	checks = append(checks, CheckPort(cfg.Port))
	checks = append(checks, checkTask())
	checks = append(checks, checkFirewall())
	checks = append(checks, CheckDirs(cfg.Home)...)
	checks = append(checks, CheckRoots(cfg.AllowedRoots)...)
	checks = append(checks, checkTLSWindows(cfg))
	return checks
}

// checkBackendWindows: Job Objects gibt es auf jedem Windows — der
// Grundtext traegt die verified-Grenze.
func checkBackendWindows(selfExe string) Check {
	b := supervisor.NewJobObject()
	ok, reason := b.Available()
	if ok {
		return Check{Name: "backend", Status: "ok", Detail: reason}
	}
	return Check{Name: "backend", Status: "fehlt", Detail: reason}
}

// checkTask: die Zeitplan-Aufgabe ist der Supervisor — fehlt sie, ist
// self_restart wertlos (das Gate lehnt ohne Marker).
func checkTask() Check {
	if err := queryTask(); err != nil {
		return Check{Name: "aufgabe", Status: "fehlt",
			Detail: "Zeitplan-Aufgabe " + TaskName + " nicht gefunden",
			FixCmd: "diener setup --install"}
	}
	return Check{Name: "aufgabe", Status: "ok", Detail: "Aufgabe " + TaskName + " registriert (ONLOGON, RestartOnFailure PT1M)"}
}

// checkFirewall: ohne Regel hoert kein anderer Rechner den Port. Die
// Regel selbst zu setzen braucht Admin — das uebernimmt der
// setup.exe-Installer, die Pruefung meldet nur laut.
func checkFirewall() Check {
	if err := showFirewallRule(); err != nil {
		return Check{Name: "firewall", Status: "fehlt",
			Detail: "Firewall-Regel " + TaskName + " fehlt — der Port ist von anderen Rechnern nicht erreichbar",
			FixCmd: "netsh advfirewall firewall add rule name=" + TaskName + " dir=in action=allow protocol=TCP localport=8471"}
	}
	return Check{Name: "firewall", Status: "ok", Detail: "Firewall-Regel " + TaskName + " vorhanden"}
}

// checkTLSWindows: TLS ist ein optionales Linux-Addon — traegt die
// Config auf Windows ein tls-Feld, ist das ein Fehler, kein stilles
// Ignorieren (keine versteckte Kette in irgendeine Richtung).
func checkTLSWindows(cfg *config.Config) Check {
	if cfg.TLS != nil {
		return Check{Name: "tls", Status: "fehlt",
			Detail: "tls-Feld in der Config — TLS ist auf Windows nicht vorgesehen: tls-Feld entfernen und neu starten",
			FixCmd: "Editor: " + "config.json" + " — tls-Feld loeschen"}
	}
	return Check{Name: "tls", Status: "ok", Detail: "HTTP (auf Windows die einzige Variante)"}
}

// Install richtet auf Windows ein: Verzeichnisse, Config-Skelett,
// Binary in <home>\.agenten-diener\agenten-diener.exe und die
// Zeitplan-Aufgabe (ONLOGON + RestartOnFailure). Die Aufgabe laeuft
// Limited — ihre Anlage braucht keine Admin-Rechte, die Firewall-Regel
// (setup.exe) schon. Starten ist ein eigener, expliziter Schritt.
func Install(cfg *config.Config, selfExe, cfgPath string, opts InstallOpts) int {
	base := filepath.Join(cfg.Home, ".agenten-diener")
	_, out, errW := opts.in(), opts.out(), opts.err()
	failed := false

	// 1) Verzeichnisse.
	for _, dir := range []string{base, filepath.Join(base, "scripts"), filepath.Join(base, "logs")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Verzeichnis %s: %v\n", dir, err)
			failed = true
			continue
		}
		fmt.Fprintf(out, "install: Verzeichnis bereit: %s\n", dir)
	}

	// 2) Config-Skelett — bestehende Config wird niemals ueberschrieben.
	wrote, err := WriteConfigSkeleton(cfgPath)
	if err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER Config: %v\n", err)
		failed = true
	} else if wrote {
		fmt.Fprintf(out, "install: Config-Skelett geschrieben: %s\n", cfgPath)
	} else {
		fmt.Fprintf(out, "install: Config existiert bereits — NICHT veraendert: %s\n", cfgPath)
	}

	// 2b) TLS: auf Windows nicht vorgesehen — tls-Feld ist ein Fehler.
	if cfg.TLS != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER: die Config traegt ein tls-Feld — TLS ist auf Windows nicht vorgesehen. Feld entfernen und erneut installieren.\n")
		failed = true
	} else {
		fmt.Fprintln(out, "install: TLS: aus (auf Windows die einzige Variante — HTTP)")
	}

	// 3) Binary nach <home>\.agenten-diener\agenten-diener.exe.
	// Windows sperrt laufende exe: beim Update haelt der laufende
	// Daemon seine eigene Datei. Der Installer beendet deshalb zuerst
	// die eigene Aufgabe und killt nur Prozesse, die exakt aus
	// targetBin laufen (pfadgefiltert, nicht nach Name) — dann Kopie.
	// Alles andere bleibt unangetastet; jeder Schritt meldet sich.
	targetBin := filepath.Join(base, "agenten-diener.exe")
	if selfExe != "" && selfExe != targetBin {
		// Reihenfolge ist zwingend: ZUERST die Aufgabe deaktivieren,
		// sonst startet RestartOnFailure PT1M den Daemon zwischen Kill
		// und Kopie wieder und die Kopie läuft in die Dateisperre
		// (Realbefund Sandbox+wintest 22.12.: 'INSTALL-FEHLER Binary:
		// ... von einem anderen Prozess verwendet'). Schritt 4
		// registriert die Aufgabe mit /Create /F neu — aktiv.
		if _, err := runLoudCapture("schtasks", "/Change", "/TN", TaskName, "/DISABLE"); err != nil {
			fmt.Fprintf(out, "install: Aufgabe nicht deaktivierbar (existiert evtl. noch nicht): %v\n", err)
		}
		if _, err := runLoudCapture("schtasks", "/End", "/TN", TaskName); err != nil {
			fmt.Fprintf(out, "install: Aufgabe nicht beendet (existiert evtl. noch nicht): %v\n", err)
		}
		// Kill ueber CIM (Win32_Process): ExecutablePath ist auch fuer
		// Prozesse lesbar, deren .Path Get-Process verweigert
		// (Sitzungs-/Elevationsgrenzen) — der alte Get-Process-Filter
		// uebersah den Daemon dann still (Realbefund .51+Sandbox:
		// 'Binary kopiert' gemeldet, alte Datei blieb liegen).
		killPS := `$p = Get-CimInstance Win32_Process -Filter "Name='agenten-diener.exe'" | Where-Object { $_.ExecutablePath -eq '` + targetBin + `' }; if ($p) { $ids = ($p | ForEach-Object { $_.ProcessId }) -join ','; $p | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }; Write-Output ("install: laufender Daemon an ` + targetBin + ` beendet (PID " + $ids + ")") }`
		if killOut, err := runLoudCapture("powershell", "-NoProfile", "-NonInteractive", "-Command", killPS); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Daemon-Stop: %v\n", err)
			failed = true
		} else if strings.TrimSpace(killOut) != "" {
			fmt.Fprintln(out, strings.TrimSpace(killOut))
		}
		// Rezept vom Betreiber (22.12., nach zwei stillen Alt-Binaeren):
		// stoppen, LOESCHEN, neu schreiben, Hash beweisen. Ein WriteFile
		// auf die laufende exe konnte als Erfolg durchgehen, waehrend
		// die alte Datei liegenblieb — die Loeschung kann eine sperrende
		// Datei nicht mehr uebersehen, und der Hashvergleich am Ende
		// macht jeden stillen Fehler laut.
		if err := os.Remove(targetBin); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(errW, "INSTALL-FEHLER: alte Binary nicht loeschbar (laeuft der Daemon noch?): %v\n", err)
			failed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(out, "install: alte Binary geloescht: %s\n", targetBin)
		}
		if err := copyExecutable(selfExe, targetBin); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Binary: %v\n", err)
			failed = true
		} else if src, err := fileSHA(selfExe); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Hash von %s: %v\n", selfExe, err)
			failed = true
		} else if dst, err := fileSHA(targetBin); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Hash von %s: %v\n", targetBin, err)
			failed = true
		} else if src != dst {
			fmt.Fprintf(errW, "INSTALL-FEHLER Binary nach Kopie nicht identisch (%s != %s)\n", src, dst)
			failed = true
		} else {
			fmt.Fprintf(out, "install: Binary kopiert und bestaetigt (sha256 %s): %s -> %s\n", src, selfExe, targetBin)
		}
	}
	if _, err := os.Stat(targetBin); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER Binary %s fehlt: %v\n", targetBin, err)
		failed = true
	}

	// 4) Zeitplan-Aufgabe: XML nach Temp (UTF-16LE mit BOM, wie
	// schtasks es erwartet), dann /Create /F.
	xmlPath := filepath.Join(os.TempDir(), TaskName+"-task.xml")
	body := RenderTaskXML(targetBin, cfg.Home, base)
	doc := "\ufeff<?xml version=\"1.0\" encoding=\"UTF-16\"?>\r\n" + body
	if err := os.WriteFile(xmlPath, encodeUTF16LE(doc), 0o600); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER Task-XML %s: %v\n", xmlPath, err)
		failed = true
	} else {
		if err := runLoud("schtasks", "/Create", "/TN", TaskName, "/XML", xmlPath, "/F"); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Aufgabe anlegen: %v\n", err)
			failed = true
		} else {
			fmt.Fprintf(out, "install: Aufgabe %q registriert (ONLOGON, RestartOnFailure PT1M)\n", TaskName)
		}
		_ = os.Remove(xmlPath)
	}

	if failed {
		fmt.Fprintln(errW, "setup: INSTALLATION UNVOLLSTAENDIG — siehe INSTALL-FEHLER oben; die Pruefung zeigt den Stand: diener setup --check")
		return 1
	}
	fmt.Fprintln(out, "setup: Installation abgeschlossen. Der Daemon wurde NICHT gestartet — Start (explizit): schtasks /Run /TN "+TaskName+" (oder Abmelden/Anmelden).")
	return 0
}

// encodeUTF16LE wandelt in UTF-16 little-endian Bytes (der BOM steht
// bereits im String).
func encodeUTF16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	b := make([]byte, 0, len(units)*2)
	for _, u := range units {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}
