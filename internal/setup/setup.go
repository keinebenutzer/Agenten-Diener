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
// checkBackend prueft das cgroup2-Backend und bemueht exakt denselben
// Mechanismus wie die health-Anzeige: supervisor.NewCgroup2(selfExe).
// Available() mit ihrem Grund-String. Bei False ist das Ergebnis eine
// WARNUNG (setpgid-Notbackend), kein fehlt — der Daemon laeuft auch
// mit setpgid, nur ohne beweisbares Containment.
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
