//go:build !windows

package caps

import (
	"fmt"
	"os"
)

// interpreterPrefix: ausserhalb Windows ist der Scriptpfad direkt
// argv[0] (Shebang/Exec-Bit regelt das OS).
func interpreterPrefix(p string) []string { return []string{p} }

// execBitCheck: der bisherige Wortlaut — nicht ausfuehrbare Scripts
// werden abgelehnt und das chmod bleibt ein separater Auftrag.
func execBitCheck(name, path string, info os.FileInfo) error {
	if info.Mode()&0o111 == 0 {
		return fmt.Errorf("script %q ist nicht ausfuehrbar (%s, Mode %v) — bitte per separatem exec-Job chmod 0755 ausfuehren; das hier chmodt nicht", name, path, info.Mode().Perm())
	}
	return nil
}
