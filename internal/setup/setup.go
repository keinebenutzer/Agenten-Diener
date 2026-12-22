// Package setup implementiert den `diener setup`-Unterbefehl: die
// read-only Umgebungspruefung (--check) und die explizite Installation
// (--install). Grundsatz laut Plan-Task 14: keine versteckten Ketten —
// jeder Pruefpunkt und jeder Installationsschritt meldet laut, was er
// tat oder vermisst.
package setup

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"agenten-diener/internal/config"
	"agenten-diener/internal/supervisor"
)

// Check ist das Ergebnis eines Pruefpunkts. Status ist genau einer von
// "ok", "fehlt" oder "warnung"; FixCmd ist (nur bei Behebbarkeit) der
// exakte Befehl zur Behebung.
type Check struct {
	Name   string
	Status string // "ok" | "fehlt" | "warnung"
	Detail string
	FixCmd string
}

// RunChecks fuehrt alle Pruefpunkte aus und liefert sie in fester
// Reihenfolge: backend, tmux, port, systemd/linger, verzeichnisse,
// allowed_roots, tls. Read-only: es wird nichts angelegt ausser den von
// supervisor.Available() vorgesehenen Probe-Unterverzeichnissen in der
// EIGENEN Cgroup (eigener Teilbaum) und Beschreibbarkeits-Probedateien
// im eigenen Home, die sofort wieder entfernt werden.
func RunChecks(cfg *config.Config, selfExe string) []Check {
	checks := make([]Check, 0)
	checks = append(checks, checkBackend(selfExe))
	checks = append(checks, checkTmux())
	checks = append(checks, CheckPort(cfg.Port))
	checks = append(checks, checkSystemd())
	checks = append(checks, CheckDirs(cfg.Home)...)
	checks = append(checks, CheckRoots(cfg.AllowedRoots)...)
	checks = append(checks, CheckTLS(cfg))
	return checks
}

// checkBackend prueft das cgroup2-Backend und bemueht exakt denselben
// Mechanismus wie die health-Anzeige: supervisor.NewCgroup2(selfExe).
// Available() mit ihrem Grund-String. Bei False ist das Ergebnis eine
// WARNUNG (setpgid-Notbackend), kein fehlt — der Daemon laeuft auch
// mit setpgid, nur ohne beweisbares Containment.
func checkBackend(selfExe string) Check {
	b := supervisor.NewCgroup2(selfExe)
	ok, reason := b.Available()
	if ok {
		return Check{Name: "backend", Status: "ok",
			Detail: "cgroup2 verfuegbar (Containment beweisbar)"}
	}
	c := Check{Name: "backend", Status: "warnung",
		Detail: "cgroup2 nicht verfuegbar — " + reason + " — Daemon faellt auf setpgid-Notbackend zurueck (kein Containment-Beweis)"}
	if strings.Contains(reason, "Delegation") || strings.Contains(reason, "Probe-Verzeichnis") {
		c.FixCmd = "sudo systemctl edit user@.service   # Delegate=pids memory cpu io setzen (cgroup-Delegation fuer den User)"
	}
	return c
}

// checkTmux prueft Presence und Version (tmux 3.x ist ok).
func checkTmux() Check {
	path, err := exec.LookPath("tmux")
	if err != nil {
		return Check{Name: "tmux", Status: "fehlt",
			Detail: "tmux nicht gefunden (Session-Caps brauchen ihn)",
			FixCmd: "sudo apt-get install -y tmux"}
	}
	out, err := exec.Command(path, "-V").Output()
	if err != nil {
		return Check{Name: "tmux", Status: "warnung",
			Detail: "tmux gefunden (" + path + "), aber `tmux -V` antwortet nicht: " + err.Error()}
	}
	major, ok := ParseTmuxVersion(string(out))
	if !ok {
		return Check{Name: "tmux", Status: "warnung",
			Detail: "tmux-Version nicht parsebar: " + strings.TrimSpace(string(out))}
	}
	if major < 3 {
		return Check{Name: "tmux", Status: "warnung",
			Detail: fmt.Sprintf("tmux %q gefunden — Version 3.x empfohlen (Session-Caps)", strings.TrimSpace(string(out)))}
	}
	return Check{Name: "tmux", Status: "ok",
		Detail: fmt.Sprintf("tmux %q gefunden (%s)", strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "tmux ")), path)}
}

