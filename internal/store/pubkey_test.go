package store

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// pubkeyHex liefert einen gueltigen 64-Stellen-Hex-Ed25519-Public-Key.
func pubkeyHex(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey: %v", err)
	}
	return hex.EncodeToString(pub)
}

// TestSetAgentPubkey: gueltiger Key wird gespeichert und findet sich per
// AgentByKeyID (key_id := agent_id); ungueltige Keys und unbekannte
// Agenten werden laut abgelehnt.
func TestSetAgentPubkey(t *testing.T) {
	s := newTestStore(t)

	if err := s.AddAgent(&Agent{AgentID: "ag-pk", AgentType: "cli", SourceHost: "rechner-a", TokenHash: "h-pk", Active: true}); err != nil {
		t.Fatalf("AddAgent: %v", err)
	}

	hexKey := pubkeyHex(t)
	if err := s.SetAgentPubkey("ag-pk", hexKey); err != nil {
		t.Fatalf("SetAgentPubkey: %v", err)
	}

	a, err := s.AgentByKeyID("ag-pk")
	if err != nil {
		t.Fatalf("AgentByKeyID(ag-pk): %v", err)
	}
	if a.Pubkey != hexKey {
		t.Errorf("Agent.Pubkey = %q, wollen %q", a.Pubkey, hexKey)
	}
	if a.KeyID != "ag-pk" {
		t.Errorf("Agent.KeyID = %q, wollen ag-pk (key_id := agent_id)", a.KeyID)
	}

	// Ungueltige Keys: leer, zu kurz, nicht-Hex.
	for _, bad := range []string{"", strings.Repeat("a", 63), "zz" + strings.Repeat("a", 62)} {
		if err := s.SetAgentPubkey("ag-pk", bad); err == nil {
			t.Errorf("SetAgentPubkey(%q): wollen Fehler, bekommen nil", bad)
		}
	}

	// Unbekannter Agent: ErrNotFound.
	if err := s.SetAgentPubkey("ag-x", hexKey); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetAgentPubkey(ag-x): wollen ErrNotFound, bekommen %v", err)
	}
}

// TestAgentByKeyID: unbekannter Key -> ErrNotFound; leerer Key -> lauter
// Fehler (Nicht-Eindeutigkeit).
func TestAgentByKeyID(t *testing.T) {
	s := newTestStore(t)

	if _, err := s.AgentByKeyID("key-x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("AgentByKeyID(key-x): wollen ErrNotFound, bekommen %v", err)
	}
	if _, err := s.AgentByKeyID(""); err == nil {
		t.Error("AgentByKeyID(''): wollen lauten Fehler, bekommen nil")
	}
}
