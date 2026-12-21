package journal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAppendAndQueryRoundTrip haengt 3 Events an (inkl. nicht-exist
// Unterordner, den Append selbst anlegen muss) und liest sie wieder aus:
// Reihenfolge und Felder muessen exakt erhalten bleiben.
func TestAppendAndQueryRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "journal.jsonl")
	j := New(path)

	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	want := []Event{
		{Time: base.Format(time.RFC3339), Kind: "job_accept", ActorID: "agent-eins", JobID: "j1", Detail: "erstes"},
		{Time: base.Add(time.Minute).Format(time.RFC3339), Kind: "job_start", ActorID: "aider-zwei", JobID: "j2", PID: 4242},
		{Time: base.Add(2 * time.Minute).Format(time.RFC3339), Kind: "job_done", ActorID: "agent-eins", JobID: "j1", Detail: "exit=0"},
	}
	for i, e := range want {
		if err := j.Append(e); err != nil {
			t.Fatalf("Append(%d): %v", i, err)
		}
	}

	got, skipped, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, wollen 0", skipped)
	}
	if len(got) != len(want) {
		t.Fatalf("len(got) = %d, wollen %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Event %d = %+v, wollen %+v", i, got[i], want[i])
		}
	}
}

// TestAppendDefaultsTimeToNow prueft, dass ein Event ohne Time mit jetzt
// (RFC3339) gestempelt wird.
func TestAppendDefaultsTimeToNow(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "journal.jsonl"))
	before := time.Now().Add(-time.Second)
	if err := j.Append(Event{Kind: "test", ActorID: "a"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	got, _, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, wollen 1", len(got))
	}
	ts, err := time.Parse(time.RFC3339, got[0].Time)
	if err != nil {
		t.Fatalf("Time %q nicht RFC3339: %v", got[0].Time, err)
	}
	if ts.Before(before) || ts.After(time.Now().Add(time.Second)) {
		t.Errorf("Time %v liegt nicht um jetzt herum", ts)
	}
}

// TestAppendWritesJSONL prueft das Dateiformat: eine JSON-Zeile pro Event,
// beendet mit \n, Feldnamen snake_case.
func TestAppendWritesJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	j := New(path)
	if err := j.Append(Event{Time: "2026-12-20T10:00:00Z", Kind: "k", ActorID: "agent-eins", JobID: "j1", Detail: "d", PID: 7}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(string(raw), "\n")
	if lines[len(lines)-1] != "" {
		t.Errorf("Datei endet nicht auf \\n: %q", string(raw))
	}
	lines = lines[:len(lines)-1]
	if len(lines) != 1 {
		t.Fatalf("zeilen = %d, wollen 1: %q", len(lines), string(raw))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("Zeile kein JSON: %v", err)
	}
	for _, key := range []string{"time", "kind", "actor_id", "job_id", "detail", "pid"} {
		if _, ok := m[key]; !ok {
			t.Errorf("Feld %q fehlt in JSON-Zeile", key)
		}
	}
	if m["actor_id"] != "agent-eins" || m["pid"] != float64(7) {
		t.Errorf("Feldwerte falsch: %v", m)
	}
}

// TestQuerySinceFilter: 3 Events; since (inklusiv) liefert die richtigen zwei.
func TestQuerySinceFilter(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "journal.jsonl"))
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	events := []Event{
		{Time: base.Format(time.RFC3339), Kind: "vor1", ActorID: "a"},
		{Time: base.Add(time.Minute).Format(time.RFC3339), Kind: "mitte", ActorID: "a"},
		{Time: base.Add(2 * time.Minute).Format(time.RFC3339), Kind: "nach1", ActorID: "a"},
	}
	for _, e := range events {
		if err := j.Append(e); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	got, skipped, err := j.Query(base.Add(time.Minute).Format(time.RFC3339), "", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, wollen 0", skipped)
	}
	if len(got) != 2 || got[0].Kind != "mitte" || got[1].Kind != "nach1" {
		t.Errorf("since-Filter = %+v, wollen mitte+nach1", got)
	}
}

