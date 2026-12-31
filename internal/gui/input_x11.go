//go:build linux

package gui

// input_x11.go — X11-Eingabe (Phase 2): XTEST-FakeInput für
// Move/Klick/Scroll, Keysym→Keycode für Text und Hotkeys,
// Failsafe-Ecke über XQueryPointer-Polling im 2-ms-Takt.
//
// Grundsatz: der Treiber bleibt starr — Move = FakeInput
// MotionNotify, Klick = Move + ButtonPress/Release-Paare, Scroll =
// |delta|× Button-4/5-Paare, Text = Keysym ≙ Unicode-Codepoint,
// Hotkey = Modifier-down → Zieltaste-down → Zieltaste-up →
// Modifier-up. Kein Mask-Mathematik-Weg.

import (
	"fmt"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// XTEST-Init: einmal pro Verbindung, Fehler ist laut.
func (d *x11Driver) initXTEST() error {
	if _, ok := d.conn.Extensions["XTEST"]; ok {
		return nil
	}
	if err := xtest.Init(d.conn); err != nil {
		return fmt.Errorf("XTEST-Extension nicht verfügbar (xtest.Init): %w — Eingabe braucht XTEST (X-Extension 'XTEST', im Server fast immer dabei)", err)
	}
	return nil
}

// fakeInput schickt EINEN XTEST-Event und prüft ihn laut.
func (d *x11Driver) fakeInput(typ, detail byte, rootX, rootY int16) error {
	cook := xtest.FakeInputChecked(d.conn, typ, detail, uint32(xproto.TimeCurrentTime), d.root, rootX, rootY, 0)
	if err := cook.Check(); err != nil {
		return fmt.Errorf("XTEST FakeInput Type=%d Detail=%d (%d,%d): %w", typ, detail, rootX, rootY, err)
	}
	return nil
}

// MouseMove setzt den Zeiger per MotionNotify.
func (d *x11Driver) MouseMove(x, y int) error {
	if err := d.failsafeCheck(); err != nil {
		return err
	}
	return d.fakeInput(xEvMotionNotify, 0, int16(x), int16(y))
}

// MouseClick: Move + 1× oder 2× Press/Release-Paare (ohne Sleep —
// XTEST-Paare sind diskret genug; wenn klapp es als zwei Einzelklicks
// sieht, ist Doppelklick-Timing ein nachträglicher Task).
func (d *x11Driver) MouseClick(x, y int, button string, double bool) error {
	btn, err := ButtonCode(button)
	if err != nil {
		return fmt.Errorf("gui_mouse: %w", err)
	}
	if err := d.failsafeCheck(); err != nil {
		return err
	}
	if err := d.fakeInput(xEvMotionNotify, 0, int16(x), int16(y)); err != nil {
		return err
	}
	paare := 1
	if double {
		paare = 2
	}
	for i := 0; i < paare; i++ {
		if err := d.fakeInput(xEvButtonPress, btn, int16(x), int16(y)); err != nil {
			return err
		}
		if err := d.fakeInput(xEvButtonRelease, btn, int16(x), int16(y)); err != nil {
			return err
		}
	}
	return nil
}

// MouseScroll: Move + |delta|× Button 4 (hoch) / 5 (runter)
// Press+Release-Paare.
func (d *x11Driver) MouseScroll(x, y int, delta int) error {
	if delta == 0 {
		return fmt.Errorf("gui_mouse scroll: delta ist 0 — nichts zu scrollen")
	}
	btn := xButtonScrollDown
	if delta > 0 {
		btn = xButtonScrollUp
	}
	if err := d.failsafeCheck(); err != nil {
		return err
	}
	if err := d.fakeInput(xEvMotionNotify, 0, int16(x), int16(y)); err != nil {
		return err
	}
	n := delta
	if n < 0 {
		n = -n
	}
	for i := 0; i < n; i++ {
		// Failsafe pro Schritt: ein langer Scroll muss abbruchbar
		// sein, wenn die physische Maus während des Laufs die Ecke
		// erreicht (Pumpen leben nur im laufenden Job).
		if err := d.failsafeCheck(); err != nil {
			return err
		}
		if err := d.fakeInput(xEvButtonPress, btn, int16(x), int16(y)); err != nil {
			return err
		}
		if err := d.fakeInput(xEvButtonRelease, btn, int16(x), int16(y)); err != nil {
			return err
		}
	}
	return nil
}

// TypeText tippt pro Rune. Keysym ≙ Unicode-Codepoint (lateinischer
// Block; deutsche Umlaute abgedeckt). Fehlt der Keycode auf dieser
// Tastatur, ist es ein lauter Fehler mit dem konkreten Rune — Helfer,
// nicht Pförtner.
func (d *x11Driver) TypeText(text string) error {
	if err := d.failsafeCheck(); err != nil {
		return err
	}
	for _, r := range text {
		// Failsafe pro Rune: ein langer Text muss abbruchbar sein,
		// wenn die physische Maus während des Laufs die Ecke
		// erreicht (die Pumpe lebt nur im laufenden Job — der
		// Treiber wird pro Job geoeffnet und danach geschlossen).
		if err := d.failsafeCheck(); err != nil {
			return err
		}
		if r == '\n' {
			r = '\r' // Return-Zeile wie enter-Taste
		}
		keysym := uint32(r)
		kc, err := d.keycodeForKeysym(keysym)
		if err != nil {
			return fmt.Errorf("gui_keyboard type: %w", err)
		}
		if err := d.keyEvent(xEvKeyPress, kc); err != nil {
			return err
		}
		if err := d.keyEvent(xEvKeyRelease, kc); err != nil {
			return err
		}
	}
	return nil
}

// Hotkey: Modifier nach unten, Zieltaste nach unten/up, Modifier nach
// oben — reine FakeInput-Sequenz.
func (d *x11Driver) Hotkey(keys []string) error {
	mods, target, err := splitModifiers(keys)
	if err != nil {
		return fmt.Errorf("gui_keyboard hotkey: %w", err)
	}
	targetKeysym, ok := targetKeysym(target)
	if !ok {
		return fmt.Errorf("gui_keyboard hotkey: Zieltaste %q ist weder Modifikator noch in der Named-Keys-Tabelle (ctrl/shift/alt/super, enter/tab/esc/space/backspace/delete/…) und auch kein Einzelzeichen", target)
	}
	targetKC, err := d.keycodeForKeysym(targetKeysym)
	if err != nil {
		return fmt.Errorf("gui_keyboard hotkey: %w", err)
	}
	// Modifier-Keysym→Keycode vorab auflösen (lauter Fehler bei
	// fehlendem Codepoint, bevor irgendetwas gedrückt wird).
	modKCs := make([]xproto.Keycode, 0, len(mods))
	for _, m := range mods {
		ks, ok := lookupNamedKeys(m)
		if !ok {
			return fmt.Errorf("gui_keyboard hotkey: Modifikator %q nicht in der Named-Keys-Tabelle", m)
		}
		kc, err := d.keycodeForKeysym(ks)
		if err != nil {
			return fmt.Errorf("gui_keyboard hotkey: Modifikator %q: %w", m, err)
		}
		modKCs = append(modKCs, kc)
	}
	for _, kc := range modKCs {
		if err := d.keyEvent(xEvKeyPress, kc); err != nil {
			return err
		}
	}
	if err := d.keyEvent(xEvKeyPress, targetKC); err != nil {
		return err
	}
	if err := d.keyEvent(xEvKeyRelease, targetKC); err != nil {
		return err
	}
	for i := len(modKCs) - 1; i >= 0; i-- {
		if err := d.keyEvent(xEvKeyRelease, modKCs[i]); err != nil {
			return err
		}
	}
	return nil
}

// keyEvent drückt/lässt EINEN Keycode los (Detail = Keycode).
func (d *x11Driver) keyEvent(typ byte, kc xproto.Keycode) error {
	cook := xtest.FakeInputChecked(d.conn, typ, byte(kc), uint32(xproto.TimeCurrentTime), d.root, 0, 0, 0)
	if err := cook.Check(); err != nil {
		name := "Key"
		if typ == xEvKeyPress {
			name = "KeyDown"
		} else {
			name = "KeyUp"
		}
		return fmt.Errorf("XTEST %s Keycode=%d: %w", name, kc, err)
	}
	return nil
}

// keycodeForKeysym mappt ein Keysym einmalig auf seinen Keycode
// (Tabelle gecached; bei doppeltem Keysym gewinnt der KLEINERE
// Keycode — Determinismus vor Nachvollziehbarkeit des Server-
// Sortierens; dokumentierte Wahl im Commit).
func (d *x11Driver) keycodeForKeysym(keysym uint32) (xproto.Keycode, error) {
	d.keyMapOnce.Do(func() {
		d.keysymToKeycode, d.keyMapErr = d.buildKeysymMap()
	})
	if d.keyMapErr != nil {
		return 0, d.keyMapErr
	}
	kc, ok := d.keysymToKeycode[keysym]
	if !ok {
		return 0, fmt.Errorf("Rune %q (U+%04X, Keysym %#x) hat keinen Keycode auf dieser Tastatur", rune(keysym), keysym, keysym)
	}
	return kc, nil
}

// buildKeysymMap liest die Tastaturbelegung ein: alle Keycodes von
// MinKeycode bis MaxKeycode, pro Keycode die Keysym-Liste; bei
// doppeltem Keysym gewinnt der kleinere Keycode.
func (d *x11Driver) buildKeysymMap() (map[uint32]xproto.Keycode, error) {
	// MinKeycode/MaxKeycode leben auf SetupInfo (nicht ScreenInfo).
	si := xproto.Setup(d.conn)
	minKC := si.MinKeycode
	maxKC := si.MaxKeycode
	if minKC == 0 || maxKC < minKC {
		return nil, fmt.Errorf("Tastaturbelegung unplausibel: MinKeycode=%d MaxKeycode=%d", minKC, maxKC)
	}
	m := make(map[uint32]xproto.Keycode)
	// Chunking, damit ein Reply nicht über die 64-kB-Grenze läuft:
	// pro Keycode fallen keysymsPerKeycode (üblich 4–8) Keysyms.
	// Die Chunk-Logik lebt in keycodeChunks (int-zaehlend — die alte
	// byte-zaehlende Schleife lief per uint8-Overflow ins Leere).
	const chunkKeys = 32
	for _, c := range keycodeChunks(int(minKC), int(maxKC), chunkKeys) {
		first := xproto.Keycode(c.first)
		cook := xproto.GetKeyboardMapping(d.conn, first, uint8(c.n))
		reply, err := cook.Reply()
		if err != nil {
			return nil, fmt.Errorf("GetKeyboardMapping(FirstKeycode=%d Count=%d): %w", c.first, c.n, err)
		}
		per := int(reply.KeysymsPerKeycode)
		if per <= 0 {
			return nil, fmt.Errorf("GetKeyboardMapping(FirstKeycode=%d) lieferte KeysymsPerKeycode=%d", c.first, reply.KeysymsPerKeycode)
		}
		for i, ks := range reply.Keysyms {
			kc := xproto.Keycode(c.first + i/per)
			lane := i % per
			if lane > 1 {
				continue // Shift-/AltGr-Ebene ignorieren: nur Ebene 0/1
			}
			if _, exists := m[uint32(ks)]; !exists {
				m[uint32(ks)] = kc // erster (kleinster) Keycode gewinnt
			}
		}
	}
	return m, nil
}

// ---- Failsafe-Ecke ----

// pointerMotionMask (X-Protokoll-Konstante; xproto v1.3.1 führt sie
// nicht als Go-Name, Rohwert 64 = PointerMotionMask).
const pointerMotionMask uint32 = 1 << 6

// enableFailsafe selectet PointerMotionMask am Root-Fenster (Lauter-
// Zeiger, dass die Verbindung root-selectable ist) und startet die
// Failsafe-Pumpe. Laufen zwei Enables (zwei Capabilities auf
// derselben Verbindung) ist der zweite ein No-op.
func (d *x11Driver) enableFailsafe() error {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	if d.failsafeOn || d.failsafeDisabled {
		return nil
	}
	mask := []uint32{pointerMotionMask}
	cook := xproto.ChangeWindowAttributesChecked(d.conn, d.root, xproto.CwEventMask, mask)
	if err := cook.Check(); err != nil {
		return fmt.Errorf("PointerMotionMask am Root (%d) nicht selectable: %w — Failsafe-Ecke bleibt stumm", d.root, err)
	}
	d.failsafeOn = true
	d.failsafeStop = make(chan struct{})
	go d.failsafePump(d.failsafeStop)
	return nil
}

// EnableFailsafe startet die Failsafe-Pumpe (oeffentlicher Einstieg
// fuer die Caps-Schicht — wird vor jeder Eingabeaktion gerufen;
// idempotent).
func (d *x11Driver) EnableFailsafe() error { return d.enableFailsafe() }

// failsafePump fragt XQueryPointer im 2-ms-Takt ab und setzt das
// Cancel-Flag, sobald der Zeiger die Ecke erreicht.
//
// Warum Polling und keine Events: auf klapp (Diagnose 30.12.) liefert
// eine Verbindung, die PointerMotionMask am Root selectet, bei
// Pointer-Warps KEINE MotionNotify-Events — weder xdotool/XTEST noch
// ein eigener XWarpPointer auf derselben Verbindung; bestaetigt gegen
// xev -id <root> (0 Events bei echten Warps, Zeigerstand per
// XQueryPointer korrekt). Der Mask-Select bleibt als Lauter-Zeiger
// stehen. XQueryPointer liest den Zeigerstand serverseitig direkt und
// funktioniert serveruebergreifend (Xorg wie XWayland).
func (d *x11Driver) failsafePump(stop chan struct{}) {
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		reply, err := xproto.QueryPointer(d.conn, d.root).Reply()
		if err != nil {
			// Fehler bleibt laut genug: der naechste Takt fragt neu.
			continue
		}
		if FailsafeCorner(int(reply.RootX), int(reply.RootY)) {
			d.failsafeMu.Lock()
			d.failsafeHit = true
			d.failsafeMu.Unlock()
			return
		}
	}
}

// failsafeCheck prüft VOR jeder Eingabeaktion das Cancel-Flag und
// meldet laut, wenn die physische Maus die Ecke erreicht hat.
func (d *x11Driver) failsafeCheck() error {
	d.failsafeMu.Lock()
	defer d.failsafeMu.Unlock()
	if d.failsafeHit {
		return fmt.Errorf("interrupted: Failsafe-Ecke (x<=2, y<=2) erreicht — Maus in der Ecke, Aktion abgebrochen")
	}
	return nil
}