// ParseTmuxVersion zieht aus der Ausgabe von `tmux -V` die Haupt-
// version ("tmux 3.2a" -> 3). "next-3.4" zaehlt als 3. Nicht parsebar
// liefert ok=false.
func ParseTmuxVersion(out string) (int, bool) {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) < 2 {
		return 0, false
	}
	ver := fields[len(fields)-1]
	ver = strings.TrimPrefix(ver, "next-")
	majorStr, _, found := strings.Cut(ver, ".")
	if !found {
		return 0, false
	}
	major, err := strconv.Atoi(majorStr)
	if err != nil || major < 1 {
		return 0, false
	}
	return major, true
}

// CheckPort prueft, ob der Port frei ist (net.Listen-Probe, sofort
// wieder geschlossen). Bei Belegung ist der Port im Detail genannt.
func CheckPort(port int) Check {
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return Check{Name: "port", Status: "fehlt",
			Detail: fmt.Sprintf("Port %d ist in Benutzung oder nicht bindbar: %v", port, err),
			FixCmd: fmt.Sprintf("belegten Port frei geben oder \"port\" in der Config aendern (aktuell %d)", port)}
	}
	if err := l.Close(); err != nil {
		return Check{Name: "port", Status: "warnung",
			Detail: fmt.Sprintf("Port %d war frei, aber der Probe-Socket liess sich nicht sauber schliessen: %v", port, err)}
	}
	return Check{Name: "port", Status: "ok",
		Detail: fmt.Sprintf("Port %d ist frei", port)}
}

// checkSystemd prueft die systemd --user-Instanz (Befehl UND
// XDG_RUNTIME_DIR-Socket) und, ob Linger fuer den Benutzer gesetzt ist.
func checkSystemd() Check {
	uname := "UNBEKANNT"
	if u, err := user.Current(); err == nil {
		uname = u.Username
	}
	out, err := exec.Command("systemctl", "--user", "is-system-running").Output()
	reachable := err == nil
	if exitErr, isExit := err.(*exec.ExitError); isExit {
		// "degraded" oder "starting" antworten mit Exit 1 — die
		// Instanz ist trotzdem erreichbar.
		reachable = exitErr != nil && len(out) > 0
	}
	if !reachable {
		if os.Getenv("XDG_RUNTIME_DIR") == "" {
			return Check{Name: "systemd", Status: "fehlt",
				Detail: "systemd --user nicht erreichbar und XDG_RUNTIME_DIR ist leer — der Daemon laeuft sonst ohne Neustart-Schutz",
				FixCmd: "in einer echten Login-Session ausfuehren (ssh mit Login-Shell, kein su), dann erneut pruefen"}
		}
		return Check{Name: "systemd", Status: "fehlt",
			Detail: "systemctl --user antwortet nicht (XDG_RUNTIME_DIR=" + os.Getenv("XDG_RUNTIME_DIR") + ")",
			FixCmd: "in einer echten Login-Session ausfuehren (ssh mit Login-Shell, kein su), dann erneut pruefen"}
	}
	// Linger: /var/lib/systemd/linger/<user> oder loginctl.
	lingerFile := filepath.Join("/var/lib/systemd/linger", uname)
	if _, err := os.Stat(lingerFile); err == nil {
		return Check{Name: "systemd", Status: "ok",
			Detail: fmt.Sprintf("systemd --user erreichbar, Linger fuer %q gesetzt (%s)", uname, lingerFile)}
	}
	lc, lerr := exec.Command("loginctl", "show-user", uname, "-p", "Linger").Output()
	if lerr == nil && strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(lc)), "Linger=")) == "yes" {
		return Check{Name: "systemd", Status: "ok",
			Detail: fmt.Sprintf("systemd --user erreichbar, Linger fuer %q gesetzt (loginctl)", uname)}
	}
	return Check{Name: "systemd", Status: "fehlt",
		Detail: fmt.Sprintf("systemd --user erreichbar, aber Linger fuer %q ist NICHT gesetzt — nach Reboot laeuft der Daemon nicht ohne Anmeldung", uname),
		FixCmd: "loginctl enable-linger $USER"}
}

