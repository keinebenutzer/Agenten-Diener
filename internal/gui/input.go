package gui

// input.go — gemeinsamer Eingabe-Vertrag (plattformunabhängig):
// Button-Codes, Failsafe-Kante, Named-Keys-Tabellen für X11-Keysyms
// und Win32-VK-Codes, Modifikator-Zerlegung. Reine Logik, kein
// X11/Win32 — CPU-Gate-tauglich.
//
// Phase 2 des Treiber-Vertrags: Maus + Tastatur. Das Driver-Interface
// (gui.go) bekommt die fünf Eingabemethoden dazu; beide Treiber
// (x11.go, windows.go) implementieren alle.

import (
	"fmt"
	"strings"
)

// XTEST-Event-Typen (X11 Core-Protokoll).
const (
	xEvKeyPress      = 2
	xEvKeyRelease    = 3
	xEvButtonPress   = 4
	xEvButtonRelease = 5
	xEvMotionNotify  = 6
)

// X11-Button-Nummern (Detail-Feld bei ButtonPress/Release).
const (
	xButtonLeft       byte = 1
	xButtonMiddle     byte = 2
	xButtonRight      byte = 3
	xButtonScrollUp   byte = 4
	xButtonScrollDown byte = 5
)

// Failsafe-Kante: x <= 2 und y <= 2 (Kante 2,2 ist Ecke, 3,2 nicht).
const (
	failsafeEdgeMax = 2
)

// Keysyms (X11): Name -> Keysym-Nummer. Bewusst STARR wie der Rest des
// Diener-Typs — keine Mask-Mathematik, die Tabelle ISST die Wahrheit.
// Die vier Grundmodifikatoren plus eine kleine, benannte Navigations-
// und Editier-Menge; unbekannte Namen lehnt der Aufrufer laut ab
// (lookupNamedKeys), keine Vorab-Whitelist im Payload.
var namedKeys = map[string]uint32{
	// Modifier (links; rechts braucht kein Agent).
	"ctrl":    0xFFE3, // Control_L
	"shift":   0xFFE1, // Shift_L
	"alt":     0xFFE9, // Alt_L (Mod1)
	"super":   0xFFEB, // Super_L (Mod4)
	"ctrl_r":  0xFFE4, // Control_R
	"shift_r": 0xFFE2, // Shift_R
	"alt_r":   0xFFEA, // Alt_R (Mod1)
	"super_r": 0xFFEC, // Super_R (Mod4)
	// Zieltasten-Häufigkeiten.
	"enter":     0xFF0D, // Return
	"tab":       0xFF09,
	"esc":       0xFF1B,
	"space":     0x0020, // space-Zeichen: Keysym == Codepoint
	"backspace": 0xFF08,
	"delete":    0xFFFF,
	"insert":    0xFF63,
	"home":      0xFF50,
	"end":       0xFF57,
	"pageup":    0xFF55,
	"pagedown":  0xFF56,
	"up":        0xFF52,
	"down":      0xFF54,
	"left":      0xFF51,
	"right":     0xFF53,
	"f1":        0xFFBE, "f2": 0xFFBF, "f3": 0xFFC0, "f4": 0xFFC1,
	"f5": 0xFFC2, "f6": 0xFFC3, "f7": 0xFFC4, "f8": 0xFFC5,
	"f9": 0xFFC6, "f10": 0xFFC7, "f11": 0xFFC8, "f12": 0xFFC9,
}

// Win32 VK-Codes: Name -> VK (VirtualKey). Dieselben Namen wie
// namedKeys, damit der Agent pro Namen portabel bleibt.
var namedVK = map[string]uint32{
	"ctrl":      0x11, // VK_CONTROL
	"shift":     0x10, // VK_SHIFT
	"alt":       0x12, // VK_MENU
	"super":     0x5B, // VK_LWIN
	"ctrl_r":    0xA3, // VK_RCONTROL
	"shift_r":   0xA1, // VK_RSHIFT
	"alt_r":     0xA2, // VK_RMENU
	"super_r":   0x5C, // VK_RWIN
	"enter":     0x0D, // VK_RETURN
	"tab":       0x09,
	"esc":       0x1B,
	"space":     0x20,
	"backspace": 0x08,
	"delete":    0x2E,
	"insert":    0x2D,
	"home":      0x24,
	"end":       0x23,
	"pageup":    0x21,
	"pagedown":  0x22,
	"up":        0x26,
	"down":      0x28,
	"left":      0x25,
	"right":     0x27,
	"f1":        0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73,
	"f5": 0x74, "f6": 0x75, "f7": 0x76, "f8": 0x77,
	"f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
}

// ButtonCode mappt den Cap-Button-Namen auf die X11-Button-Nummer.
// Unbekannte Namen sind ein lauter Fehler mit dem bekannten Set.
func ButtonCode(name string) (byte, error) {
	switch name {
	case "left", "":
		return xButtonLeft, nil
	case "middle":
		return xButtonMiddle, nil
	case "right":
		return xButtonRight, nil
	}
	return 0, fmt.Errorf("unbekannter button %q — bekannt: left (Default), middle, right", name)
}

// FailsafeCorner meldet, ob (x, y) in der Failsafe-Ecke liegt
// (x <= 2 UND y <= 2): physische Maus dort oben links = Notaus.
// Bewusste Kantenkonvention: 2,2 ist Ecke; 3,2 ist nicht.
func FailsafeCorner(x, y int) bool {
	return x <= failsafeEdgeMax && y <= failsafeEdgeMax
}

