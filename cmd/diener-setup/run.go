package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// run.go: die Installer-Schritte. execCmd ist injizierbar, damit der
// ganze Ablauf auf Linux durchgetestet werden kann; in Produktion ist
// es exec.CombinedOutput (main.go).

const defaultPort = 8471

// nssmSHA256: Pin des eingebetteten NSSM 2.24.1 Win64
// (Fork fawno/nssm.cc, Release v2.24.1; Quelle + Lizenz:
// cmd/diener-setup/embed/SOURCE.md). Jeder Build prueft den Pin, ehe
// nssm auf eine Maschine geschrieben wird.
// servicePollDelay: Abstand der sc-query-Schleife im Test auf 1 ms
var servicePollDelay = time.Second

const nssmSHA256 = "725a5ede383ec4ba012c6810353c469a917d5a1fa04c8cf94efe95a0aafa7055"

// duplicateAgentMeldung ist die SQLite-Meldung, die add-agent bei
// bestehender agents-Zeile liefert (internal/store: UNIQUE-Index auf
// agent_id). Der Installer toleriert genau diesen Fehler — er macht
// den Update-Lauf selbstheilend, ohne je den Token zu andern.
const duplicateAgentMeldung = "UNIQUE constraint failed: agents.agent_id"

// Run fuehrt den Installer. Exit: 0 Erfolg, 1 Fehler, 2 usage.
func Run(args []string, in io.Reader, stdout, stderr io.Writer, execCmd func(name string, argv []string) (string, error)) int {
	fs := flag.NewFlagSet("diener-setup", flag.ContinueOnError)
	fs.SetOutput(stdout)
	uninstall := fs.Bool("uninstall", false, "Aufgabe, Firewall-Regel und Programmliste entfernen (Config und Token bleiben)")
	purge := fs.Bool("purge", false, "nur mit --uninstall: zusaetzlich Config- und Token-Verzeichnis loeschen (nach Rueckfrage)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	home, err := userHome()
	if err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Home-Verzeichnis nicht ermittelbar: %v\n", err)
		return 1
	}
	local := localAppData(home)

	if *uninstall {
		return uninstallAll(home, in, stdout, stderr, execCmd, *purge)
	}
	return install(home, local, stdout, stderr, execCmd)
}

func userHome() (string, error) {
	if h := os.Getenv("USERPROFILE"); h != "" {
		return h, nil
	}
	return os.UserHomeDir()
}

func localAppData(home string) string {
	if l := os.Getenv("LOCALAPPDATA"); l != "" {
		return l
	}
	return filepath.Join(home, "AppData", "Local")
}

