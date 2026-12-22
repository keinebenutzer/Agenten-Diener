package store

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Agent ist ein registrierter Agent mit seinem Token-Hash und optional
// seinem Ed25519-Public-Key (64 Hex-Stellen) fuer signierte Drops.
type Agent struct {
	AgentID    string
	AgentType  string
	SourceHost string
	KeyID      string
	TokenHash  string
	Active     bool
	LastSeen   string
	Pubkey     string
}

// agentColumns sind die Spalten der agents-Tabelle in fester Reihenfolge.
var agentColumns = []string{"agent_id", "agent_type", "source_host", "key_id", "token_hash", "active", "last_seen", "pubkey"}

// AddAgent legt einen Agenten an. Leere AgentID oder TokenHash sind laute
// Fehler; doppelte AgentID oder TokenHash werden von den UNIQUE-Indexes
// abgelehnt.
func (s *Store) AddAgent(a *Agent) error {
	if a == nil {
		return fmt.Errorf("store %q: AddAgent: Agent ist nil", s.path)
	}
	if a.AgentID == "" {
		return fmt.Errorf("store %q: AddAgent: agent_id ist Pflicht", s.path)
	}
	if a.TokenHash == "" {
		return fmt.Errorf("store %q: AddAgent %q: token_hash ist Pflicht", s.path, a.AgentID)
	}
	active := 0
	if a.Active {
		active = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO agents (`+strings.Join(agentColumns, ", ")+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		a.AgentID, a.AgentType, a.SourceHost, a.KeyID, a.TokenHash, active, a.LastSeen, a.Pubkey)
	if err != nil {
		return fmt.Errorf("store %q: AddAgent %q: %w", s.path, a.AgentID, err)
	}
	return nil
}

// GetAgent liefert den Agenten zu agent_id — nil, wenn es ihn nicht
// gibt (kein Fehler: der Aufrufer entscheidet ueber die Abwesenheit).
func (s *Store) GetAgent(agentID string) (*Agent, error) {
	a, err := s.scanAgent(s.db.QueryRow(`SELECT `+strings.Join(agentColumns, ", ")+` FROM agents WHERE agent_id = ?`, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store %q: GetAgent %q: %w", s.path, agentID, err)
	}
	return a, nil
}

// RotateToken ersetzt den Token-Hash eines Agenten.
func (s *Store) RotateToken(agentID, newHash string) error {
	if agentID == "" {
		return fmt.Errorf("store %q: RotateToken: agent_id ist Pflicht", s.path)
	}
	if newHash == "" {
		return fmt.Errorf("store %q: RotateToken %q: neuer token_hash ist Pflicht", s.path, agentID)
	}
	res, err := s.db.Exec(`UPDATE agents SET token_hash = ? WHERE agent_id = ?`, newHash, agentID)
	if err != nil {
		return fmt.Errorf("store %q: RotateToken %q: %w", s.path, agentID, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	return fmt.Errorf("store %q: RotateToken %q: Agent %q: %w", s.path, agentID, agentID, ErrNotFound)
}

// AgentByTokenHash liefert den Agenten zu einem Token-Hash.
func (s *Store) AgentByTokenHash(h string) (*Agent, error) {
	a, err := s.scanAgent(s.db.QueryRow(`SELECT `+strings.Join(agentColumns, ", ")+` FROM agents WHERE token_hash = ?`, h))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("store %q: Agent zu token_hash: %w", s.path, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store %q: Agent zu token_hash lesen: %w", s.path, err)
	}
	return a, nil
}

// TouchAgent aktualisiert last_seen eines Agenten auf den uebergebenen
// Zeitstempel (RFC3339). Unbekannte agent_id: ErrNotFound.
func (s *Store) TouchAgent(agentID, lastSeen string) error {
	if agentID == "" {
		return fmt.Errorf("store %q: TouchAgent: agent_id ist Pflicht", s.path)
	}
	res, err := s.db.Exec(`UPDATE agents SET last_seen = ? WHERE agent_id = ?`, lastSeen, agentID)
	if err != nil {
		return fmt.Errorf("store %q: TouchAgent %q: %w", s.path, agentID, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	return fmt.Errorf("store %q: TouchAgent %q: Agent %q: %w", s.path, agentID, agentID, ErrNotFound)
}

// ListAgents liefert alle Agenten, aufsteigend nach agent_id.
func (s *Store) ListAgents() ([]*Agent, error) {
	rows, err := s.db.Query(`SELECT ` + strings.Join(agentColumns, ", ") + ` FROM agents ORDER BY agent_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store %q: ListAgents-Abfrage: %w", s.path, err)
	}
	defer rows.Close()

	agents := []*Agent{}
	for rows.Next() {
		a, err := s.scanAgent(rows)
		if err != nil {
			return nil, fmt.Errorf("store %q: ListAgents-Zeile: %w", s.path, err)
		}
		agents = append(agents, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store %q: ListAgents-Lauf: %w", s.path, err)
	}
	return agents, nil
}

// scanAgent liest eine Zeile mit agentColumns in einen Agent.
func (s *Store) scanAgent(sc scanner) (*Agent, error) {
	a := &Agent{}
	var active int
	err := sc.Scan(&a.AgentID, &a.AgentType, &a.SourceHost, &a.KeyID, &a.TokenHash, &active, &a.LastSeen, &a.Pubkey)
	if err != nil {
		return nil, err
	}
	a.Active = active != 0
	return a, nil
}

// SetAgentPubkey validiert den Uebergbenen Ed25519-Public-Key (genau 64
// Hex-Stellen = 32 Bytes), setzt ihn als pubkey-Spalte des Agenten und
// gleicht key_id auf agent_id ab (Ein Schluessel pro Agent, key_id ==
// agent_id). Unbekannte Agenten: ErrNotFound.
func (s *Store) SetAgentPubkey(agentID, hexKey string) error {
	if agentID == "" {
		return fmt.Errorf("store %q: SetAgentPubkey: agent_id ist Pflicht", s.path)
	}
	if len(hexKey) != 2*ed25519.PublicKeySize {
		return fmt.Errorf("store %q: SetAgentPubkey %q: pubkey muss genau %d Hex-Stellen (32 Bytes) sein, ist %d", s.path, agentID, 2*ed25519.PublicKeySize, len(hexKey))
	}
	if _, err := hex.DecodeString(hexKey); err != nil {
		return fmt.Errorf("store %q: SetAgentPubkey %q: pubkey ist kein gueltiges Hex: %w", s.path, agentID, err)
	}
	res, err := s.db.Exec(`UPDATE agents SET pubkey = ?, key_id = ? WHERE agent_id = ?`, hexKey, agentID, agentID)
	if err != nil {
		return fmt.Errorf("store %q: SetAgentPubkey %q: %w", s.path, agentID, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	return fmt.Errorf("store %q: SetAgentPubkey %q: Agent %q: %w", s.path, agentID, agentID, ErrNotFound)
}

// AgentByKeyID liefert den Agenten zu einem key_id. Leere key_id: lauter
// Fehler (Nicht-Eindeutigkeit). Unbekannt: ErrNotFound.
func (s *Store) AgentByKeyID(keyID string) (*Agent, error) {
	if keyID == "" {
		return nil, fmt.Errorf("store %q: AgentByKeyID: key_id ist Pflicht", s.path)
	}
	a, err := s.scanAgent(s.db.QueryRow(`SELECT `+strings.Join(agentColumns, ", ")+` FROM agents WHERE key_id = ?`, keyID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("store %q: Agent zu key_id %q: %w", s.path, keyID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store %q: Agent zu key_id %q lesen: %w", s.path, keyID, err)
	}
	return a, nil
}