// lookupNamedKeys liefert den Keysym zu einem Namen (X11).
func lookupNamedKeys(name string) (uint32, bool) {
	v, ok := namedKeys[name]
	return v, ok
}

// lookupNamedVK liefert den VK-Code zu einem Namen (Win32).
func lookupNamedVK(name string) (uint32, bool) {
	v, ok := namedVK[name]
	return v, ok
}

// targetKeysym loest eine Hotkey-Zieltaste auf (X11): erst die
// Named-Keys-Tabelle, dann Einzelrune — Keysym ≙ Unicode-Codepoint,
// dieselbe Regel wie TypeText. Der Contract nennt ["ctrl","s"] als
// Beispiel; Buchstaben sind Zieltasten, keine Fehler.
// Multi-Rune-Namen ohne Tabelleneintrag lehnen laut ab.
func targetKeysym(name string) (uint32, bool) {
	if v, ok := lookupNamedKeys(name); ok {
		return v, true
	}
	r := []rune(name)
	if len(r) == 1 && r[0] >= 0x20 {
		return uint32(r[0]), true
	}
	return 0, false
}

// targetVK ist das Win32-Gegenstück zu targetKeysym: Tabelle zuerst,
// dann Einzelrune = ASCIIUpper (Plan Task 7.4: „Buchstaben =
// ASCIIUpper").
func targetVK(name string) (uint32, bool) {
	if v, ok := lookupNamedVK(name); ok {
		return v, true
	}
	r := []rune(name)
	if len(r) == 1 && r[0] >= 0x20 {
		return uint32(toASCIIUpper(r[0])), true
	}
	return 0, false
}

// toASCIIUpper hebt einen Runenbuchstaben auf VK-Form (a-z -> A-Z,
// ä -> Ä); alles andere bleibt, wie es ist.
func toASCIIUpper(r rune) rune {
	u := []rune(strings.ToUpper(string(r)))
	if len(u) == 1 {
		return u[0]
	}
	return r
}

// keycodeRange ist ein halboffener Keycode-Bereich [first, first+n).
type keycodeRange struct {
	first int
	n     int
}

// keycodeChunks zerschneidet [minKC, maxKC] in Stuecke von hoechstens
// chunk Keycodes (GetKeyboardMapping-Replies sollen nicht ueber die
// 64-kB-Grenze laufen).
//
// Regression klapp (Livetest 30.12., Job 997/999): die alte
// Schleife zaehlte mit xproto.Keycode — das ist ein BYTE. Bei
// MinKeycode 8 / MaxKeycode 255 lief sie 8, 40, …, 232 und dann
// 232+32 = 264 mod 256 = 8 zurueck: Endlosschleife, der Diener
// feuerte GetKeyboardMapping im Minutentakt (110 % CPU) und jede
// TypeText-/Hotkey-Aktion haengte fuer immer. Deshalb zaehlt diese
// Funktion in int — der uint8-Cast passiert erst am Protokollaufruf.
func keycodeChunks(minKC, maxKC, chunk int) []keycodeRange {
	if chunk <= 0 {
		chunk = 32 // Schutz vor Teilung durch Null; 32 ist der bewaehrte Betrag
	}
	var out []keycodeRange
	for first := minKC; first <= maxKC; first += chunk {
		n := chunk
		if first+n-1 > maxKC {
			n = maxKC - first + 1
		}
		out = append(out, keycodeRange{first: first, n: n})
	}
	return out
}

// splitModifiers zerlegt eine keys-Sequenz in (Modifier, Zieltaste).
// Zieltaste = letzte Nicht-Modifier-Taste; Reihenfolge der Modifier
// bleibt wie angegeben. Leere keys-Elemente sind ein lauter Fehler —
// das ist Helfer-Arbeit, Validate hat nur Strings gezaehlt.
func splitModifiers(keys []string) (mods []string, target string, err error) {
	if len(keys) == 0 {
		return nil, "", fmt.Errorf("keys ist leer — mindestens eine Zieltaste noetig")
	}
	for _, k := range keys {
		if k == "" {
			return nil, "", fmt.Errorf("keys-Element ist leer")
		}
	}
	targets := make([]string, 0, len(keys))
	mods = make([]string, 0, len(keys))
	for _, k := range keys {
		if _, ok := modifierName(k); ok {
			mods = append(mods, k)
			continue
		}
		targets = append(targets, k)
	}
	if len(targets) == 0 {
		return nil, "", fmt.Errorf("keys enthaelt nur Modifier %v — keine Zieltaste uebrig", keys)
	}
	if len(targets) > 1 {
		return nil, "", fmt.Errorf("keys enthaelt %d Zieltasten %v — genau eine noetig (Modifier zuerst, dann die Zieltaste)", len(targets), targets)
	}
	return mods, targets[0], nil
}

// modifierName prüft, ob ein Name ein Modifikator ist.
func modifierName(name string) (string, bool) {
	switch name {
	case "ctrl", "ctrl_r", "shift", "shift_r", "alt", "alt_r", "super", "super_r":
		return name, true
	}
	return name, false
}

// isModifierName ist die kurze Form fuer Caller, die nur das Boolean
// brauchen (z. B. den Hotkey-Handler auf beiden Plattformen).
func isModifierName(name string) bool {
	_, ok := modifierName(name)
	return ok
}
