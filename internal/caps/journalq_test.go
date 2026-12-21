package caps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
)

// journalRunCtx liefert einen RunCtx mit echtem Journal-Handle.
func journalRunCtx(t *testing.T, j *journal.Journal) registry.RunCtx {
	t.Helper()
	run := execRunCtx(t, &fakeBackend{})
	run.Journal = j
	return run
}

func TestJournalQueryValidate(t *testing.T) {
	c := JournalQuery()
	if err := c.Validate(json.RawMessage(`{}`)); err != nil {
		t.Fatalf("leeres Objekt muss gueltig sein: %v", err)
	}
	if err := c.Validate(json.RawMessage(`{"since":"2026-12-20T00:00:00Z","actor_id":"x","limit":5}`)); err != nil {
		t.Fatalf("gueltiges Payload abgelehnt: %v", err)
	}
	for _, bad := range []string{
		`{"since":"kein datum"}`,
		`{"limit":0}`,
		`{"limit":-3}`,
		`{"unbekannt":1}`,
	} {
		if err := c.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("Validate(%s): Ablehnung erwartet", bad)
		}
	}
}

func TestJournalQueryReturnsEventsAndSkipped(t *testing.T) {
	dir := t.TempDir()
	jpath := filepath.Join(dir, "journal.jsonl")
	j := journal.New(jpath)
	if err := j.Append(journal.Event{Kind: "test", ActorID: "agent-eins", Detail: "e1"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Event{Kind: "test", ActorID: "agent-eins", Detail: "e2"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Event{Kind: "test", ActorID: "agent-eins", Detail: "e3"}); err != nil {
		t.Fatal(err)
	}
	// Zwei kaputte Zeilen anhaengen: kein JSON und JSON ohne gueltige Zeit.
	f, err := os.OpenFile(jpath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("kaputt\n{\"time\":\"keinzeit\",\"kind\":\"x\"}\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}

	run := journalRunCtx(t, j)
	res, err := JournalQuery().Handle(json.RawMessage(`{}`), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	var detail struct {
		Events  []journal.Event `json:"events"`
		Skipped int             `json:"skipped_kaputte_zeilen"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if len(detail.Events) != 3 {
		t.Errorf("erwartet 3 Events, bekam %d", len(detail.Events))
	}
	if detail.Skipped != 2 {
		t.Errorf("skipped = %d, erwartet 2", detail.Skipped)
	}
	if res.ExitCode != 0 || res.Status != "done" {
		t.Fatalf("ExitCode/Status = %d/%q", res.ExitCode, res.Status)
	}
}

func TestJournalQueryFilters(t *testing.T) {
	dir := t.TempDir()
	j := journal.New(filepath.Join(dir, "journal.jsonl"))
	old := time.Now().Add(-2 * time.Hour).Format(time.RFC3339)
	fresh := time.Now().Format(time.RFC3339)
	if err := j.Append(journal.Event{Time: old, Kind: "a", ActorID: "agent-eins"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Event{Time: fresh, Kind: "b", ActorID: "anderer"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Event{Time: fresh, Kind: "c", ActorID: "agent-eins"}); err != nil {
		t.Fatal(err)
	}

	run := journalRunCtx(t, j)
	// Actor-Filter.
	res, err := JournalQuery().Handle(json.RawMessage(`{"actor_id":"agent-eins"}`), run)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Detail, `"kind":"a"`) || !strings.Contains(res.Detail, `"kind":"c"`) {
		t.Errorf("actor-filter falsch: %s", res.Detail)
	}
	if strings.Contains(res.Detail, `"kind":"b"`) {
		t.Errorf("actor-filter laesst fremde Events durch: %s", res.Detail)
	}
	// Limit.
	res, err = JournalQuery().Handle(json.RawMessage(`{"limit":2}`), run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(res.Detail, `"kind":`) != 2 {
		t.Errorf("limit ignoriert: %s", res.Detail)
	}
	// since-Filter: nur frische Events.
	res, err = JournalQuery().Handle(json.RawMessage(`{"since":"`+time.Now().Add(-1*time.Hour).Format(time.RFC3339)+`"}`), run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Detail, `"kind":"a"`) {
		t.Errorf("since-Filter laesst alte Events durch: %s", res.Detail)
	}
}
