//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// maybeSelfShim erkennt den Selbst-Shim-Aufruf (cgroup2-Backend) und
// fuehrt ihn aus; MUSS vor jeder Flag-/Config-Verarbeitung geprueft
// werden — der Shim-Prozess ist nur Durchgangsstelle zum Job-Prozess.
func maybeSelfShim(args []string) (int, bool) {
	if len(args) > 1 && args[1] == "shim" {
		return runShim(args[2:]), true
	}
	return 0, false
}

// runShim ist der Selbst-Shim des cgroup2-Backends (Task 7):
//
//	diener shim --cgroup <pfad> -- <argv...>
//
// Reihenfolge: erst EINE PID in <cgroup>/cgroup.procs schreiben
// (Schreibfehler => Exit-Code 97, laut auf stderr), dann per
// syscall.Exec in den Job uebergehen — die PID bleibt dieselbe, ist
// also weiterhin in der Cgroup.
//
// Vereinfachung (dokumentiert): Der Shim erbt die Umgebung des
// Daemons. Ein Job-Env wird vom Daemon als cmd.Env am Shim-Process
// gesetzt und vom Shim per syscall.Exec unveraendert vererbt.
func runShim(args []string) int {
	cgroupPath := ""
	sep := -1
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			sep = i
			break
		}
		if a == "--cgroup" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "diener shim: --cgroup braucht einen Wert")
				return 2
			}
			cgroupPath = args[i+1]
			i++ // Wert ueberspringen — sonst waere er ein "unbekanntes Argument".
			continue
		}
		if strings.HasPrefix(a, "--cgroup=") {
			cgroupPath = strings.TrimPrefix(a, "--cgroup=")
			continue
		}
		fmt.Fprintf(os.Stderr, "diener shim: unbekanntes Argument %q (erwartet: --cgroup <pfad> -- <argv...>)\n", a)
		return 2
	}
	if sep < 0 {
		fmt.Fprintln(os.Stderr, "diener shim: Trenner \"--\" fehlt (erwartet: --cgroup <pfad> -- <argv...>)")
		return 2
	}
	if cgroupPath == "" {
		fmt.Fprintln(os.Stderr, "diener shim: --cgroup <pfad> fehlt")
		return 2
	}
	argv := args[sep+1:]
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "diener shim: argv nach \"--\" ist leer")
		return 2
	}

	// 1) Beitritt zur Cgroup — lauter Abbruch bei Fehler.
	// Hinweis: Dieses Schreiben in cgroup.procs ist auf
	// clone3-faehigen Kerneln (>= 5.3, cgroup-FD-Variante ab 5.7)
	// TOTER CODE: Der Daemon startet den Kindprozess bereits per
	// CLONE_INTO_CGROUP IN der Ziel-Cgroup, ein nachtraegliches
	// Schreiben ist unnoetig (und unter nsdelegate verboten, EACCES).
	// Der echte Rueckfall fuer Kernel ohne CLONE_INTO_CGROUP ist
	// NICHT dieser Shim, sondern der LAUTE STARTFEHLER des Daemons.
	// Das Schreiben hier dient nur der Selbstkontrolle: Wenn
	// /proc/self/cgroup nicht den Ziel-Pfad zeigt, war der
	// Cgroup-FD-Beitritt nicht wirksam und wir brechen laut ab.
	procsFile := filepath.Join(cgroupPath, "cgroup.procs")
	pidLine := strconv.Itoa(os.Getpid()) + "\n"
	if err := os.WriteFile(procsFile, []byte(pidLine), 0o644); err != nil {
		if inCgroup(cgroupPath) {
			// Bereits per Cgroup-FD eingetreten — nichts zu tun.
		} else {
			fmt.Fprintf(os.Stderr, "diener shim: FEHLER kann PID %s nicht in %s schreiben und /proc/self/cgroup zeigt nicht auf die Ziel-Cgroup: %v\n",
				strconv.Itoa(os.Getpid()), procsFile, err)
			return 97
		}
	}

	// 2) In den Job uebergehen (syscall.Exec ersetzt das Image, die
	// PID bleibt gleich — Gehorsam gegenueber cgroup.kill gewaehrleistet).
	if err := syscall.Exec(argv[0], argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "diener shim: FEHLER Exec %v: %v\n", argv, err)
		return 97
	}
	return 0 // unreachable
}

// inCgroup prueft, ob der eigene Prozess laut /proc/self/cgroup
// ("0::-Zeile") bereits in der Cgroup cgroupPath (absolut unter dem
// cgroup2-Mount) laeuft. Wird vom Shim als Rueckfallebene benutzt,
// wenn der Beitritt schon per CLONE_INTO_CGROUP erfolgt ist.
func inCgroup(cgroupPath string) bool {
	want := strings.TrimPrefix(cgroupPath, "/sys/fs/cgroup")
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.Trim(rest, "/") == strings.Trim(want, "/")
		}
	}
	return false
}
