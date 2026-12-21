// Package registry sammelt die Faehigkeiten (Capabilities) des
// Agenten-Dieners: jede Faehigkeit bringt einen Namen, ein JSON-Schema
// (fuer den /capabilities-Endpoint), einen Validator und einen Handler
// mit sich. Grundsatz: laute Fehler — Doppelnamen werden abgelehnt,
// nicht ueberschrieben.
package registry

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"agenten-diener/internal/journal"
	"agenten-diener/internal/supervisor"
)

// Result ist das Ergebnis einer Faehigkeit. Status wird vom Aufrufer/
// Worker spaeter gesetzt ("done"|"failed"|"timeout"|"cancelled"); die
// Faehigkeit selbst fuellt ExitCode und Detail.
type Result struct {
	ExitCode int
	Status   string
	Detail   string
	Cleanup  supervisor.CleanupStatus
	LogPath  string
}

// RunCtx ist der execution Kontext, den jede Faehigkeit bekommt: Wer
// ruft, wo darf geschrieben werden, welches Backend startet Prozesse.
type RunCtx struct {
	ActorID      string
	Home         string
	AllowedRoots []string
	ScriptsDir   string
	Sup          supervisor.Backend
	LogDir       string
	Journal      *journal.Journal
	// DefaultTimeoutSec ist der Ersatz-Timeout (Sekunden) fuer Payloads
	// ohne timeout_sec: die caps-Schicht setzt ihn ein, damit 0 nicht
	// bedeuten heisst "fuer immer blockieren" (Haenger-Falle I-2). 0
	// selbst bleibt 0 — dann blockiert der Supervisor wie fuer direkte
	// Aufrufer; der Worker fuellt den Wert (Default 3600, Config:
	// job_default_timeout_sec).
	DefaultTimeoutSec int
	// JobID ist die ID des gerade laufenden Jobs (der Worker fuellt sie
	// pro Job); bei direkten Aufrufen ohne Worker bleibt sie leer.
	JobID string
	// SelfRestart wird vom Worker verdrahtet (nur self_restart): er
	// pausiert die Annahme, drainiert die laufenden Jobs und kehrt erst
	// zurueck, wenn das Drain-Fenster um ist — das Ergebnis des
	// anfordernden Jobs landet danach als ERSTES in der Outbox, dann
	// feuert der Exit-Hook (os.Exit(0) lebt in main, nicht hier). nil
	// (direkter Aufruf, Tests ohne Worker) ist ein lauter Fehler.
	SelfRestart func(jobID, reason string, drainSec int) (drained int, note string, err error)
}

// Capability ist eine registrierte Faehigkeit. Validate lehnt
// ungueltige Payloads laut ab; Handle fuehrt die Faehigkeit aus.
type Capability struct {
	Name       string
	SchemaJSON string
	Validate   func(payload json.RawMessage) error
	Handle     func(payload json.RawMessage, run RunCtx) (*Result, error)
}

// Registry ist die Sammlung aller registrierten Faehigkeiten.
type Registry struct {
	mu   sync.RWMutex
	caps map[string]*Capability
}

// New erzeugt eine leere Registry.
func New() *Registry {
	return &Registry{caps: make(map[string]*Capability)}
}

// Register nimmt eine Faehigkeit auf. Ein Doppelname ist ein lauter
// Fehler: ueberschreiben waere ein stiller Verlierer.
func (r *Registry) Register(cap *Capability) error {
	if cap == nil {
		return fmt.Errorf("registry: Capability ist nil")
	}
	if cap.Name == "" {
		return fmt.Errorf("registry: Capability ohne Name")
	}
	if cap.Validate == nil || cap.Handle == nil {
		return fmt.Errorf("registry: Capability %q hat Validate/Handle nicht gesetzt", cap.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.caps[cap.Name]; exists {
		return fmt.Errorf("registry: Capability %q ist bereits registriert — Doppelname abgelehnt", cap.Name)
	}
	r.caps[cap.Name] = cap
	return nil
}

// Lookup sucht eine Faehigkeit beim Namen.
func (r *Registry) Lookup(name string) (*Capability, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cap, ok := r.caps[name]
	return cap, ok
}

// Describe liefert alle Faehigkeiten alphabetisch sortiert — Name plus
// Schema, ready fuer den /capabilities-Endpoint.
func (r *Registry) Describe() []*Capability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Capability, 0, len(r.caps))
	for _, cap := range r.caps {
		out = append(out, cap)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
