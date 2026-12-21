package registry

import (
	"encoding/json"
	"testing"
)

func dummyCap(name string) *Capability {
	return &Capability{
		Name:       name,
		SchemaJSON: `{"name":"` + name + `"}`,
		Validate:   func(json.RawMessage) error { return nil },
		Handle:     func(json.RawMessage, RunCtx) (*Result, error) { return &Result{}, nil },
	}
}

func TestRegistryRegisterLookup(t *testing.T) {
	r := New()
	if err := r.Register(dummyCap("exec")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cap, ok := r.Lookup("exec")
	if !ok {
		t.Fatal("Lookup('exec') nicht gefunden")
	}
	if cap.Name != "exec" || cap.SchemaJSON == "" {
		t.Fatalf("Capability unvollstaendig: %+v", cap)
	}
	if _, ok := r.Lookup("gibt-es-nicht"); ok {
		t.Fatal("Lookup fuer unbekanntes Szenario gefunden")
	}
}

func TestRegistryDuplicate(t *testing.T) {
	r := New()
	if err := r.Register(dummyCap("exec")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	err := r.Register(dummyCap("exec"))
	if err == nil {
		t.Fatal("Doppel-Registerung wurde still akzeptiert")
	}
	if got := err.Error(); !contains(got, "exec") {
		t.Fatalf("Fehler nennt den Namen nicht: %q", got)
	}
}

func TestRegistryDescribe(t *testing.T) {
	r := New()
	for _, name := range []string{"zeta", "alpha"} {
		if err := r.Register(dummyCap(name)); err != nil {
			t.Fatalf("Register(%s): %v", name, err)
		}
	}
	desc := r.Describe()
	if len(desc) != 2 {
		t.Fatalf("Describe: erwartet 2, bekam %d", len(desc))
	}
	if desc[0].Name != "alpha" || desc[1].Name != "zeta" {
		t.Fatalf("Describe nicht sortiert: %v %v", desc[0].Name, desc[1].Name)
	}
	for _, d := range desc {
		if d.SchemaJSON == "" {
			t.Fatalf("Describe-Eintrag %q ohne Schema", d.Name)
		}
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
