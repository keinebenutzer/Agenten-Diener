// Package canonical macht JSON-Dokumente kanonisch: Schluessel sortiert,
// Zahlen exakt erhalten (UseNumber). Zwei logisch gleiche Payloads mit
// anderer Schluesselreihenfolge ergeben denselben Canonical-String — die
// Basis der Idempotenzpruefung in API und Inbox.
package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// JSON macht ein JSON-Dokument kanonisch. Ungueltiges JSON oder mehrere
// Top-Level-Werte sind laute Fehler.
func JSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("kein gueltiges JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("JSON-Dokument enthaelt mehrere Werte")
	}
	return json.Marshal(v)
}
