// Package paths liefert Pfad-Expansions- und Validierungshelfer fuer den
// Agenten-Diener. Grundsatz: laute Fehler, keine versteckten Fallbacks —
// Fehlermeldungen nennen den konkreten Pfad.
package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ExpandTilde ersetzt ein fuehrendes "~" bzw. "~/..." am Pfadanfang durch
// home. Tilde mitten im Pfad ("x/~/a") bleibt unveraendert — das OS loest
// ~ ohnehin nie auf, und eine halbe Expansion waere ein versteckter Bug.
func ExpandTilde(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// ValidateAgainstRoots prueft, ob p unter einer der erlaubten Wurzeln
// liegt. Vor dem Vergleich werden Symlinks auf geloest (EvalSymlinks),
// damit ein Escape wie "root/link/../../etc" nicht durchgeht. Nicht
// existierende Pfadenden werden an der naechst existierenden Vorfahren
// resolved und lexikal angehaengt — ein nicht existierter Pfad kann
// nicht nach aussen zeigen.
func ValidateAgainstRoots(p string, roots []string) error {
	if p == "" {
		return fmt.Errorf("pfad ist leer — kein gueltiger pfad zum validieren")
	}
	if len(roots) == 0 {
		return fmt.Errorf("pfad %q: keine allowed_roots konfiguriert — alles wird abgelehnt", p)
	}
	// UNC (\\server\share) ist bis auf Weiteres laut abgelehnt:
	// Netzfreigaben liegen ausserhalb jeder lokalen root-Garantie,
	// und case-/Volume-Semantik ueber das Netz ist nicht beweisbar.
	if isUNC(p) {
		return fmt.Errorf("pfad %q: UNC-Pfade (\\\\server\\share) sind bis auf Weiteres abgelehnt", p)
	}
	for _, root := range roots {
		if isUNC(root) {
			return fmt.Errorf("pfad %q gegen wurzel %q nicht pruefbar: UNC-Wurzeln sind bis auf Weiteres abgelehnt", p, root)
		}
	}

	resolved, err := resolve(p)
	if err != nil {
		return fmt.Errorf("pfad %q nicht aufloesbar: %w", p, err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return fmt.Errorf("pfad %q nicht absolutierbar: %w", p, err)
	}

	for _, root := range roots {
		rootResolved, err := resolveRoot(root)
		if err != nil {
			return fmt.Errorf("pfad %q gegen wurzel %q nicht pruefbar: %w", p, root, err)
		}
		if isUnder(resolved, rootResolved, runtime.GOOS == "windows") {
			return nil
		}
	}
	return fmt.Errorf("pfad %q (aufgeloest: %q) liegt ausserhalb der erlaubten wurzeln %v", p, resolved, roots)
}

// resolve loest Symlinks auf. Existiert der Pfad (komplett oder mit
// nicht-existierendem Ende) nicht direkt, wird die naechst existierende
// Vorfahre aufgelöst und der Rest lexikal angehaengt.
func resolve(p string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved, nil
	}
	// Ende fehlt: existierenden Vorfahr suchen und Ende lexikal anhaengen.
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(abs)
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			rest, err := filepath.Rel(dir, abs)
			if err != nil {
				return "", err
			}
			if rest == "." {
				return resolved, nil
			}
			return filepath.Join(resolved, rest), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("weder %q noch ein Vorfahr ist aufloesbar", p)
		}
		dir = parent
	}
}

// resolveRoot absolutiert und resolved eine Wurzel; fehlt sie, wird nur
// absolutiert (Vergleich bleibt lexikal moeglich).
func resolveRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

// isUNC erkennt UNC-Pfade (\\server\share\...). Auf Windows sind das
// Netzfreigaben; die Regel gilt platformuebergreifend, damit dieselbe
// Config auf beiden Welten gleich streng ist.
func isUNC(p string) bool {
	return strings.HasPrefix(p, `\\`)
}

// isUnder meldet true, wenn child gleich parent ist oder unterhalb liegt.
// caseInsensitive=true (Windows) vergleicht Volumina und Namen
// gross/klein-egal — C:\Users und c:\users sind dieselbe Wurzel.
func isUnder(child, parent string, caseInsensitive bool) bool {
	sep := string(os.PathSeparator)
	if caseInsensitive {
		// Windows-Normalisierung: Volumina/Namen gross/klein-egal und
		// beide Separatoren akzeptabel — alles auf \ bringen.
		child = strings.ToLower(strings.ReplaceAll(child, "/", `\`))
		parent = strings.ToLower(strings.ReplaceAll(parent, "/", `\`))
		sep = `\`
	}
	if child == parent {
		return true
	}
	if parent == sep {
		return filepath.IsAbs(child)
	}
	return strings.HasPrefix(child, parent+sep)
}
