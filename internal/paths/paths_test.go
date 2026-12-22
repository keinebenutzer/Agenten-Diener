package paths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpandTildeLeadingOnly(t *testing.T) {
	const home = "/home/user"
	tests := []struct {
		name, in, want string
	}{
		{"tilde slash wird expandiert", "~/a", filepath.Join(home, "a")},
		{"tilde allein wird zum home", "~", home},
		{"tilde mitten im pfad bleibt unveraendert", "x/~/a", "x/~/a"},
		{"absoluter pfad bleibt unveraendert", "/etc/passwd", "/etc/passwd"},
		{"relativer pfad bleibt unveraendert", "relative/x", "relative/x"},
		{"verschachtelter tilde pfad", "~/a/b/c", filepath.Join(home, "a/b/c")},
		{"leerer pfad bleibt leer", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExpandTilde(tc.in, home); got != tc.want {
				t.Errorf("ExpandTilde(%q, %q) = %q, erwartet %q", tc.in, home, got, tc.want)
			}
		})
	}
}

func TestValidateRejectsOutside(t *testing.T) {
	// home spielt die Rolle von /home/user, outside die von /etc bzw.
	// einem Ort ausserhalb aller Wurzeln.
	home := t.TempDir()
	outside := t.TempDir()
	otherRoot := t.TempDir()

	// Symlink in home, der nach aussen zeigt (Escape-Versuch).
	if err := os.Symlink(outside, filepath.Join(home, "link")); err != nil {
		t.Fatalf("Symlink anlegen: %v", err)
	}
	// Echter Unterordner in home plus Alias-Symlink darauf (gfuhrter Fall).
	realDir := filepath.Join(home, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatalf("Unterordner anlegen: %v", err)
	}
	if err := os.Symlink(realDir, filepath.Join(home, "alias")); err != nil {
		t.Fatalf("Alias-Symlink anlegen: %v", err)
	}

	roots := []string{home, otherRoot}

	t.Run("pfad ausserhalb aller wurzeln", func(t *testing.T) {
		p := filepath.Join(outside, "passwd")
		err := ValidateAgainstRoots(p, roots)
		if err == nil {
			t.Fatalf("ValidateAgainstRoots(%q, %v) = nil, erwartet Fehler", p, roots)
		}
		if !strings.Contains(err.Error(), p) {
			t.Errorf("Fehlermeldung nennt den pfad nicht: %q", err.Error())
		}
	})

	t.Run("nicht existierender rest unterhalb der wurzel ist erlaubt", func(t *testing.T) {
		p := filepath.Join(home, "Machen", "x")
		if err := ValidateAgainstRoots(p, roots); err != nil {
			t.Errorf("ValidateAgainstRoots(%q, %v) = %v, erwartet nil", p, roots, err)
		}
	})

	t.Run("symlink escape ueber dotdot", func(t *testing.T) {
		// Bewusst NICHT mit filepath.Join gebaut: Join wuerde das
		// lexikalische .. vor der Symlink-Aufloesung schon glattbuegeln.
		p := home + "/link/../../etc"
		err := ValidateAgainstRoots(p, roots)
		if err == nil {
			t.Fatalf("ValidateAgainstRoots(%q, %v) = nil, erwartet Fehler", p, roots)
		}
		if !strings.Contains(err.Error(), p) {
			t.Errorf("Fehlermeldung nennt den pfad nicht: %q", err.Error())
		}
	})

	t.Run("symlink escape direkt", func(t *testing.T) {
		p := filepath.Join(home, "link", "passwd")
		err := ValidateAgainstRoots(p, roots)
		if err == nil {
			t.Fatalf("ValidateAgainstRoots(%q, %v) = nil, erwartet Fehler", p, roots)
		}
	})

	t.Run("symlink nach innen ist erlaubt", func(t *testing.T) {
		p := filepath.Join(home, "alias", "datei")
		if err := ValidateAgainstRoots(p, roots); err != nil {
			t.Errorf("ValidateAgainstRoots(%q, %v) = %v, erwartet nil", p, roots, err)
		}
	})

	t.Run("pfad genau auf der wurzel ist erlaubt", func(t *testing.T) {
		if err := ValidateAgainstRoots(home, roots); err != nil {
			t.Errorf("ValidateAgainstRoots(%q, %v) = %v, erwartet nil", home, roots, err)
		}
	})

	t.Run("geschwisterpraefix wird nicht als unterordnung verwechselt", func(t *testing.T) {
		p := home + "_evil/sub"
		if err := ValidateAgainstRoots(p, roots); err == nil {
			t.Errorf("ValidateAgainstRoots(%q, %v) = nil, erwartet Fehler (Praefix-Treffe)", p, roots)
		}
	})

	t.Run("leere wursten Liste lehnt ab", func(t *testing.T) {
		if err := ValidateAgainstRoots(filepath.Join(home, "x"), nil); err == nil {
			t.Error("ValidateAgainstRoots ohne Wurzeln = nil, erwartet Fehler")
		}
	})

	t.Run("leerer pfad lehnt ab", func(t *testing.T) {
		if err := ValidateAgainstRoots("", roots); err == nil {
			t.Error("ValidateAgainstRoots mit leerem pfad = nil, erwartet Fehler")
		}
	})
}

// TestIsUnderCaseInsensitive: Windows-Volumina und -Namen sind
// case-insensitive — C:\Users und c:\users sind dieselbe Wurzel.
func TestIsUnderCaseInsensitive(t *testing.T) {
	if !isUnder(`C:\Users\x`, `c:\users\X`, true) {
		t.Error("case-insensitive: C:\\Users\\x muss unter c:\\users\\X liegen")
	}
	if isUnder(`C:\Users\x`, `c:\users\X`, false) {
		t.Error("case-sensitiv (Linux-Regel): unterschiedliche Schreibweisen duerfen nicht matchen")
	}
	if !isUnder(`C:\Users\x\a`, `c:\users`, true) {
		t.Error("tieferer Pfad muss unter der Wurzel liegen")
	}
	if isUnder(`C:\UsersX\a`, `c:\users`, true) {
		t.Error("Praefix-Taeuschung (UsersX) darf nicht durchgehen")
	}
}

// TestUNCAbgelehnt: UNC-Pfade (\\server\share) sind bis auf Weiteres
// laut abgelehnt — auch gegen eine gleichnamige erlaubte Wurzel.
// Netzfreigaben fuehren an der root-Chroot-Garantie vorbei.
func TestUNCAbgelehnt(t *testing.T) {
	err := ValidateAgainstRoots(`\\server\share\datei.txt`, []string{`\\server\share`})
	if err == nil || !strings.Contains(err.Error(), "UNC") {
		t.Errorf("UNC-Pfad muss mit UNC-Begruendung abgelehnt werden, kam: %v", err)
	}
	err = ValidateAgainstRoots(`C:\x`, []string{`\\server\share`})
	if err == nil || !strings.Contains(err.Error(), "UNC") {
		t.Errorf("UNC-Wurzel muss laut als konfigurationsfehler abgelehnt werden, kam: %v", err)
	}
}
