package caps

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agenten-diener/internal/registry"
)

// journalPayload ist die Payload von journal_query. Limit ist bewusst
// ein Zeiger: 0 waere sonst nicht von "nicht gesetzt" zu unterscheiden,
// und gesetzt muss limit > 0 sein.
type journalPayload struct {
	Since   string `json:"since"`
	ActorID string `json:"actor_id"`
	Limit   *int   `json:"limit"`
}

// parseJournalPayload dekodiert strikt: unbekannte Felder sind ein
// lauter Fehler.
func parseJournalPayload(raw json.RawMessage) (journalPayload, error) {
	var p journalPayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// validateJournalPayload prueft since (RFC3339) und limit (> 0).
func validateJournalPayload(p journalPayload) error {
	if p.Since != "" {
		if _, err := time.Parse(time.RFC3339, p.Since); err != nil {
			return fmt.Errorf("since %q ist kein gueltiges RFC3339: %w", p.Since, err)
		}
	}
	if p.Limit != nil && *p.Limit <= 0 {
		return fmt.Errorf("limit muss > 0 sein, bekommen: %d", *p.Limit)
	}
	return nil
}

// JournalQuery liefert die Faehigkeit "journal_query": Events aus dem
// Daemon-Journal, optional gefiltert nach Zeit und Actor, mit Limit.
// Kaputte Zeilen zaehlen mit — sie verschwinden nie spurlos.
func JournalQuery() *registry.Capability {
	return &registry.Capability{
		Name:       "journal_query",
		SchemaJSON: `{"type":"object","name":"journal_query","description":"Liest das Daemon-Journal; optionale Filter since (RFC3339), actor_id und limit (> 0).","fields":{"since":"optional; RFC3339, Events ab diesem Zeitpunkt (inklusiv)","actor_id":"optional; nur Events dieses Actors","limit":"optional; > 0; hoechstens so viele Events"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parseJournalPayload(raw)
			if err != nil {
				return err
			}
			return validateJournalPayload(p)
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseJournalPayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateJournalPayload(p); err != nil {
				return nil, err
			}
			if run.Journal == nil {
				return nil, fmt.Errorf("kein journal.Journal im RunCtx gesetzt")
			}
			limit := 0
			if p.Limit != nil {
				limit = *p.Limit
			}
			events, skipped, err := run.Journal.Query(p.Since, p.ActorID, limit)
			if err != nil {
				return nil, fmt.Errorf("journal_query fehlgeschlagen: %w", err)
			}
			detail, err := json.Marshal(map[string]any{
				"events":                 events,
				"skipped_kaputte_zeilen": skipped,
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
		},
	}
}