// install: Reihenfolge ist Vertrag (run_test.go):
// Identitaet -> sha -> /End -> Binary -> setup --install -> add-agent
// -> Firewall (delete+add) -> ARP -> /Run.
func install(home, local string, stdout, stderr io.Writer, execCmd func(string, []string) (string, error)) int {
	// 0) Integritaet des Embeds VOR jedem Schreibschritt.
	if embeddedSHA == "" {
		fmt.Fprintln(stderr, "SETUP-FEHLER: dieser Build traegt keine embeddedSHA — nicht installationsfertig (scripts/build_windows.sh verwenden)")
		return 1
	}
	sum := sha256.Sum256(embeddedBinary)
	if hex.EncodeToString(sum[:]) != embeddedSHA {
		fmt.Fprintf(stderr, "SETUP-FEHLER: eingebettetes Binary passt nicht zur eingebetteten SHA — beschadigter Build\n")
		return 1
	}

	// 1) Identitaetspruefung (Builder-Check #5): elevierter Nutzer muss
	// der angemeldete Konsolennutzer sein — sonst installiert der
	// Installer ins Admin-Profil und die ONLOGON-Aufgabe laeuft fuer
	// den falschen Nutzer.
	ownerOut, err := execCmd("whoami", nil)
	if err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER whoami: %v\n", err)
		return 1
	}
	elev := strings.TrimSpace(firstField(strings.TrimSpace(ownerOut)))
	// Drei unabhaengige Sonden nach dem interaktiven Desktop-Nutzer:
	// query user faellt in Session 0 und auf Systemen ohne Session-Dienst
	// aus; der WMI-Konsolenbesitzer bleibt leer, wenn die physische
	// Konsole abgemeldet ist (RDP-Betrieb); der explorer.exe-Besitzer
	// existiert nur in einer echten Desktop-Sitzung. Die erste Sonde mit
	// Ergebnis entscheidet. Bleiben alle leer, nennt der Abbruch JEDE
	// Sonde mit Fehler und Rohausgabe — ein Erklaerungs-Exit-1 ist ein
	// Error-Handling-Verstoss (Realbefund .51, 22.12.).
	probes := []struct {
		name  string
		argv  []string
		parse func(string) string
	}{
		{"query user", []string{"query", "user"}, consoleOwner},
		{"WMI explorer.exe", []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", explorerOwnerPS}, firstField},
		{"WMI Win32_ComputerSystem", []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", "(Get-CimInstance Win32_ComputerSystem).UserName"}, firstField},
	}
	sess := ""
	var probeLog strings.Builder
	for _, p := range probes {
		out, err := execCmd(p.argv[0], p.argv[1:])
		user := strings.TrimSpace(p.parse(strings.TrimSpace(out)))
		fmt.Fprintf(&probeLog, "  Sonde %q: ", p.name)
		if err != nil {
			fmt.Fprintf(&probeLog, "Fehler: %v", err)
		} else if user == "" {
			fmt.Fprintf(&probeLog, "keine Antwort (Rohausgabe: %q)", firstLine(out))
		} else {
			fmt.Fprintf(&probeLog, "Treffer: %q", user)
		}
		probeLog.WriteString("\n")
		if user != "" {
			sess = user
			break
		}
	}
	if sess == "" {
		fmt.Fprintf(stderr, "SETUP-FEHLER: keine aktive Konsolensitzung erkennbar — Identitaet nicht pruefbar, Abbruch.\nSonden-Protokoll:\n%sTipp: Installer per Doppelklick in der angemeldeten Sitzung starten (nicht fern, nicht als Zeitplan-Lauf).\n", probeLog.String())
		return 1
	}
	if !strings.EqualFold(elev, sess) && !strings.EqualFold(shortName(elev), shortName(sess)) {
		fmt.Fprintf(stderr, "SETUP-FEHLER: elevierter Nutzer %q ist nicht der angemeldete Konsolennutzer %q — mit fremden Admin-Credentials installiert der Installer ins Admin-Profil. Bitte als angemeldeter Nutzer elevieren.\nSonden-Protokoll:\n%s", elev, sess, probeLog.String())
		return 1
	}

	// 2) Laufenden Supervisor beenden (best effort: fehlt er noch, gibt
	// es nichts zu beenden; ein echtes Lock zeigt spaeter der Rename).
	// sc stop funktioniert ohne jedes Zusatzwerkzeug; die alte
	// ONLOGON-Aufgabe migriert mit /End.
	if out, err := execCmd("sc", []string{"stop", taskName}); err == nil {
		fmt.Fprintln(stdout, "setup: Dienst stoppt...")
		_ = out
		for i := 0; i < 30; i++ {
			q, qerr := execCmd("sc", []string{"query", taskName})
			if qerr != nil || strings.Contains(q, "STOPPED") {
				break
			}
			time.Sleep(servicePollDelay)
		}
	} else {
		fmt.Fprintln(stdout, "setup: Dienst nicht gestoppt (existiert evtl. noch nicht) — fahre fort")
	}
	if _, err := execCmd(schtasksEndArgs()[0], schtasksEndArgs()[1:]); err != nil {
		fmt.Fprintln(stdout, "setup: alte Aufgabe nicht beendet (existiert evtl. nicht) — fahre fort")
	}

	// 2b) NSSM in den Datenordner schreiben (Dienstwrapper, Betreiber-
	// entscheid 22.12.). Beweiskette wie bei der Daemon-Binary.
	nssmPath, err := stageNssm(home, stdout, stderr)
	if err != nil {
		return 1
	}

	// 3) Binary: erst .new, dann Rename (Windows: laufende exe ist
	// gesperrt — der Fehler ist dann laut).
	targetDir := filepath.Join(local, taskName)
	target := filepath.Join(targetDir, taskName+".exe")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Verzeichnis %s: %v\n", targetDir, err)
		return 1
	}
	tmp := target + ".new"
	if err := os.WriteFile(tmp, embeddedBinary, 0o755); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Binary %s: %v\n", tmp, err)
		return 1
	}
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(stderr, "SETUP-FEHLER Binary %s nicht austauschbar (laeuft der Daemon noch?): %v\n", target, err)
		return 1
	}
	fmt.Fprintf(stdout, "setup: Binary bereit: %s\n", target)

	// 4) Delegation: Verzeichnisse, Config, Aufgabe (alles internal/setup).
	setupOut, err := execCmd(setupInstallArgs(target)[0], setupInstallArgs(target)[1:])
	if err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER setup --install: %v\n%s\n", err, setupOut)
		return 1
	}
	if setupOut != "" {
		fmt.Fprint(stdout, setupOut)
	}

	// 5) Token + agents-Zeile (Builder-Check #2): vorhandener Token
	// wird NIE ersetzt; add-agent laeuft trotzdem (selbstheilend bei
	// frischer DB), Duplicate gilt als Erfolg.
	tokenDir := filepath.Join(home, ".agenten-diener-token")
	tokenPath := filepath.Join(tokenDir, "hermes")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Token-Verzeichnis %s: %v\n", tokenDir, err)
		return 1
	}
	var token string
	newToken := false
	if data, err := os.ReadFile(tokenPath); err == nil {
		token = strings.TrimSpace(string(data))
		fmt.Fprintf(stdout, "setup: Token vorhanden (NICHT geaendert): %s\n", tokenPath)
	} else {
		t, err := newTokenValue()
		if err != nil {
			fmt.Fprintf(stderr, "SETUP-FEHLER Token erzeugen: %v\n", err)
			return 1
		}
		token = t
		newToken = true
		if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
			fmt.Fprintf(stderr, "SETUP-FEHLER Token-Datei %s: %v\n", tokenPath, err)
			return 1
		}
	}

	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "windows"
	}
	dbPath := filepath.Join(home, ".agenten-diener", "diener.db")
	addArgs := addAgentArgs(target, dbPath, tokenPath, host)
	out, err := execCmd(addArgs[0], addArgs[1:])
	if err != nil {
		if strings.Contains(out, duplicateAgentMeldung) {
			fmt.Fprintln(stdout, "setup: Agent 'hermes' bereits in der agents-Tabelle — Token unveraendert, weiter")
		} else {
			fmt.Fprintf(stderr, "SETUP-FEHLER add-agent: %v\n%s\n", err, out)
			return 1
		}
	}

	// 5b) TLS-Variante (ldflags main.tlsVariant): der Installer
	// aktiviert TLS ueber den Diener selbst — setup --tls-init schreibt
	// CA + Server-Zert und das tls-Feld in die Config, BEVOR der Dienst
	// in Schritt 8 zum ersten Start kommt. Die HTTP-Variante laeuft
	// ohne das Flag hier durch: Default bleibt HTTP, kein Mischbetrieb
	// in beide Richtungen.
	caPath := ""
	if tlsVariant != "" {
		tlsArgs := tlsInitArgs(target)
		tlsOut, err := execCmd(tlsArgs[0], tlsArgs[1:])
		if err != nil {
			fmt.Fprintf(stderr, "SETUP-FEHLER tls-init (TLS-Variante): %v\n%s\n", err, tlsOut)
			return 1
		}
		if tlsOut != "" {
			fmt.Fprint(stdout, tlsOut)
		}
		caPath = filepath.Join(home, ".agenten-diener", "tls", "ca.crt")
		fmt.Fprintf(stdout, "setup: TLS-Variante aktiv — der Daemon laeuft ab dem Dienststart per HTTPS (CA: %s).\n", caPath)
	}

	// 6) Firewall idempotent: Delete (Fehler toleriert — Regel kann
	// fehlen), dann Add (Fehler ist laut).
	if _, err := execCmd(firewallDeleteArgs()[0], firewallDeleteArgs()[1:]); err != nil {
		fmt.Fprintln(stdout, "setup: Firewall-Regel existierte nicht (Delete ignoriert)")
	}
	if out, err := execCmd(firewallAddArgs(defaultPort)[0], firewallAddArgs(defaultPort)[1:]); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Firewall-Regel: %v\n%s\n", err, out)
		return 1
	}
	fmt.Fprintf(stdout, "setup: Firewall-Regel '%s' auf TCP/%d aktiv\n", taskName, defaultPort)

	// 7) Programmliste (ARP).
	uninstallCmd := selfUninstallCmd(stdout)
	for _, argv := range arpInstallArgs("Agenten-Diener", embeddedVersion, uninstallCmd, targetDir) {
		if out, err := execCmd(argv[0], argv[1:]); err != nil {
			fmt.Fprintf(stderr, "SETUP-FEHLER Programmliste (%s): %v\n%s\n", argv[3], err, out)
			return 1
		}
	}
	fmt.Fprintln(stdout, "setup: in der Windows-Programmliste eingetragen")

	// 8) Start des NSSM-Dienstes.
	if out, err := execCmd(nssmStartArgs(nssmPath)[0], nssmStartArgs(nssmPath)[1:]); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Dienst starten: %v\n%s\n", err, out)
		return 1
	}
	fmt.Fprintf(stdout, "setup: Dienst %q gestartet (startet kinftig beim Boot, ohne Anmeldung).\n", taskName)

	// Konsolen-Hinweise.
	if newToken {
		fmt.Fprintf(stdout, "\nTOKEN (einmalig angezeigt, Agenten-Config als header_token): %s\n", token)
	}
	if caPath != "" {
		fmt.Fprintf(stdout, "Fleet-Config der Agenten (diener-cli.json):\n  \"hosts\": {\"<name-dieses-rechners>\": \"https://<diese-ip>:%d/\"}\n  + \"ca_cert\": \"%s\"   (TLS-Variante: eigene CA pinnen)\n", defaultPort, caPath)
	} else {
		fmt.Fprintf(stdout, "Fleet-Config der Agenten (diener-cli.json):\n  \"hosts\": {\"<name-dieses-rechners>\": \"http://<diese-ip>:%d/\"}\n", defaultPort)
	}
	fmt.Fprintln(stdout, "SmartScreen: aus dem LAN-Ordner direkt startbar; aus dem Download verwarnt Windows bei unsignierten exe beider Formate (exe und msi gleich).")
	return 0
}

