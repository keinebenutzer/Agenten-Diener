//go:build windows

package caps

import "os"

// interpreterPrefix: Windows nimmt die Endung als Interpreter-Wahl.
func interpreterPrefix(p string) []string { return interpreterPrefixWindows(p) }

// execBitCheck: auf Windows gibt es kein Exec-Bit — die Pruefung ist
// übersprungen (Spec 9); der Execute-Schutz liegt dort in den
// Dateirechten des ScriptsDir.
func execBitCheck(name, path string, info os.FileInfo) error { return nil }
