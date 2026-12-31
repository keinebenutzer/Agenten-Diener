package gui

// input_test.go — reine Logik der Eingabe: Button-Mapping, Failsafe-
// Kante, Named-Keys-Tabellen, Modifikator-Zerlegung. Kein X11/Win32.

import (
	"strings"
	"testing"
)

func TestButtonCode(t *testing.T) {
	faelle := []struct {
		name string
		want byte
	}{
		{"left", 1},
		{"", 1}, // Default: links
		{"middle", 2},
		{"right", 3},
	}
	for _, f := range faelle {
		got, err := ButtonCode(f.name)
		if err != nil {
			t.Errorf("ButtonCode(%q): %v", f.name, err)
			continue
		}
		if got != f.want {
			t.Errorf("ButtonCode(%q) = %d, erwartet %d", f.name, got, f.want)
		}
	}
	got, err := ButtonCode("daumen")
	if err == nil {
		t.Errorf("ButtonCode(daumen) = %d ohne Fehler — muss laut ablehnen", got)
	} else if !strings.Contains(err.Error(), "daumen") {
		t.Errorf("Fehler muss den Namen nennen, bekam: %v", err)
	}
}

func TestFailsafeCorner(t *testing.T) {
	faelle := []struct {
		x, y int
		want bool
	}{
		{0, 0, true},
		{2, 2, true},
		{2, 1, true},
		{1, 2, true},
		{3, 2, false},
		{2, 3, false},
		{960, 540, false},
		{2, 0, true},
		{0, 2, true},
	}
	for _, f := range faelle {
		if got := FailsafeCorner(f.x, f.y); got != f.want {
			t.Errorf("FailsafeCorner(%d, %d) = %v, erwartet %v", f.x, f.y, got, f.want)
		}
	}
}

func TestNamedKeysTabellen(t *testing.T) {
	// Kern-Tabelle: Name, Keysym, VK.
	faelle := []struct {
		name   string
		keysym uint32
		vk     uint32
	}{
		{"ctrl", 0xFFE3, 0x11},
		{"shift", 0xFFE1, 0x10},
		{"alt", 0xFFE9, 0x12},
		{"super", 0xFFEB, 0x5B},
		{"enter", 0xFF0D, 0x0D},
		{"tab", 0xFF09, 0x09},
		{"esc", 0xFF1B, 0x1B},
		{"space", 0x0020, 0x20},
		{"backspace", 0xFF08, 0x08},
		{"up", 0xFF52, 0x26},
	}
	for _, f := range faelle {
		k, ok := lookupNamedKeys(f.name)
		if !ok || k != f.keysym {
			t.Errorf("lookupNamedKeys(%q) = (%#x, %v), erwartet %#x", f.name, k, ok, f.keysym)
		}
		v, ok := lookupNamedVK(f.name)
		if !ok || v != f.vk {
			t.Errorf("lookupNamedVK(%q) = (%#x, %v), erwartet %#x", f.name, v, ok, f.vk)
		}
	}
	// Unbekannte Namen: laut (bool false), nicht panic.
	for _, name := range []string{"", "ctrl2", "daumen", "ENTER"} {
		if _, ok := lookupNamedKeys(name); ok {
			t.Errorf("lookupNamedKeys(%q) muss fehlen", name)
		}
		if _, ok := lookupNamedVK(name); ok {
			t.Errorf("lookupNamedVK(%q) muss fehlen", name)
		}
	}
}

func TestKeycodeChunks(t *testing.T) {
	// Regression fuer den klapp-Haenger (Job 997/999, Typen lieferte
	// unendlich): die Chunk-Schleife in buildKeysymMap zählte mit
	// xproto.Keycode (= byte). Bei MinKeycode 8, MaxKeycode 255 lief
	// sie 8, 40, …, 232 und sprang dann per uint8-Overflow (232+32 =
	// 264 mod 256 = 8) wieder auf 8 zurück — Endlosschleife mit
	// GetKeyboardMapping-Feuererei (Diener lief auf 110 % CPU).
	chunks := keycodeChunks(8, 255, 32)
	want := []keycodeRange{
		{8, 32}, {40, 32}, {72, 32}, {104, 32},
		{136, 32}, {168, 32}, {200, 32}, {232, 24},
	}
	if len(chunks) != len(want) {
		t.Fatalf("keycodeChunks(8, 255, 32) = %d Chunks %#v, erwartet %d %#v", len(chunks), chunks, len(want), want)
	}
	for i, w := range want {
		if chunks[i] != w {
			t.Errorf("Chunk %d = %+v, erwartet %+v", i, chunks[i], w)
		}
	}
	// Lückenlosigkeit: zusammenhängend, vollständig, ohne Ueberlauf.
	prev := 8
	for _, c := range chunks {
		if c.first != prev {
			t.Errorf("Luecke/Ueberlappung: letztes Ende %d, nächster Anfang %d", prev, c.first)
		}
		if c.n <= 0 || c.first+c.n-1 > 255 {
			t.Errorf("Chunk %+v unplausibel (Overflow?)", c)
		}
		prev = c.first + c.n
	}
	if prev != 256 {
		t.Errorf("Abdeckung endet bei %d, erwartet 256", prev)
	}
	// Randfälle.
	if got := keycodeChunks(255, 255, 32); len(got) != 1 || got[0] != (keycodeRange{255, 1}) {
		t.Errorf("Einzel-Keycode: %+v", got)
	}
	if got := keycodeChunks(100, 99, 32); len(got) != 0 {
		t.Errorf("minKC > maxKC muss leer sein, bekam %+v", got)
	}
	if got := keycodeChunks(8, 255, 0); len(got) == 0 {
		t.Errorf("chunk 0 darf nicht zu leerm Ergebnis oder Endlosschleife führen")
	}
}

