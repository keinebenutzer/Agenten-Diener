//go:build linux

package gui

// input_x11_test.go — Linux-seitige Treibertests: der Failsafe-Flag
// wird vom x11Driver getragen, deshalb lebt dieser Test hier und
// nicht in input_test.go (reine, plattformfreie Logik).

import (
	"strings"
	"testing"
)

func TestFailsafeAbortsLangeAktionen(t *testing.T) {
	// Der Treiber wird pro Job geoeffnet (gui.New in den Caps) —
	// Pumpe und Flag leben nur im laufenden Job. Eine Ecke zwischen
	// zwei Jobs koennte der Pumpe unsichtbar bleiben; deshalb
	// pruefen TypeText pro Rune und MouseScroll pro Schritt NEU.
	// Der Abbruch mitten im Lauf wird auf klapp live bewiesen
	// (xdotool mousemove 2 2 im Lauf eines langen Typ-Laufs);
	// hier werden Erst-Check und Fehlerform gepinnt.
	d := &x11Driver{}
	d.failsafeHit = true
	err := d.TypeText("hallo welt, das ist ein langer Text")
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("TypeText mit gesetztem Flag = %v, erwartet interrupted-Fehler", err)
	}
	err = d.MouseScroll(960, 540, -3)
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("MouseScroll mit gesetztem Flag = %v, erwartet interrupted-Fehler", err)
	}
}
