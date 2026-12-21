package store

import (
	"errors"
	"testing"
)

// TestAgentsRoundtrip: AddAgent, AgentByTokenHash und RotateToken — nach
// der Rotation findet der alte Hash nichts mehr, der neue schon.
func TestAgentsRoundtrip(t *testing.T) {
	s := newTestStore(t)

	a := &Agent{
		AgentID:    "ag-1",
		AgentType:  "cli",
		SourceHost: "rechner-a",
		KeyID:      "key-1",
		TokenHash:  "hash-alt",
		Active:     true,
		LastSeen:   "2026-12-20T10:00:00Z",
	}
	if err := s.AddAgent(a); err != nil {
		t.Fatalf("AddAgent: %v", err)
	}

	got, err := s.AgentByTokenHash("hash-alt")
	if err != nil {
		t.Fatalf("AgentByTokenHash(hash-alt): %v", err)
	}
	if *got != *a {
		t.Errorf("Agent =\n%+v\nwollten\n%+v", got, a)
	}

	// Rotation: alter Hash findet nichts mehr, neuer schon.
	if err := s.RotateToken("ag-1", "hash-neu"); err != nil {
		t.Fatalf("RotateToken: %v", err)
	}
	if _, err := s.AgentByTokenHash("hash-alt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("alter Hash nach Rotation: wollen ErrNotFound, bekommen %v", err)
	}
	got, err = s.AgentByTokenHash("hash-neu")
	if err != nil {
		t.Fatalf("AgentByTokenHash(hash-neu): %v", err)
	}
	if got.TokenHash != "hash-neu" || got.AgentID != "ag-1" {
		t.Errorf("Agent nach Rotation = %+v", got)
	}
	if err := s.RotateToken("ag-x", "hash-x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RotateToken(unbekannt): wollen ErrNotFound, bekommen %v", err)
	}

	// ListAgents liefert alles zurueck.
	agents, err := s.ListAgents()
	if err != nil {
		t.Fatalf("ListAgents: %v", err)
	}
	if len(agents) != 1 || agents[0].AgentID != "ag-1" {
		t.Errorf("ListAgents = %+v, wollen einen Agenten ag-1", agents)
	}
}
