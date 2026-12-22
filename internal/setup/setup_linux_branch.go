//go:build linux

package setup

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"agenten-diener/internal/config"
	"agenten-diener/internal/supervisor"
)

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
