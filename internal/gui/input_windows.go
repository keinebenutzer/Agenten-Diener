//go:build windows

package gui

// input_windows.go — Win32-Eingabe (Phase 2): SetCursorPos für Move,
// SendInput (MOUSEINPUT/KEYBDINPUT) für Klick/Scroll/Type/Hotkey,
// Failsafe-Ecke als GetCursorPos-Poll (kein Event-Pumpe-Weg wie X11).
//
// Struct-Falle (dokumentiert): das INPUT-Union ist auf 64 Bit 40 Bytes;
// der Go-Struct-Spiegel braucht das explizite Mi.padding [8]byte,
// sonst schneidet SendInput ab. Absolute Koordinaten:
// MOUSEEVENTF_ABSOLUTE | MOUSEEVENTF_VIRTUALDESK, normiert über
// SM_CXVIRTUALSCREEN/SM_CYVIRTUALSCREEN (DPI-Hinweis: bei 125/150 %
// auf wintest MIVEN messen, nicht annehmen — Task 7.8).
//
// Session-0-Lage: wie Phase 1 dokumentiert — NSSM/LocalSystem = Session 0.

import (
	"fmt"
	"time"
	"unsafe"
)

var (
	procSetCursorPos      = user32.NewProc("SetCursorPos")
	procGetCursorPos      = user32.NewProc("GetCursorPos")
	procSendInput         = user32.NewProc("SendInput")
	procGetSystemMetricsV = user32.NewProc("GetSystemMetrics")
)

// Win32-Konstanten (nur was Phase 2 braucht).
const (
	// MOUSEINPUT-Flags.
	leftDown   uint32 = 0x0002
	leftUp     uint32 = 0x0004
	rightDown  uint32 = 0x0008
	rightUp    uint32 = 0x0010
	middleDown uint32 = 0x0020
	middleUp   uint32 = 0x0040
	wheel      uint32 = 0x0800

	// Absolute Koordinaten über den virtuellen Screen.
	mouseeventfAbsolute    uint32 = 0x8000
	mouseeventfVirtualDesk uint32 = 0x4000

	// KEYBDINPUT-Flags.
	keyeventfExtended uint32 = 0x0001
	keyeventfUnicode  uint32 = 0x0004
	keyeventfKeyup    uint32 = 0x0002

	// GetSystemMetrics Indizes.
	smCxVirtualScreen = 76
	smCyVirtualScreen = 77
	smXVirtualScreen  = 78
	smYVirtualScreen  = 79

	// Input-Masken.
	inputMouse    uint32 = 0
	inputKeyboard uint32 = 1

	// Failsafe-Poll-Intervall.
	failsafePollInterval = 50 * time.Millisecond
)