// uninstallAll: Aufgabe + Firewall + Programmliste weg; Config und
// Token bleiben, bis --purge ausdruecklich bestaetigt wird.
func uninstallAll(home string, in io.Reader, stdout, stderr io.Writer, execCmd func(string, []string) (string, error), purge bool) int {
	// Dienst (NSSM) + Firewall + Programmliste weg; die alte ONLOGON-
	// Aufgabe wird mit entfernt (Migration). Config und Token bleiben,
	// bis --purge ausdruecklich bestaetigt wird. nssm wird bei Bedarf
	// aus dem Embed rehydriert, damit remove auch ohne vorhandenen
	// Datenordner funktioniert.
	nssmPath, nssmErr := stageNssm(home, stdout, stderr)
	if nssmErr != nil {
		fmt.Fprintln(stdout, "setup: nssm nicht verfuegbar — Dienstentfernung ueber sc")
		for _, argv := range [][]string{{"sc", "stop", taskName}, {"sc", "delete", taskName}} {
			if out, err := execCmd(argv[0], argv[1:]); err != nil {
				fmt.Fprintf(stdout, "setup: %s nicht entfernt (evtl. nicht vorhanden): %s\n", argv[0], strings.TrimSpace(out))
			}
		}
	} else {
		for _, argv := range [][]string{nssmStopArgs(nssmPath), nssmRemoveArgs(nssmPath)} {
			if out, err := execCmd(argv[0], argv[1:]); err != nil {
				fmt.Fprintf(stdout, "setup: %s nicht entfernt (evtl. nicht vorhanden): %s\n", argv[0], strings.TrimSpace(out))
			}
		}
	}
	for _, argv := range [][]string{schtasksEndArgs(), schtasksDeleteArgs(), firewallDeleteArgs(), arpDeleteArgs()} {
		out, err := execCmd(argv[0], argv[1:])
		if err != nil {
			fmt.Fprintf(stdout, "setup: %s nicht entfernt (evtl. nicht vorhanden): %s\n", argv[0], strings.TrimSpace(out))
		}
	}
	if purge {
		purgeAsk(home, in, stdout)
	} else {
		fmt.Fprintln(stdout, "setup: Deinstallation fertig — Config- und Token-Verzeichnis blieben erhalten.")
	}
	return 0
}