// TestQueryActorFilter liefert nur die Events des genannten Akteurs.
func TestQueryActorFilter(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "journal.jsonl"))
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	events := []Event{
		{Time: base.Format(time.RFC3339), Kind: "h1", ActorID: "agent-eins"},
		{Time: base.Add(time.Minute).Format(time.RFC3339), Kind: "a1", ActorID: "aider-zwei"},
		{Time: base.Add(2 * time.Minute).Format(time.RFC3339), Kind: "h2", ActorID: "agent-eins"},
	}
	for _, e := range events {
		if err := j.Append(e); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	got, skipped, err := j.Query("", "aider-zwei", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, wollen 0", skipped)
	}
	if len(got) != 1 || got[0].Kind != "a1" || got[0].ActorID != "aider-zwei" {
		t.Errorf("actor-Filter = %+v, wollen nur a1", got)
	}
}

// TestQuerySkipsAndCountsCorruptLines: eine unlesbare Zeile (kein JSON) und
// eine Zeile mit ungueltiger Zeit werdenuebersprungen UND mitgezaehlt;
// gueltige Events davor und danach bleiben erhalten.
func TestQuerySkipsAndCountsCorruptLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	j := New(path)
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, e := range []Event{
		{Time: base.Format(time.RFC3339), Kind: "gut1", ActorID: "a"},
		{Time: base.Add(time.Minute).Format(time.RFC3339), Kind: "gut2", ActorID: "a"},
	} {
		if err := j.Append(e); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	// Bewusst kaputte Zeilen direkt an die Datei haengen.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if _, err := f.WriteString("hallo ich bin kein json\n{\"time\":\"kaputt\",\"kind\":\"x\"}\n"); err != nil {
		f.Close()
		t.Fatalf("WriteString: %v", err)
	}
	f.Close()

	if err := j.Append(Event{Time: base.Add(2 * time.Minute).Format(time.RFC3339), Kind: "gut3", ActorID: "a"}); err != nil {
		t.Fatalf("Append nach Kaputtzeilen: %v", err)
	}

	got, skipped, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if skipped != 2 {
		t.Errorf("skipped = %d, wollen 2 (1x kein JSON, 1x ungueltige Zeit)", skipped)
	}
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, wollen 3", len(got))
	}
	wantKinds := []string{"gut1", "gut2", "gut3"}
	for i, k := range wantKinds {
		if got[i].Kind != k {
			t.Errorf("Event %d = %+v, wollen Kind %q", i, got[i], k)
		}
	}
}

// TestQueryLimit: limit nimmt die ersten N Events; limit <= 0 bedeutet
// kein Limit.
func TestQueryLimit(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "journal.jsonl"))
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		e := Event{Time: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339), Kind: "e"}
		if err := j.Append(e); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	for _, limit := range []int{2, 0, -1} {
		got, _, err := j.Query("", "", limit)
		if err != nil {
			t.Fatalf("Query(limit=%d): %v", limit, err)
		}
		want := 3
		if limit == 2 {
			want = 2
		}
		if len(got) != want {
			t.Errorf("limit=%d: len(got) = %d, wollen %d", limit, len(got), want)
		}
	}
}

// TestQueryMissingFileIsEmpty: eine noch nicht existierende Journal-Datei
// ist ein leeres Journal, kein Fehler.
func TestQueryMissingFileIsEmpty(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "gibts-nicht", "journal.jsonl"))
	got, skipped, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(got) != 0 || skipped != 0 {
		t.Errorf("got = %+v, skipped = %d, wollen leer/0", got, skipped)
	}
}

// TestQueryInvalidSinceIsLoud: ein ungueltiges since muss einen lauten
// Fehler liefern, nicht still ignored werden.
func TestQueryInvalidSinceIsLoud(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "journal.jsonl"))
	if _, _, err := j.Query("kein-datum", "", 0); err == nil {
		t.Error("ungueltiges since: Query gab nil zurück, wollen Fehler")
	}
}

// TestAppendConcurrent: mehrere Goroutines haengen gleichzeitig an; am Ende
// muessen alle Events da sein und nichts darf verloren oder verbogen sein.
func TestAppendConcurrent(t *testing.T) {
	j := New(filepath.Join(t.TempDir(), "journal.jsonl"))
	const workers, perWorker = 8, 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				e := Event{Kind: "k", ActorID: "a", Detail: strings.Repeat("x", i)}
				if err := j.Append(e); err != nil {
					t.Errorf("worker %d Append(%d): %v", w, i, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	got, skipped, err := j.Query("", "", 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, wollen 0", skipped)
	}
	if len(got) != workers*perWorker {
		t.Errorf("len(got) = %d, wollen %d", len(got), workers*perWorker)
	}
}
