// Package ulid erzeugt und prueft ULIDs (Universally Unique Lexicographically
// Sortable Identifier): 48 Bit Unix-Millisekunden + 80 Bit Krypto-Entropie,
// codiert in 26 Zeichen Crockford-Base32 (Grossbuchstaben, ohne I, L, O, U).
package ulid

import (
	"crypto/rand"
	"strings"
	"time"
)

// crockford ist das Crockford-Base32-Alphabet: 32 Zeichen, keine
// Mehrdeutigkeiten (I, L, O, U fehlen).
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// New erzeugt eine neue ULID. Die ersten 10 Zeichen kodieren die
// Unix-Millisekunden (48 Bit, MSB zuerst), die letzten 16 Zeichen
// 80 Bit Krypto-Entropie aus crypto/rand. Ergebnis: 26 Grossbuchstaben,
// lexikografisch sortierbar nach Erzeugung.
//
// Laute Fehler-Regel: Kann crypto/rand nicht lesen, panikt New(), statt
// eine Id mit vorhersehbarer Entropie auszugeben.
func New() string {
	var b [16]byte
	// 48 Bit Zeitstempel, MSB zuerst in die ersten 6 Bytes.
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	if _, err := rand.Read(b[6:]); err != nil {
		panic("ulid.New: crypto/rand nicht lesbar: " + err.Error())
	}
	return encode(b[:])
}

// encode codiert 16 Bytes (128 Bit) in 26 Crockford-Zeichen. Der
// Standard-ULID fasst die 128 Bit als 130-Bit-Feld auf: zwei fuehrende
// Nullbits, danach die Nutzbitfolge MSB-first in 5-Bit-Gruppen. Deshalb
// liegt das erste Zeichen immer im Bereich 0-7; die ersten 10 Zeichen
// tragen (nach Wegschieben der 2 Polsterbits) die 48 Bit Zeitstempel.
func encode(b []byte) string {
	out := make([]byte, 26)
	for i := 0; i < 26; i++ {
		var v uint8
		for j := 0; j < 5; j++ {
			pos := i*5 + j // Position im 130-Bit-Feld, 0 = am weitesten links
			var bit uint8
			if pos >= 2 {
				dataBit := pos - 2 // 0..127, MSB-first in b
				bit = (b[dataBit>>3] >> (7 - uint(dataBit&7))) & 1
			}
			v = v<<1 | bit
		}
		out[i] = crockford[v]
	}
	return string(out)
}

// Validate prueft, ob s eine gut geformte ULID ist: genau 26 Zeichen,
// davon alle im Crockford-Alphabet (Grossbuchstaben; I, L, O, U und
// Kleinbuchstaben sind tabu). Eine semantische Pruefung des
// Zeitstempels findet nicht statt.
func Validate(s string) bool {
	if len(s) != 26 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(crockford, rune(s[i])) {
			return false
		}
	}
	return true
}
