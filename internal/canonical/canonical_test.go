package canonical

import (
	"bytes"
	"testing"
)

func TestJSONSchluesselreihenfolgeIstGleich(t *testing.T) {
	a, err := JSON([]byte(`{"b":1,"a":{"y":2,"x":[1,2,3]}}`))
	if err != nil {
		t.Fatalf("JSON 1: %v", err)
	}
	b, err := JSON([]byte(`{"a":{"x":[1,2,3],"y":2},"b":1}`))
	if err != nil {
		t.Fatalf("JSON 2: %v", err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("kanonische Formen ungleich:\n%s\n%s", a, b)
	}
}

func TestJSONLautBeiMuell(t *testing.T) {
	if _, err := JSON([]byte(`{`)); err == nil {
		t.Errorf("kaputtes JSON wurde akzeptiert")
	}
	if _, err := JSON([]byte(`{} {}`)); err == nil {
		t.Errorf("mehrere Top-Level-Werte wurden akzeptiert")
	}
}