// CheckDirs prueft Home und die Daemon-Unterverzeichnisse auf
// Beschreibbarkeit: Probedatei anlegen (O_EXCL), entfernen — es wird
// nur die eigene Probedatei beruehrt.
func CheckDirs(home string) []Check {
	base := filepath.Join(home, ".agenten-diener")
	dirs := []struct{ name, path string }{
		{"verzeichnisse", home},
		{"verzeichnisse", base},
		{"verzeichnisse", filepath.Join(base, "scripts")},
		{"verzeichnisse", filepath.Join(base, "logs")},
	}
	checks := make([]Check, 0, len(dirs))
	for _, d := range dirs {
		if fi, err := os.Stat(d.path); err != nil || !fi.IsDir() {
			checks = append(checks, Check{Name: d.name, Status: "fehlt",
				Detail: fmt.Sprintf("Verzeichnis %s fehlt (kein Ordner)", d.path),
				FixCmd: "diener setup --install"})
			continue
		}
		probe := filepath.Join(d.path, fmt.Sprintf(".diener-probe-%d", os.Getpid()))
		f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			checks = append(checks, Check{Name: d.name, Status: "fehlt",
				Detail: fmt.Sprintf("Verzeichnis %s nicht beschreibbar: %v", d.path, err),
				FixCmd: "Schreibrechte fuer den Benutzer auf " + d.path + " setzen"})
			continue
		}
		f.Close()
		if err := os.Remove(probe); err != nil {
			checks = append(checks, Check{Name: d.name, Status: "warnung",
				Detail: fmt.Sprintf("Probedatei %s in %s war anlegbar, aber nicht entfernbar: %v", probe, d.path, err)})
			continue
		}
		checks = append(checks, Check{Name: d.name, Status: "ok",
			Detail: d.path + " ist beschreibbar"})
	}
	return checks
}

// CheckRoots prueft, dass jede erlaubte Wurzel existiert. Ein fehlender
// Root ist ein fehlt und nennt den Pfad.
func CheckRoots(roots []string) []Check {
	checks := make([]Check, 0, len(roots))
	for _, r := range roots {
		if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			checks = append(checks, Check{Name: "allowed_roots", Status: "fehlt",
				Detail: fmt.Sprintf("erlaubte Wurzel %s existiert nicht (oder ist kein Ordner)", r),
				FixCmd: "Ordner " + r + " anlegen oder aus \"allowed_roots\" in der Config entfernen"})
			continue
		}
		checks = append(checks, Check{Name: "allowed_roots", Status: "ok",
			Detail: r + " existiert"})
	}
	return checks
}

// FormatCheck formt einen Pruefpunkt in die Ausgabezeile:
// "OK|FEHLT|WARNUNG name: detail [Behebung: cmd]".
func FormatCheck(c Check) string {
	head := strings.ToUpper(c.Status) // ok->OK, fehlt->FEHLT, warnung->WARNUNG
	line := head + " " + c.Name + ": " + c.Detail
	if c.FixCmd != "" {
		line += " [Behebung: " + c.FixCmd + "]"
	}
	return line
}

// AnyFehlt ist true, wenn mindestens ein Pruefpunkt Status "fehlt" hat
// (Exit-Code-Basis fuer --check).
func AnyFehlt(checks []Check) bool {
	for _, c := range checks {
		if c.Status == "fehlt" {
			return true
		}
	}
	return false
}

// ReportChecks gibt alle Pruefpunkte laut aus und liefert den Exit-
// Code: 1, wenn etwas fehlt, sonst 0.
func ReportChecks(checks []Check) int {
	for _, c := range checks {
		fmt.Println(FormatCheck(c))
	}
	if AnyFehlt(checks) {
		fmt.Fprintln(os.Stderr, "setup: PRUEFUNG NICHT ERFOLGREICH — fehlende Punkte oben beheben oder `diener setup --install` ausfuehren")
		return 1
	}
	fmt.Println("setup: alle Pruefpunkte erfolgreich")
	return 0
}

