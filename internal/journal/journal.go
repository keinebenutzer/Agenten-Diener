// Package journal fuehrt ein append-only JSONL-Journal fuer den
// Agenten-Diener: jedes Ereignis (wer, wann, was, PID) landet als
// JSON-Zeile in einer Datei. Grundsatz: laute Fehler — kaputte Zeilen
// werden beim Query uebersprungen, aber mitgezaehlt und nie still
// verworfen.
package journal

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Event ist ein einzelner Journal-Eintrag. Time wird bei Append auf jetzt
// (RFC3339) gesetzt, wenn sie leer uebenblieb.
type Event struct {
	Time    string `json:"time"`
	Kind    string `json:"kind"`
	ActorID string `json:"actor_id"`
	JobID   string `json:"job_id"`
	Detail  string `json:"detail"`
	PID     int    `json:"pid"`
}

// Journal schreibt und liest eine JSONL-Datei. Ein Journal ist bewusst
// zustandslos: jeder Append oeffnet die Datei mit O_APPEND, jeder Query
// liest sie von vorn — so überstehen gleichzeitige Beobachter und
// Abstuerze den Dateisystem-Zustand ohne zusaetzliche Sperren.
type Journal struct {
	path string
}

// New erzeugt ein Journal fuer den Pfad path. Die Datei selbst wird erst
// beim ersten Append angelegt.
func New(path string) *Journal {
	return &Journal{path: path}
}

// Append haengt ein Event als JSON-Zeile mit O_APPEND an die Journal-Datei
// an. Leere Time-Felder werden mit dem aktuellen Zeitstempel (RFC3339)
// gefuellt; der Aufrufer muss das Event deshalb nicht selbst stempeln.
func (j *Journal) Append(e Event) error {
	if e.Time == "" {
		e.Time = time.Now().Format(time.RFC3339)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("journal %q: Event nicht serialisierbar: %w", j.path, err)
	}
	line = append(line, '\n')

	if dir := filepath.Dir(j.path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("journal %q: Verzeichnis %q nicht anlegbar: %w", j.path, dir, err)
		}
	}
	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("journal %q: oeffnen fehlgeschlagen: %w", j.path, err)
	}
	defer f.Close()

	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("journal %q: Schreiben fehlgeschlagen: %w", j.path, err)
	}
	return nil
}

// Query liefert die Events ab since (inklusiv, RFC3339; leer = alle),
// optional gefiltert nach ActorID (leer = alle), hoechstens limit Stueck
// (<=0 = kein Limit). Der zweite Rueckgabewert zaehlt die Zeilen, die beim
// Lesenuebersprungen wurden, weil sie kein JSON oder keine gueltige Zeit
// enthielten — kaputte Daten verschwinden nie spurlos.
func (j *Journal) Query(since, actorID string, limit int) ([]Event, int, error) {
	var sinceTime time.Time
	if since != "" {
		parsed, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return nil, 0, fmt.Errorf("journal %q: since %q ist kein gueltiges RFC3339: %w", j.path, since, err)
		}
		sinceTime = parsed
	}

	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			// Noch kein Ereignis protokolliert: leeres Journal, kein Fehler.
			return []Event{}, 0, nil
		}
		return nil, 0, fmt.Errorf("journal %q: oeffnen fehlgeschlagen: %w", j.path, err)
	}
	defer f.Close()

	var events []Event
	skipped := 0
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			skipped++ // Leerzeile: kein Event, aber auch nicht still ignorieren.
			continue
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil {
			skipped++
			continue
		}
		eventTime, err := time.Parse(time.RFC3339, e.Time)
		if err != nil {
			skipped++
			continue
		}
		if !sinceTime.IsZero() && eventTime.Before(sinceTime) {
			continue
		}
		if actorID != "" && e.ActorID != actorID {
			continue
		}
		// limit begrenzt nur die Rueckgabe, nicht das Lesepensum: die
		// Zahl der uebersprungenen kaputten Zeilen soll unabhaengig vom
		// Limit sein und den ganzen Datei Zustand widerspiegeln.
		if limit <= 0 || len(events) < limit {
			events = append(events, e)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, fmt.Errorf("journal %q: Lesen fehlgeschlagen: %w", j.path, err)
	}
	if events == nil {
		events = []Event{}
	}
	return events, skipped, nil
}
