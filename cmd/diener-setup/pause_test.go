package main

import (
	"strings"
	"testing"
)

// TestPauseErfolg: die Erfolgsmeldung ist die letzte Zeile — der Nutzer
// sieht sie, bevor das Fenster auf Enter schliesst.
func TestPauseErfolg(t *testing.T) {
	var out strings.Builder
	pause(0, strings.NewReader("\n"), &out)
	got := out.String()
	if !strings.Contains(got, "Installation erfolgreich") || !strings.Contains(got, "mit Enter schliessen") {
		t.Fatalf("Erfolgsmeldung fehlt: %q", got)
	}
	if strings.Contains(got, "Installationsfehler") {
		t.Fatalf("Fehlerwort bei Erfolg: %q", got)
	}
}

// TestPauseFehler: Exit-Code muss in der Meldung stehen.
func TestPauseFehler(t *testing.T) {
	var out strings.Builder
	pause(1, strings.NewReader("\n"), &out)
	got := out.String()
	if !strings.Contains(got, "Installationsfehler") || !strings.Contains(got, "Exit-Code 1") {
		t.Fatalf("Fehlermeldung fehlt: %q", got)
	}
}

// TestPauseEOF: skriptierter Aufruf ohne Konsole darf nicht haengen —
// EOF auf stdin bedeutet sofortige Rueckkehr.
func TestPauseEOF(t *testing.T) {
	var out strings.Builder
	pause(0, strings.NewReader(""), &out)
	// Erreichbar nur wenn ReadString an EOF endet.
	if !strings.Contains(out.String(), "Installation erfolgreich") {
		t.Fatalf("Meldung fehlt: %q", out.String())
	}
}
