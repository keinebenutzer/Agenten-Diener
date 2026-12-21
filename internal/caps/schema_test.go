package caps

import (
	"encoding/json"
	"testing"

	"agenten-diener/internal/registry"
)

// allCaps liefert jede Capability, die das caps-Package exportiert.
// Wer eine neue Cap dazustellt, muss sie hier ergaenzen — der Schema-
// Test gilt dann automatisch mit.
func allCaps() []registry.Capability {
	return []registry.Capability{
		*Exec(),
		*RunScript(),
		*FileStat(),
		*FileFetch(),
		*GPUStatus(),
		*JournalQuery(),
	}
}

// TestAllSchemaJSONValid prueft fuer JEDE Cap: das SchemaJSON ist gueltiges
// JSON und deklariert sich als Typ "object".
func TestAllSchemaJSONValid(t *testing.T) {
	for _, c := range allCaps() {
		t.Run(c.Name, func(t *testing.T) {
			var obj map[string]any
			if err := json.Unmarshal([]byte(c.SchemaJSON), &obj); err != nil {
				t.Fatalf("%s: SchemaJSON ist kein gueltiges JSON: %v", c.Name, err)
			}
			typ, ok := obj["type"]
			if !ok || typ != "object" {
				t.Errorf("%s: Schema deklariert type=%v, erwartet \"object\"", c.Name, typ)
			}
			if name, ok := obj["name"].(string); !ok || name != c.Name {
				t.Errorf("%s: Schema-name = %v, erwartet %q", c.Name, obj["name"], c.Name)
			}
		})
	}
}
