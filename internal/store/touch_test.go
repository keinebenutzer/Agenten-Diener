package store

import (
	"testing"
	"time"
)

// TestTouchAgent: TouchAgent setzt last_seen auf den uebergebenen
// RFC3339-Zeitstempel; unbekannte Agenten geben ErrNotFound.
func TestTouchAgent(t *testing.T) {
	s := newTestStore(t)

	if err := s.AddAgent(&Agent{AgentID: "ag-touch", TokenHash: "h-1", Active: true}); err != nil {
		t.Fatalf("AddAgent: %v", err)
	}

	ts := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	if err := s.TouchAgent("ag-touch", ts); err != nil {
		t.Fatalf("TouchAgent: %v", err)
	}
	a, err := s.AgentByTokenHash("h-1")
	if err != nil {
		t.Fatalf("AgentByTokenHash: %v", err)
	}
	if a.LastSeen != ts {
		t.Errorf("LastSeen = %q, wollen %q", a.LastSeen, ts)
	}

	if err := s.TouchAgent("ag-x", ts); err == nil {
		t.Error("TouchAgent(ag-x): wollen Fehler fuer unbekannten Agenten")
	}
}