// MOUSEINPUT — exakter Spiegel (28 Bytes auf 64 Bit + 4 Padding).
type mouseInput struct {
	Dx          int32
	Dy          int32
	MouseData   uint32
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

// KEYBDINPUT — exakter Spiegel (20 Bytes auf 64 Bit + 4 Padding).
type keybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

// HARDWAREINPUT — nur für die Union-Größe.
type hardwareInput struct {
	UMsg    uint32
	WParamL uint16
	WParamH uint16
}

// inputUnion ist die Union des INPUT-Structs.
type inputUnion struct {
	Mi mouseInput
	Ki keybdInput
	Hi hardwareInput
}

// INPUT — 40 Bytes auf 64 Bit; exaktes Spiegel des C-Union.
// Die Falle: Mi und Ki ueberlappen sich in C bei Offset 8 — Go hat
// keine ueberlappenden Felder, ein sequenzielles `Mi; Ki` legte Ki
// bei Offset 40 ab (SendInput las dann leeres MOUSEINPUT fuer jede
// Taste) undtrieb die Struct-Groesse auf 64. Fix: nur Mi bleibt im
// Struct (Offset 8, 32 Bytes inkl. Polster = exakt 40 Gesamtgroesse),
// Ki wird per unsafe-Sicht auf denselben Offset geschrieben.
type input struct {
	Type    uint32
	Padding [4]byte
	Mi      mouseInput
}

// kiView liefert die Ki-Sicht auf ein input bei Offset 8 — der
// Mi/Ki-Union-Ueberlappung entsprechend.
func kiView(i *input) *keybdInput {
	return (*keybdInput)(unsafe.Pointer(uintptr(unsafe.Pointer(i)) + 8))
}

// win32InputMouse baut ein Input-Struct für eine Mausaktion.
func win32InputMouse(flags uint32, dx, dy int32) input {
	return input{
		Type: inputMouse,
		Mi: mouseInput{
			Dx:      dx,
			Dy:      dy,
			DwFlags: flags,
		},
	}
}

// win32InputWheel baut ein Wheel-Input (DwFlags = WHEEL, MouseData
// trägt das Delta — 120 pro Rasterzeile, Vorzeichen = Richtung).
func win32InputWheel(dx, dy, wheelDelta int32) input {
	return input{
		Type: inputMouse,
		Mi: mouseInput{
			Dx:        dx,
			Dy:        dy,
			MouseData: uint32(wheelDelta),
			DwFlags:   wheel,
		},
	}
}

// win32InputKey baut ein Input-Struct für eine Taste (VK).
func win32InputKey(vk uint16, keyup bool) input {
	flags := uint32(0)
	if keyup {
		flags |= keyeventfKeyup
	}
	// Erweiterte Tasten (right alt/ctrl etc.): Flag extended.
	if vk >= 0xA1 && vk <= 0xA5 {
		flags |= keyeventfExtended
	}
	in := input{Type: inputKeyboard}
	ki := kiView(&in)
	ki.WVk = vk
	ki.DwFlags = flags
	return in
}

// win32InputUnicode baut ein Input-Struct für einen UTF-16-Rune.
func win32InputUnicode(ch uint16, keyup bool) input {
	flags := keyeventfUnicode
	if keyup {
		flags |= keyeventfKeyup
	}
	in := input{Type: inputKeyboard}
	ki := kiView(&in)
	ki.WVk = ch
	ki.DwFlags = flags
	return in
}

// sendInput schickt INPUT-Arrays durch SendInput; Fehler ist laut.
func (d *win32Driver) sendInput(inputs []input) error {
	size := unsafe.Sizeof(inputs[0])
	n, _, err := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		size,
	)
	if int(n) != len(inputs) {
		return fmt.Errorf("SendInput schickte %d von %d Events: %w", int(n), len(inputs), err)
	}
	return nil
}

// absoluteCoords normiert Bildschirmkoordinaten auf den virtuellen
// Screen (0..65535) wie es MOUSEEVENTF_ABSOLUTE verlangt. Faellt
// SM_CXVIRTUALSCREEN auf 0 aus (LocalSystem in Session 0 kennt den
// virtuellen Screen nicht), wird der normale Screen als Nenner
// genommen — rohe Pixel mit ABSOLUTE-Flag waeren sonst eine
// Position im 0..65535-Raum.
func absoluteCoords(x, y int) (int32, int32) {
	vw, _, _ := procGetSystemMetricsV.Call(smCxVirtualScreen)
	vh, _, _ := procGetSystemMetricsV.Call(smCyVirtualScreen)
	if vw == 0 || vh == 0 {
		vw, _, _ = procGetSystemMetricsV.Call(smCxScreen)
		vh, _, _ = procGetSystemMetricsV.Call(smCyScreen)
	}
	if vw == 0 || vh == 0 {
		return int32(x), int32(y) // Fallback: keine Normierung
	}
	nx := int32((int64(x) * 65536) / int64(vw))
	ny := int32((int64(y) * 65536) / int64(vh))
	return nx, ny
}