// WriteConfigSkeleton schreibt das Default-Config-Skelett nach path,
// aber NUR wenn die Datei nicht existiert. Rueckgabe: true wenn
// geschrieben. Eine bestehende Datei wird nie angeruehrt.
func WriteConfigSkeleton(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("config %s nicht pruefbar: %w", path, err)
	}
	skeleton := config.Defaults()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("config-Ordner %s nicht anlegbar: %w", filepath.Dir(path), err)
	}
	data, err := skeleton.MarshalJSON()
	if err != nil {
		return false, fmt.Errorf("config-Skelett nicht serialisierbar: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return false, fmt.Errorf("config %s nicht schreibbar: %w", path, err)
	}
	return true, nil
}

// RenderUnit liefert den Text der systemd --user-Unit. Restart=always
// (Task 18): self_restart beendet den Daemon selbst mit Exit 0 — der
// Supervisor holt ihn nach RestartSec=2 zurueck. Restart=on-failure
// wuerde den sauberen Exit NICHT zurueckholen.
func RenderUnit() string {
	return `[Unit]
Description=Agenten-Diener Daemon
After=default.target

[Service]
ExecStart=%h/.local/bin/agenten-diener --config %h/.agenten-diener/config.json
Restart=always
RestartSec=2

[Install]
WantedBy=default.target
`
}

// InstallOpts sind die Einbauhaken der Installation (Addon-Plan Task C):
// In/Out fuer die interaktive TLS-Frage und IsTTY fuer die TTY-
// Erkennung. Zero-Wert = Produktion: echte stdin/stdout, echte TTY-
// Erkennung, --yes aus dem Flag.
type InstallOpts struct {
	In    io.Reader   // nil = os.Stdin
	Out   io.Writer   // nil = os.Stdout
	Err   io.Writer   // nil = os.Stderr
	IsTTY func() bool // nil = echte TTY-Erkennung
	Yes   bool        // --yes: Fragen mit Default beantworten (TLS = N)
}

func (o InstallOpts) in() io.Reader {
	if o.In != nil {
		return o.In
	}
	return os.Stdin
}

func (o InstallOpts) out() io.Writer {
	if o.Out != nil {
		return o.Out
	}
	return os.Stdout
}

func (o InstallOpts) err() io.Writer {
	if o.Err != nil {
		return o.Err
	}
	return os.Stderr
}