func TestTargetKeysym(t *testing.T) {
	// Hotkey-Zieltasten: erst die Named-Keys-Tabelle, dann Einzelrune
	// (Keysym ≙ Codepoint — dieselbe Regel wie TypeText). Der Plan
	// nennt ["ctrl","s"] als Contract-Beispiel; ein Buchstabe darf
	// also kein „weder Modifikator noch Tabellenname"-Fehler sein.
	faelle := []struct {
		name string
		want uint32
		ok   bool
	}{
		{"s", 0x73, true},
		{"a", 0x61, true},
		{"S", 0x53, true},
		{"ß", 0xDF, true},
		{"1", 0x31, true},
		{"ctrl", 0xFFE3, true}, // Tabelle zuerst
		{"enter", 0xFF0D, true},
		{"", 0, false},
		{"ab", 0, false},
		{"ctrlx", 0, false},
	}
	for _, f := range faelle {
		got, ok := targetKeysym(f.name)
		if ok != f.ok || (f.ok && got != f.want) {
			t.Errorf("targetKeysym(%q) = (%#x, %v), erwartet (%#x, %v)", f.name, got, ok, f.want, f.ok)
		}
	}
}

func TestTargetVK(t *testing.T) {
	// Win32-Gegenstück: Tabelle zuerst, dann Einzelrune = ASCIIUpper.
	faelle := []struct {
		name string
		want uint32
		ok   bool
	}{
		{"s", 0x53, true},
		{"S", 0x53, true}, // ASCIIUpper — wie im Plan (Task 7.4)
		{"ä", 0xC4, true},
		{"ctrl", 0x11, true},
		{"", 0, false},
		{"ab", 0, false},
	}
	for _, f := range faelle {
		got, ok := targetVK(f.name)
		if ok != f.ok || (f.ok && got != f.want) {
			t.Errorf("targetVK(%q) = (%#x, %v), erwartet (%#x, %v)", f.name, got, ok, f.want, f.ok)
		}
	}
}

func TestSplitModifiers(t *testing.T) {
	// Einfacher Fall: Mod + Ziel.
	mods, target, err := splitModifiers([]string{"ctrl", "s"})
	if err != nil {
		t.Fatalf("ctrl s: %v", err)
	}
	if len(mods) != 1 || mods[0] != "ctrl" || target != "s" {
		t.Errorf("ctrl s = (%v, %q), erwartet ([ctrl], s)", mods, target)
	}

	// Mehrere Modifier, Ziel zuletzt.
	mods, target, err = splitModifiers([]string{"ctrl", "shift", "alt", "s"})
	if err != nil {
		t.Fatalf("ctrl shift alt s: %v", err)
	}
	if len(mods) != 3 || mods[0] != "ctrl" || mods[2] != "alt" || target != "s" {
		t.Errorf("Reihenfolge verloren: (%v, %q)", mods, target)
	}

	// Modifier in der Mitte ist ok.
	_, target, err = splitModifiers([]string{"shift", "a", "ctrl"})
	if err != nil {
		t.Fatalf("shift a ctrl: %v", err)
	}
	if target != "a" {
		t.Errorf("shift a ctrl Ziel = %q, erwartet a", target)
	}

	// Nur Zieltaste.
	mods, target, err = splitModifiers([]string{"f5"})
	if err != nil {
		t.Fatalf("f5: %v", err)
	}
	if len(mods) != 0 || target != "f5" {
		t.Errorf("f5 = (%v, %q), erwartet ([], f5)", mods, target)
	}

	// Ablehnungen (laut).
	_, _, err = splitModifiers(nil)
	if err == nil {
		t.Error("leere keys muss laut ablehnen")
	}
	_, _, err = splitModifiers([]string{""})
	if err == nil || !strings.Contains(err.Error(), "leer") {
		t.Errorf("leeres Element muss laut ablehnen, bekam: %v", err)
	}
	_, _, err = splitModifiers([]string{"ctrl", "shift"})
	if err == nil || !strings.Contains(err.Error(), "Modifier") {
		t.Errorf("nur Modifier muss laut ablehnen, bekam: %v", err)
	}
	_, _, err = splitModifiers([]string{"a", "b"})
	if err == nil || !strings.Contains(err.Error(), "2 Zieltasten") {
		t.Errorf("zwei Zieltasten muss laut ablehnen, bekam: %v", err)
	}
}
