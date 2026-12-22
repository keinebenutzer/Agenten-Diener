//go:build linux

package setup

import (
	"os"
	"syscall"
)

// defaultTTY ist die echte TTY-Erkennung: stdin muss ein Zeichen-
// GERAET sein UND dieselbe device-Nummer wie /dev/tty haben. Reine
// ModeCharDevice-Pruefung reicht nicht: /dev/null ist ebenfalls ein
// Zeichen-Geraet und wurde sonst fuer ein Terminal gehalten.
func defaultTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	ttyFi, err := os.Stat("/dev/tty")
	if err != nil {
		return false // kein Kontroll-Terminal (z.B. Container ohne)
	}
	std, ok1 := fi.Sys().(*syscall.Stat_t)
	tty, ok2 := ttyFi.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false
	}
	return std.Rdev == tty.Rdev
}

// AskTLS stellt die Install-Frage. Interaktiv (TTY, nicht --yes):
// "TLS aktivieren? (J/N) [N]" — J/Ja/Y/Yes (gross/klein) ist Ja, alles
// andere (inkl. Enter und EOF) ist der Default N. Nicht-interaktiv oder
// --yes: immer N, mit der Zeile "install: TLS nicht aktiviert (Default)".