// purgeHint + eigentliche purge-Loeschung: nur nach ausdruecklichem 'ja'.
func purgeAsk(home string, in io.Reader, stdout io.Writer) {
	fmt.Fprintln(stdout, "purge: Config- und Token-Verzeichnis endgueltig loeschen? Antwort mit ja: [ja/Nein]")
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.EqualFold(strings.TrimSpace(line), "ja") {
		for _, dir := range []string{filepath.Join(home, ".agenten-diener"), filepath.Join(home, ".agenten-diener-token")} {
			if err := os.RemoveAll(dir); err != nil {
				fmt.Fprintf(stdout, "setup: %s nicht loeschbar: %v\n", dir, err)
			} else {
				fmt.Fprintf(stdout, "setup: geloescht: %s\n", dir)
			}
		}
	} else {
		fmt.Fprintln(stdout, "setup: purge nicht bestaetigt — Config und Token bleiben.")
	}
}

func consoleOwner(queryOut string) string {
	for _, line := range strings.Split(queryOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// '>' markiert die eigene Sitzung — kein Nutzername.
		line = strings.TrimSpace(strings.TrimPrefix(line, ">"))
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		// Sprachunabhaengige Unterscheidung: Datenzeilen fuehren eine
		// numerische Session-ID, Ueberschriften nicht ("USERNAME",
		// "BENUTZERNAME", ...). Der alte EqualFold("USERNAME")-Skip
		// las auf deutschem Windows "BENUTZERNAME" als Nutzer (Real-
		// befund Sandbox-Smoke 22.12., derselbe Defekt wie auf .51).
		numeric := false
		for _, x := range f {
			if isAllDigits(x) {
				numeric = true
				break
			}
		}
		if !numeric {
			continue
		}
		return f[0]
	}
	return ""
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// explorerOwnerPS liefert Domain\User des Desktop-Inhabers ueber den
// explorer.exe-Prozessbesitzer: existiert nur in einer echten
// interaktiven Sitzung, sprachunabhaengig und ohne query.exe.
const explorerOwnerPS = `(Get-CimInstance Win32_Process -Filter "Name='explorer.exe'") | ForEach-Object { $o = Invoke-CimMethod -InputObject $_ -MethodName GetOwner; if ($o.ReturnValue -eq 0) { Write-Output ($o.Domain + '\' + $o.User) } } | Select-Object -First 1`

// firstLine holt die erste nicht-leere Zeile fuer die Rohausgabe im
// Sonden-Protokoll (gekuerzt — nie ein ganzer WMI-Fehlerblock).
func firstLine(s string) string {
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			if len(t) > 160 {
				return t[:160] + "…"
			}
			return t
		}
	}
	return ""
}

