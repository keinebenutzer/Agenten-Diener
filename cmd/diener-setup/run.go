package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// run.go: die Installer-Schritte. execCmd ist injizierbar, damit der
// ganze Ablauf auf Linux durchgetestet werden kann; in Produktion ist
// es exec.CombinedOutput (main.go).

const defaultPort = 8471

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
	sess := ""
	if sessionOut, err := execCmd("query", []string{"user"}); err == nil {
		sess = consoleOwner(sessionOut)
	}
	if sess == "" {
		// query user existiert nicht in Session 0 (elevierter
		// Zeitplan-Lauf) — zweiter Weg: der Konsolenbesitzer per WMI.
		if wmiOut, err := execCmd("powershell", []string{"-NoProfile", "-NonInteractive", "-Command", "(Get-CimInstance Win32_ComputerSystem).UserName"}); err == nil {
			sess = firstField(strings.TrimSpace(wmiOut))
		}
	}
	if sess == "" {
		fmt.Fprintln(stderr, "SETUP-FEHLER: keine aktive Konsolensitzung erkennbar — Identitaet nicht pruefbar, Abbruch")
		return 1
	}
	if !strings.EqualFold(elev, sess) && !strings.EqualFold(shortName(elev), shortName(sess)) {
		fmt.Fprintf(stderr, "SETUP-FEHLER: elevierter Nutzer %q ist nicht der angemeldete Konsolennutzer %q — mit fremden Admin-Credentials installiert der Installer ins Admin-Profil. Bitte als angemeldeter Nutzer elevieren.\n", elev, sess)
		return 1
	}

	// 2) Laufende Aufgabe beenden (best effort: fehlt sie noch, gibt es
	// nichts zu beenden; ein echtes Lock zeigt spaeter der Rename).
	if _, err := execCmd(schtasksEndArgs()[0], schtasksEndArgs()[1:]); err != nil {
		fmt.Fprintln(stdout, "setup: Aufgabe nicht beendet (existiert evtl. noch nicht) — fahre fort")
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

	// 8) Start der Aufgabe.
	if out, err := execCmd(schtasksRunArgs()[0], schtasksRunArgs()[1:]); err != nil {
		fmt.Fprintf(stderr, "SETUP-FEHLER Aufgabe starten: %v\n%s\n", err, out)
		return 1
	}
	fmt.Fprintf(stdout, "setup: Aufgabe %q gestartet.\n", taskName)

	// Konsolen-Hinweise.
	if newToken {
		fmt.Fprintf(stdout, "\nTOKEN (einmalig angezeigt, Agenten-Config als header_token): %s\n", token)
	}
	fmt.Fprintf(stdout, "Fleet-Config der Agenten (diener-cli.json):\n  \"hosts\": {\"<name-dieses-rechners>\": \"http://<diese-ip>:%d/\"}\n", defaultPort)
	fmt.Fprintln(stdout, "SmartScreen: aus dem LAN-Ordner direkt startbar; aus dem Download verwarnt Windows bei unsignierten exe beider Formate (exe und msi gleich).")
	return 0
}

// uninstallAll: Aufgabe + Firewall + Programmliste weg; Config und
// Token bleiben, bis --purge ausdruecklich bestaetigt wird.
func uninstallAll(home string, in io.Reader, stdout, stderr io.Writer, execCmd func(string, []string) (string, error), purge bool) int {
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
		f := strings.Fields(line)
		if len(f) == 0 || strings.EqualFold(f[0], "USERNAME") {
			continue
		}
		return f[0]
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
