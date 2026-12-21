package ulid

import (
	"strings"
	"testing"
	"time"
)

// TestULIDShape: New() liefert 26 Zeichen aus dem Crockford-Alphabet,
// Validate akzeptiert das Ergebnis.
func TestULIDShape(t *testing.T) {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	for i := 0; i < 50; i++ {
		id := New()
		if len(id) != 26 {
			t.Fatalf("New() = %q (Laenge %d), wollen 26", id, len(id))
		}
		for _, c := range id {
			if !strings.ContainsRune(alphabet, c) {
				t.Fatalf("New() = %q: Zeichen %q nicht im Crockford-Alphabet", id, c)
			}
		}
		if !Validate(id) {
			t.Fatalf("Validate(%q) = false, wollen true", id)
		}
	}
}

// TestULIDValidate: Prueft die Ablehnungsraender — 25/27 Zeichen,
// verbotene Buchstaben I/L/O/U (gross und klein), Kleinbuchstaben,
// Sonderzeichen.
func TestULIDValidate(t *testing.T) {
	base := "01ARZ3NDEKTSV4RRFFQ69G5FAV" // 26 gueltige Zeichen
	if len(base) != 26 {
		t.Fatalf("Testdaten fehlerhaft: base hat Laenge %d", len(base))
	}
	gueltig := []string{base, "00000000000000000000000000", "7ZZZZZZZZZZZZZZZZZZZZZZZZZ"}
	falsch := []string{
		"",
		strings.Repeat("0", 25),
		base + "0",
		"I" + base[1:], "L" + base[1:], "O" + base[1:], "U" + base[1:],
		"i" + base[1:], "l" + base[1:], "o" + base[1:], "u" + base[1:],
		strings.ToLower(base),
		"-" + base[1:], " " + base[1:], "_" + base[1:],
	}
	for _, id := range gueltig {
		if !Validate(id) {
			t.Errorf("Validate(%q) = false, wollen true", id)
		}
	}
	for _, id := range falsch {
		if Validate(id) {
			t.Errorf("Validate(%q) = true, wollen false", id)
		}
	}
}

// TestULIDTimestamp: Die ersten 10 Zeichen tragen den Zeitstempel: 50
// Bit, davon sind die 2 am weitesten links immer Null-Polster (Standard-
// ULID), danach folgen die 48 Bit Unix-Millisekunden, MSB zuerst.
func TestULIDTimestamp(t *testing.T) {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	before := time.Now().UTC()
	id := New()
	after := time.Now().UTC()

	var decoded50 uint64
	for i := 0; i < 10; i++ {
		idx := strings.IndexByte(alphabet, id[i])
		if idx < 0 {
			t.Fatalf("New() = %q: Zeichen %q am Timestamp-Platz %d ungueltig", id, id[i], i)
		}
		decoded50 = decoded50*32 + uint64(idx)
	}
	if decoded50>>48 != 0 {
		t.Fatalf("New() = %q: erste Zeichen haben Polsterbits != 0", id)
	}
	// Das 130-Bit-Feld ist [0,0, ts(48), rnd(80)]; die ersten 10 Zeichen
	// sind [0,0, ts47..ts0] — ihr Wert ist damit direkt der Zeitstempel.
	ms := decoded50
	got := time.UnixMilli(int64(ms)).UTC()
	if got.Before(before.Add(-2*time.Second)) || got.After(after.Add(2*time.Second)) {
		t.Errorf("dekodierter Zeitstempel %v liegt nicht in [%v, %v]", got, before, after)
	}
}

// TestULIDUnique: 10000 IDs sind untereinander verschieden (80 Bit Entropie).
func TestULIDUnique(t *testing.T) {
	seen := make(map[string]struct{}, 10000)
	for i := 0; i < 10000; i++ {
		id := New()
		if _, dup := seen[id]; dup {
			t.Fatalf("New() lieferte %q doppelt (Iteration %d)", id, i)
		}
		seen[id] = struct{}{}
	}
}

// TestULIDOrder: IDs sind ueber die Zeit lexikografisch sortierbar
// (Timestamp dominiert; 2 ms Abstand genuegen).
func TestULIDOrder(t *testing.T) {
	first := New()
	time.Sleep(2 * time.Millisecond)
	second := New()
	if second <= first {
		t.Errorf("IDs nicht zeitlich sortierbar: %q >= %q", second, first)
	}
}