// MouseMove: SetCursorPos (absolute Bildschirmkoordinaten).
func (d *win32Driver) MouseMove(x, y int) error {
	if err := d.failsafePoll(); err != nil {
		return err
	}
	r1, _, err := procSetCursorPos.Call(uintptr(x), uintptr(y))
	if r1 == 0 {
		return fmt.Errorf("SetCursorPos(%d, %d) fehlgeschlagen: %w", x, y, err)
	}
	return nil
}

// MouseClick: Move + 1× oder 2× Press/Release-Paare. Die Flags
// tragen MOUSEEVENTF_ABSOLUTE|VIRTUALDESK — ohne die beiden liest
// SendInput dx/dy als RELATIVE Sprungpaare (0..65535 = der Cursor
// fliegt von der Karte).
func (d *win32Driver) MouseClick(x, y int, button string, double bool) error {
	flagsDown, flagsUp, err := buttonFlags(button)
	if err != nil {
		return fmt.Errorf("gui_mouse: %w", err)
	}
	flagsDown |= mouseeventfAbsolute | mouseeventfVirtualDesk
	flagsUp |= mouseeventfAbsolute | mouseeventfVirtualDesk
	nx, ny := absoluteCoords(x, y)
	if err := d.MouseMove(x, y); err != nil {
		return err
	}
	paare := 1
	if double {
		paare = 2
	}
	for i := 0; i < paare; i++ {
		if err := d.sendInput([]input{win32InputMouse(flagsDown, nx, ny)}); err != nil {
			return err
		}
		if err := d.sendInput([]input{win32InputMouse(flagsUp, nx, ny)}); err != nil {
			return err
		}
	}
	return nil
}

// MouseScroll: Move + |delta|× WHEEL-Events.
func (d *win32Driver) MouseScroll(x, y int, delta int) error {
	if delta == 0 {
		return fmt.Errorf("gui_mouse scroll: delta ist 0 — nichts zu scrollen")
	}
	if err := d.MouseMove(x, y); err != nil {
		return err
	}
	n := delta
	if n < 0 {
		n = -n
	}
	wheelDelta := int32(120)
	if delta < 0 {
		wheelDelta = -120
	}
	for i := 0; i < n; i++ {
		if err := d.sendInput([]input{win32InputWheel(0, 0, wheelDelta)}); err != nil {
			return err
		}
	}
	return nil
}

// TypeText: KEYBDINPUT + KEYEVENTF_UNICODE pro UTF-16-Einheit.
func (d *win32Driver) TypeText(text string) error {
	if err := d.failsafePoll(); err != nil {
		return err
	}
	inputs := make([]input, 0, len(text)*2)
	for _, r := range text {
		if r == '\n' {
			r = '\r'
		}
		// Surrogatpaare für außerhalb-BMP.
		if r > 0xFFFF {
			hi := uint16(0xD800 + ((r - 0x10000) >> 10))
			lo := uint16(0xDC00 + ((r - 0x10000) & 0x3FF))
			inputs = append(inputs, win32InputUnicode(hi, false), win32InputUnicode(lo, false))
			continue
		}
		inputs = append(inputs, win32InputUnicode(uint16(r), false), win32InputUnicode(uint16(r), true))
	}
	if len(inputs) == 0 {
		return nil
	}
	return d.sendInput(inputs)
}

