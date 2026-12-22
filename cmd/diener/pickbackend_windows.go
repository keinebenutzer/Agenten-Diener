//go:build windows

package main

import (
	"fmt"

	"agenten-diener/internal/config"
	"agenten-diener/internal/supervisor"
)

// pickBackend auf Windows: jobobject ist das einzige echte Backend.
// cgroup2/setpgid sind Linux-Mechanismen — fest konfiguriert bedeutet
// lauten Start-Abbruch, nie einen stillen Tausch.
func pickBackend(cfg *config.Config, selfExe string) (supervisor.Backend, string, error) {
	switch cfg.Backend {
	case "cgroup2", "setpgid":
		return nil, "", fmt.Errorf("backend=%s ist auf Windows nicht verfuegbar (cgroup2/setpgid sind Linux-Mechanismen) — Start abgebrochen (aendere backend auf \"auto\" oder \"jobobject\")", cfg.Backend)
	default: // auto oder jobobject
		b := supervisor.NewJobObject()
		if ok, reason := b.Available(); !ok {
			return nil, "", fmt.Errorf("jobobject ist nicht verfuegbar: %s — Start abgebrochen", reason)
		}
		return b, "jobobject (Windows Job Object, Kill-on-Close; verified = root-pid-Liste, keine cgroup2-Vollzaehligkeit)", nil
	}
}
