package caps

import (
	"path/filepath"
	"strings"
)

// interpreterPrefixWindows: Auf Windows gibt es kein Exec-Bit (Go
// meldet dort Mode 0666 fuer alles) — die Endung waehlt den
// Interpreter (Spec 9). Plattformneutral aufgeschrieben, damit die
// Regel auf Linux testbar ist.
func interpreterPrefixWindows(p string) []string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".ps1":
		return []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", p}
	case ".cmd", ".bat":
		return []string{"cmd.exe", "/C", p}
	default:
		return []string{p}
	}
}