// Install fuehrt die Installation aus (nur bei explizitem --install):
// Verzeichnisse, Config-Skelett (niemals ueberschreibend), TLS-Frage,
// systemd --user-Unit + enable, linger, tmux via sudo -n. Der Daemon
// wird NICHT gestartet. Rueckgabe ist der Exit-Code.
func Install(cfg *config.Config, selfExe, cfgPath string, opts InstallOpts) int {
	base := filepath.Join(cfg.Home, ".agenten-diener")
	in, out, errW := opts.in(), opts.out(), opts.err()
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

	// 2b) TLS (Addon, Task C): die Frage. J -> tls-init + tls-Feld in
	// der Config; N (Default) -> nichts. Keine versteckte Kette: jeder
	// Zweig sagt, was decided wurde.
	if AskTLS(in, out, opts.Yes, opts.IsTTY) {
		tlsDir := TLSDir(cfg.Home)
		if err := os.MkdirAll(tlsDir, 0o700); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER TLS-Verzeichnis %s: %v\n", tlsDir, err)
			failed = true
		} else {
			res, err := InitTLS(cfg, cfgPath, out)
			if err != nil {
				fmt.Fprintf(errW, "INSTALL-FEHLER TLS-Initialisierung: %v\n", err)
				failed = true
			} else {
				fmt.Fprintf(out, "install: TLS aktiviert (cert: %s, key: %s, CA: %s, gueltig bis %s)\n",
					res.CertPath, res.KeyPath, res.CAPath, res.NotAfter.Format("2006-01-02"))
				fmt.Fprintf(out, "WICHTIG: Die Config hat jetzt ein tls-Feld — der Daemon laeuft ab dem naechsten Start per HTTPS. Client: curl --cacert %s https://<maschine>:<port>/health\n", res.CAPath)
			}
		}
	}

	// 3) Binary nach ~/.local/bin, wenn es dort noch nicht liegt.
	targetBin := filepath.Join(cfg.Home, ".local", "bin", "agenten-diener")
	if selfExe != "" && selfExe != targetBin {
		if err := copyExecutable(selfExe, targetBin); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER Binary: %v\n", err)
			failed = true
		} else {
			fmt.Fprintf(out, "install: Binary kopiert: %s -> %s\n", selfExe, targetBin)
		}
	}
	if _, err := os.Stat(targetBin); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER Binary %s fehlt: %v\n", targetBin, err)
		failed = true
	}

	// 4) systemd --user-Unit schreiben + enable (NICHT --now).
	unitDir := filepath.Join(cfg.Home, ".config", "systemd", "user")
	unitPath := filepath.Join(unitDir, "agenten-diener.service")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER Unit-Ordner %s: %v\n", unitDir, err)
		failed = true
	} else if err := os.WriteFile(unitPath, []byte(RenderUnit()), 0o644); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER Unit %s: %v\n", unitPath, err)
		failed = true
	} else {
		fmt.Fprintf(out, "install: Unit geschrieben: %s\n", unitPath)
		fmt.Fprintln(out, "WICHTIG nach Upgrade: bestehende Units haben noch Restart=on-failure — die haelt den Daemon nach einem self_restart (Exit 0) NICHT oben. Nach jedem Binary-Upgrade dieses setup --install ERNEUT ausfuehren (schreibt die Unit mit Restart=always + RestartSec=2 neu), BEVOR self_restart genutzt wird.")
	}
	if err := runLoud("systemctl", "--user", "daemon-reload"); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER daemon-reload: %v\n", err)
		failed = true
	} else {
		fmt.Fprintln(out, "install: systemctl --user daemon-reload ausgefuehrt")
	}
	if err := runLoud("systemctl", "--user", "enable", "agenten-diener.service"); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER enable: %v\n", err)
		failed = true
	} else {
		fmt.Fprintln(out, "install: agenten-diener.service enabled (NICHT gestartet — Start ist ein eigener, expliziter Schritt)")
	}

	// 5) Linger.
	if err := runLoud("loginctl", "enable-linger", currentUser()); err != nil {
		fmt.Fprintf(errW, "INSTALL-FEHLER linger: %v\n", err)
		failed = true
	} else {
		fmt.Fprintf(out, "install: Linger gesetzt fuer %q (Daemon ueberlebt Reboot ohne Anmeldung)\n", currentUser())
	}

	// 6) tmux — root-Pflichtig: nur sudo -n, sonst lauter Hinweis.
	if _, err := exec.LookPath("tmux"); err != nil {
		fmt.Fprintln(out, "install: tmux fehlt — Versuch: sudo -n apt-get install -y tmux")
		if err := runLoud("sudo", "-n", "apt-get", "install", "-y", "tmux"); err != nil {
			fmt.Fprintf(errW, "INSTALL-FEHLER tmux konnte nicht ohne Passwort-Prompt installiert werden (%v) — BITTE SELBST AUSFUEHREN: sudo apt-get install -y tmux\n", err)
			failed = true
		} else {
			fmt.Fprintln(out, "install: tmux installiert")
		}
	}

	if failed {
		fmt.Fprintln(errW, "setup: INSTALLATION UNVOLLSTAENDIG — siehe INSTALL-FEHLER oben; die Pruefung zeigt den Stand: diener setup --check")
		return 1
	}
	fmt.Fprintln(out, "setup: Installation abgeschlossen. Der Daemon wurde NICHT gestartet — Start (explizit): systemctl --user start agenten-diener.service")
	return 0
}

// copyExecutable kopiert selfExe nach target (chmod 755).
func copyExecutable(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("lesbar machen von %s: %w", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("ordner %s: %w", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		return fmt.Errorf("schreiben nach %s: %w", dst, err)
	}
	return nil
}

// runLoud fuehrt einen Befehl mit durchgereichter stdout/stderr-Ausgabe
// aus und meldet Fehler laut.
func runLoud(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// currentUser liefert den Benutzernamen fuer linger/loginctl.
func currentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}
