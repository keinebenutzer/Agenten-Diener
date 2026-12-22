//go:build linux

package main

import (
	"fmt"

	"agenten-diener/internal/config"
	"agenten-diener/internal/supervisor"
)

// pickBackend waehlt das Supervisor-Backend — und begruendet die Wahl
// laut:
//   - auto: cgroup2, wenn Available(); sonst setpgid mit dem cgroup2-
//     Unverfuegbarkeits-Grund im Wortlaut.
//   - fest (cgroup2|setpgid): muss Available() sein, sonst lauter
//     Start-Abbruch — kein stiller Fallback auf ein anderes Backend.
func pickBackend(cfg *config.Config, selfExe string) (supervisor.Backend, string, error) {
	switch cfg.Backend {
	case "cgroup2":
		b := supervisor.NewCgroup2(selfExe)
		if ok, reason := b.Available(); !ok {
			return nil, "", fmt.Errorf("backend=cgroup2 ist fest konfiguriert, aber auf diesem System nicht verfuegbar: %s — Start abgebrochen (aendere backend auf \"auto\" oder \"setpgid\")", reason)
		}
		return b, "fest konfiguriert (backend=cgroup2) und verfuegbar", nil
	case "setpgid":
		b := supervisor.NewSetpgid()
		if ok, reason := b.Available(); !ok {
			return nil, "", fmt.Errorf("backend=setpgid ist fest konfiguriert, aber auf diesem System nicht verfuegbar: %s — Start abgebrochen", reason)
		}
		return b, "fest konfiguriert (backend=setpgid) und verfuegbar", nil
	default: // auto
		b := supervisor.NewCgroup2(selfExe)
		if ok, reason := b.Available(); ok {
			return b, "auto: cgroup2 ist verfuegbar — es wird gewaehlt (beweisbares Containment)", nil
		} else {
			return supervisor.NewSetpgid(), fmt.Sprintf("auto: cgroup2 ist NICHT verfuegbar (%s) — Fallback auf setpgid (kein Containment-Beweis moeglich)", reason), nil
		}
	}
}