func firstField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// shortName: whoami liefert DOMAIN\user, query user nur user — der
// Vergleich gilt fuer den letzten Teil nach dem Backslash.
func shortName(s string) string {
	if i := strings.LastIndex(s, `\`); i >= 0 {
		return s[i+1:]
	}
	return s
}

func newTokenValue() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func selfUninstallCmd(stdout io.Writer) string {
	exe, err := os.Executable()
	if err != nil {
		return "agenten-diener-setup --uninstall"
	}
	return `"` + exe + `" --uninstall`
}

// stageNssm: schreibt das eingebettete NSSM (sha256-Pin) samt GPL-Lizenz
// in <home>\.agenten-diener und liefert den Pfad. Loeschen vor dem
// Schreiben — eine sperrende alte exe wird laut, nicht still ueberschrieben.
func stageNssm(home string, stdout, stderr io.Writer) (string, error) {
	if sum := sha256.Sum256(embeddedNssm); hex.EncodeToString(sum[:]) != nssmSHA256 {
		fmt.Fprintf(stderr, "SETUP-FEHLER: eingebettetes nssm.exe passt nicht zum Pin (%s != %s) — Build defekt\n", hex.EncodeToString(sum[:]), nssmSHA256)
		return "", errors.New("nssm embed-pin")
	}
	if err := os.MkdirAll(filepath.Join(home, ".agenten-diener"), 0o755); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Verzeichnis .agenten-diener: %v\n", err)
		return "", err
	}
	nssmPath := filepath.Join(home, ".agenten-diener", "nssm.exe")
	if err := os.Remove(nssmPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "SETUP-FEHLER: altes nssm.exe nicht loeschbar (Dienst laeuft noch?): %v\n", err)
		return "", err
	}
	if err := os.WriteFile(nssmPath, embeddedNssm, 0o755); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER nssm.exe schreiben: %v\n", err)
		return "", err
	}
	data, err := os.ReadFile(nssmPath)
	if err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER: nssm.exe auf der Platte nicht lesbar: %v\n", err)
		return "", err
	}
	if diskSum := sha256.Sum256(data); hex.EncodeToString(diskSum[:]) != nssmSHA256 {
		fmt.Fprintf(stderr, "SETUP-FEHLER: nssm.exe auf der Platte nicht identisch zum eingebetteten — stiller Schreibfehler\n")
		return "", errors.New("nssm platten-hash")
	}
	if err := os.WriteFile(filepath.Join(home, ".agenten-diener", "nssm-LICENSE.txt"), embeddedNssmLicense, 0o644); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER nssm-LICENSE.txt: %v\n", err)
		return "", err
	}
	fmt.Fprintf(stdout, "setup: nssm.exe bereit (sha256 %s): %s\n", nssmSHA256, nssmPath)
	return nssmPath, nil
}
