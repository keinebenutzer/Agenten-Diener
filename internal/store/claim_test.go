package store

import (
	"testing"
	"time"
)

// TestClaimNextJob: ClaimNextJob holt queued-Jobs FIFO (queue_seq), setzt
// state=running, started_at (RFC3339) und boot_id, laeuft leer aus, wenn
// nichts queued ist, und ueberspringt Jobs in anderen Zustaenden.
func TestClaimNextJob(t *testing.T) {
	s := newTestStore(t)

	ids := []string{"j-1", "j-2", "j-3"}
	for _, id := range ids {
		r := jobBaseline(id, "a1", "req-"+id, "queued")
		if _, _, conflict, err := s.CreateJobIdempotent(r, `{"cmd":"make"}`); err != nil || conflict {
			t.Fatalf("Create(%s): %v/%v", id, err, conflict)
		}
	}
	// Ein fertig-Job und ein interrupted-Job duerfen nie geclaimt werden.
	for _, id := range []string{"j-done", "j-int"} {
		state := "done"
		if id == "j-int" {
			state = "interrupted"
		}
		r := jobBaseline(id, "a1", "req-"+id, state)
		if _, _, conflict, err := s.CreateJobIdempotent(r, "{}"); err != nil || conflict {
			t.Fatalf("Create(%s): %v/%v", id, err, conflict)
		}
	}

	for i, id := range ids {
		rec, err := s.ClaimNextJob("boot-x")
		if err != nil {
			t.Fatalf("ClaimNextJob(%d): %v", i, err)
		}
		if rec == nil || rec.JobID != id {
			t.Fatalf("ClaimNextJob(%d): bekam %v, wollen %q (FIFO ueber queue_seq)", i, rec, id)
		}
		if rec.State != "running" {
			t.Errorf("ClaimNextJob(%s): State = %q, wollen running", id, rec.State)
		}
		if rec.BootID != "boot-x" {
			t.Errorf("ClaimNextJob(%s): BootID = %q, wollen boot-x", id, rec.BootID)
		}
		if _, err := time.Parse(time.RFC3339, rec.StartedAt); err != nil {
			t.Errorf("ClaimNextJob(%s): StartedAt %q ist kein RFC3339: %v", id, rec.StartedAt, err)
		}
	}

	// Leerlauf: alles consumed oder nicht queued -> (nil, nil).
	rec, err := s.ClaimNextJob("boot-x")
	if err != nil || rec != nil {
		t.Fatalf("ClaimNextJob (leer): rec=%v err=%v, wollen nil/nil", rec, err)
	}

	// Nach einem erneuten Queuen wird dieser Job gefunden (die alten
	// running/done/interrupted-Zeilen werden uebersprungen).
	r := jobBaseline("j-4", "a1", "req-4", "queued")
	if _, _, conflict, err := s.CreateJobIdempotent(r, "{}"); err != nil || conflict {
		t.Fatalf("Create(j-4): %v/%v", err, conflict)
	}
	rec, err = s.ClaimNextJob("boot-y")
	if err != nil || rec == nil || rec.JobID != "j-4" {
		t.Fatalf("ClaimNextJob nach Neuanlage: rec=%v err=%v, wollen j-4", rec, err)
	}
}

// TestClaimSkipsNonQueued: Ein Job, der zwischenzeitlich seinen Zustand
// gewechselt hat, wird nie geclaimt und nie ueberschrieben — der CAS
// (UPDATE ... WHERE state='queued') waere sonst ein blindes UPDATE.
func TestClaimSkipsNonQueued(t *testing.T) {
	s := newTestStore(t)
	r1 := jobBaseline("j-1", "a1", "req-1", "queued")
	if _, _, conflict, err := s.CreateJobIdempotent(r1, "{}"); err != nil || conflict {
		t.Fatalf("Create: %v/%v", err, conflict)
	}
	// Jemand anderes setzt den Job auf done, bevor geclaimt wird.
	if err := s.UpdateState("j-1", "queued", "done"); err != nil {
		t.Fatalf("UpdateState: %v", err)
	}
	rec, err := s.ClaimNextJob("boot-x")
	if err != nil {
		t.Fatalf("ClaimNextJob: %v", err)
	}
	if rec != nil {
		t.Fatalf("ClaimNextJob: bekam %v, wollen nil (kein queued-Job)", rec)
	}
	got, err := s.Get("j-1")
	if err != nil || got.State != "done" {
		t.Fatalf("Get(j-1): %v/%v, wollen done unangetastet", got, err)
	}
}
