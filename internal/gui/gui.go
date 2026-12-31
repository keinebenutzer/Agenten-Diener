// Package gui liefert die Desktop-Screenshot-Treiber fuer die
// Capability gui_screenshot. Grundsatz: der Diener bleibt starr —
// er sieht und greift ein, die Intelligenz sitzt beim Agenten.
// Phase 1: nur Screenshot, nur Monitor 0, X11 (linux) und Win32
// (windows), beide ohne CGo.
package gui

import (
	"image"
)

// Rect ist ein Ausschnitt in Bildpunkten.
type Rect struct {
	X, Y   int
	Width  int
	Height int
}

// DriverInfo beschreibt, worueber der Treiber verbunden ist und was
// er sieht. Via meldet, ob DISPLAY/XAUTHORITY (bzw. Pendant) aus der
// Daemon-Env kamen ("env") oder aus Defaults ermittelt wurden
// ("default") — Stille-Umwege sind hier verboten.
type DriverInfo struct {
	Display string `json:"display"`
	Auth    string `json:"auth,omitempty"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Via     string `json:"via"`
}

// Driver ist das gemeinsame Interface aller Plattformen. Phase 2:
// Eingabe. Beide Treiber (X11, Win32) implementieren ALLE Methoden —
// kein Capability-Check zur Laufzeit; ein Treiber ohne Eingabe ist ein
// lauter Build-/Runtime-Fehler pro Methode (Hausregel: kein stiller
// Fallback).
type Driver interface {
	// Screenshot liefert das Bild; region == nil bedeutet Vollbild.
	Screenshot(region *Rect) (*image.RGBA, error)
	// Info nennt Bildschirmgroesse und Verbindungsart.
	Info() DriverInfo
	// Close gibt die Verbindung frei.
	Close() error

	// MouseMove setzt den Zeiger auf (x, y) — absolute Bildschirm-
	// koordinaten, Monitor 0.
	MouseMove(x, y int) error
	// MouseClick klickt: Move auf (x, y), dann 1× (double == false)
	// oder 2× ButtonPress/Release-Paare. button: left/middle/right.
	MouseClick(x, y int, button string, double bool) error
	// MouseScroll scrollt an (x, y) um delta Rasterzeilen; >0 hoch,
	// <0 runter (Betrag zählt, Vorzeichen waehlt den Button).
	MouseScroll(x, y int, delta int) error
	// TypeText tippt text zeichenweise.
	TypeText(text string) error
	// Hotkey drueckt eine Tastenkombination (z. B. ["ctrl","s"]).
	Hotkey(keys []string) error
}

// New waehlt den Plattform-Treiber (build-gepatcht ueber
// newPlatformDriver in driver_linux.go / driver_windows.go).
func New() (Driver, error) {
	return newPlatformDriver()
}

// isUniformFrame prüft, OBUEB alle abgetasteten Pixel identisch sind.
// Ein uniformes Bild ist das Silent-Fehler-Zeichen von Compositing-
// oder Session-0-Problemen: der Daemon darf es NICHT als Erfolg
// durchreichen, sondern muss laut scheitern. samples = Kante des
// Abtastgitters (gedeckelt, damit 4K nicht jede Zelle liest);
// ein Bild mit 0 Flaeche gilt als uniform (nichts zu sehen = nichts).
func isUniformFrame(img *image.RGBA, samples int) bool {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return true
	}
	if samples < 2 {
		samples = 2
	}
	if samples > 64 {
		samples = 64
	}
	// Gitterpunkte: xi läuft ueber [0, samples-1], Pixelindex wird
	// linear interpoliert — der erste Treffer ist das Referenzpixel.
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	for xi := 0; xi < samples; xi++ {
		px := b.Min.X + xi*(w-1)/(samples-1)
		for yi := 0; yi < samples; yi++ {
			py := b.Min.Y + yi*(h-1)/(samples-1)
			if img.RGBAAt(px, py) != first {
				return false
			}
		}
	}
	return true
}

// uniformSamples ist die Gitterkante fuer das Blackframe-Gate.
const uniformSamples = 64

// isUniform nutzt die Standard-Gitterkante.
func isUniform(img *image.RGBA) bool {
	return isUniformFrame(img, uniformSamples)
}

// IsUniform ist der exportierte Blackframe-Check fuer Caller ausserhalb
// des Pakets (caps/gui_screenshot).
func IsUniform(img *image.RGBA) bool {
	return isUniform(img)
}