// Hotkey: VK-Tabelle + KEYEVENTF_KEYUP-Reihenfolge wie Task 2.7.
func (d *win32Driver) Hotkey(keys []string) error {
	mods, target, err := splitModifiers(keys)
	if err != nil {
		return fmt.Errorf("gui_keyboard hotkey: %w", err)
	}
	targetVK, ok := targetVK(target)
	if !ok {
		return fmt.Errorf("gui_keyboard hotkey: Zieltaste %q ist weder Modifikator noch in der Named-VK-Tabelle und auch kein Einzelzeichen", target)
	}
	targetVK16 := uint16(targetVK)
	modVKs := make([]uint16, 0, len(mods))
	for _, m := range mods {
		vk, ok := lookupNamedVK(m)
		if !ok {
			return fmt.Errorf("gui_keyboard hotkey: Modifikator %q nicht in der Named-VK-Tabelle", m)
		}
		modVKs = append(modVKs, uint16(vk))
	}
	inputs := make([]input, 0, len(mods)*2+2)
	for _, vk := range modVKs {
		inputs = append(inputs, win32InputKey(vk, false))
	}
	inputs = append(inputs, win32InputKey(targetVK16, false), win32InputKey(targetVK16, true))
	for i := len(modVKs) - 1; i >= 0; i-- {
		inputs = append(inputs, win32InputKey(modVKs[i], true))
	}
	return d.sendInput(inputs)
}

// buttonFlags mappt den Cap-Button-Namen auf Win32-Flags.
func buttonFlags(button string) (down, up uint32, err error) {
	switch button {
	case "left", "":
		return leftDown, leftUp, nil
	case "middle":
		return middleDown, middleUp, nil
	case "right":
		return rightDown, rightUp, nil
	}
	return 0, 0, fmt.Errorf("unbekannter button %q — bekannt: left (Default), middle, right", button)
}

// ---- Failsafe-Ecke (Windows: Poll, kein Event-Pumpe) ----

// point ist ein Win32 POINT (für GetCursorPos).
type point struct {
	X, Y int32
}

// failsafePoll prüft den Cursor-Poll (vor und während der Aktion).
// GetCursorPos kann legit FAILen: kein Cursor-Objekt auf dem Desktop
// (Headless/Session-0-Dienst) oder Cursor auf einem fremden Desktop.
// Dann gibt es nichts zu polen — die Ecke ist nicht erkennbar, nicht
// verletzt. Der Poll-Wächter (startFailsafeWatch) macht seit Hauseingabe
// dasselbe (continue); hier war es ein harter Fehler und blockierte
// JEDE Eingabe-Aktion auf Session-0-Hosts (Befund wintest 30.12.,
// Task 7.7). Fix: got==0 => Eck-Check übersprungen, Aktion läuft weiter.
func (d *win32Driver) failsafePoll() error {
	var p point
	got, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	if got == 0 {
		return d.failsafeHitError()
	}
	if FailsafeCorner(int(p.X), int(p.Y)) {
		return fmt.Errorf("interrupted: Failsafe-Ecke (x<=2, y<=2) erreicht — Maus in der Ecke, Aktion abgebrochen")
	}
	return d.failsafeHitError()
}

// failsafeHitError meldet das Cancel-Flag des Watchers, falls gesetzt.
func (d *win32Driver) failsafeHitError() error {
	d.failsafeMu.Lock()
	hit := d.failsafeHit
	d.failsafeMu.Unlock()
	if hit {
		return fmt.Errorf("interrupted: Failsafe-Ecke (x<=2, y<=2) erreicht — Maus in der Ecke, Aktion abgebrochen")
	}
	return nil
}

// failsafeWatch startet den Poll-Wächter (wie X11: Goroutine + Flag).
// Windows hat keine MotionNotify-Events — der Poll läuft alle
// failsafePollInterval und setzt das Cancel-Flag.
func (d *win32Driver) startFailsafeWatch() {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	if d.failsafeOn {
		return
	}
	d.failsafeOn = true
	d.failsafeStop = make(chan struct{})
	go func(stop chan struct{}) {
		tick := time.NewTicker(failsafePollInterval)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				var p point
				got, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
				if got == 0 {
					continue
				}
				if FailsafeCorner(int(p.X), int(p.Y)) {
					d.failsafeMu.Lock()
					d.failsafeHit = true
					d.failsafeMu.Unlock()
					return
				}
			}
		}
	}(d.failsafeStop)
}
