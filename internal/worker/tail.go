package worker

import (
	"fmt"
	"os"
	"unicode/utf8"
)

// TailLast liest das ENDE einer Datei (maximal maxBytes Bytes) und liefert
// es als String. Der Schnitt ist rune-sicher: landet das Fenster mitten in
// einem UTF-8-Zeichen, werden die unvollstaendigen Vorderbytes
// verworfen — es kommt nie ein Ersetzungszeichen oder kaputtes UTF-8
// heraus. truncated meldet, ob mehr als maxBytes Bytes verworfen wurden.
//
// Eine fehlende oder unlesbare Datei ist ein LAUTER Fehler: der Aufrufer
// (WriteResult) bettet dann einen leeren stdout_tail ein und behaelt das
// Feld — es geht nichts still verloren.
func TailLast(path string, maxBytes int) (string, bool, error) {
	if maxBytes <= 0 {
		return "", false, fmt.Errorf("worker: TailLast %q: maxBytes=%d — muss positiv sein", path, maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false, fmt.Errorf("worker: TailLast: Logdatei %q nicht lesbar: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", false, fmt.Errorf("worker: TailLast: Logdatei %q nicht ausmessbar: %w", path, err)
	}
	size := info.Size()
	if size == 0 {
		return "", false, nil
	}
	start := size - int64(maxBytes)
	truncated := start > 0
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		return "", false, fmt.Errorf("worker: TailLast: Logdatei %q ab Byte %d nicht lesbar: %w", path, start, err)
	}
	// Rune-sicher: Vorderbytes eines zerschnittenen UTF-8-Zeichens
	// wegwerfen (Fortsetzungsbytes 0b10xxxxxx am Fensteranfang).
	for len(buf) > 0 {
		r, size := utf8.DecodeRune(buf)
		if r != utf8.RuneError || size != 1 {
			break
		}
		if utf8.RuneLen(rune(buf[0])) >= 0 && buf[0] < 0x80 {
			break // echtes ASCII, kein Schnitt-Opfer
		}
		buf = buf[1:]
	}
	// Auch die ENDKANTE rune-sicher: endet die Datei selbst mitten in
	// einem Zeichen (abgebrochener Schreibvorgang), liegt am Pufferende
	// eine unvollstaendige Sequenz — die wird abgeschnitten. Rueckwaerts
	// ueber die Fortsetzungsbytes (hoechstens 3) zum Fuehrungsbyte.
	if n := len(buf); n > 0 && buf[n-1] >= 0x80 {
		i := n - 1
		for i > 0 && n-i < 4 && buf[i]&0xC0 == 0x80 {
			i--
		}
		// Fuehrungsbyte gefunden? Dann Laenge der Sequenz pruefen.
		if buf[i]&0xC0 != 0x80 {
			r, size := utf8.DecodeRune(buf[i:])
			if r != utf8.RuneError && i+size <= n {
				i += size // vollstaendige letzte Rune — bleibt
			}
		}
		buf = buf[:i]
	}
	return string(buf), truncated, nil
}
