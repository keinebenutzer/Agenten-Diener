package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newTestStore oeffnet einen frischen Store in einem Temp-Verzeichnis.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "diener.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// jobBaseline ist ein vollstaendiger Job-Record fuer die Tests.
func jobBaseline(jobID, agentID, requestID, state string) *JobRecord {
	return &JobRecord{
		JobID:       jobID,
		AgentID:     agentID,
		RequestID:   requestID,
		ClientRef:   "cli-1",
		Capability:  "code.run",
		OriginJSON:  `{"project":"proj-a","source":"test"}`,
		PayloadJSON: `{"cmd":"make"}`,
		State:       state,
		CreatedAt:   "2026-12-20T10:00:00Z",
		Backend:     "cgroup2",
		CgroupPath:  "/sys/fs/cgroup/diener/j1",
		PGID:        4242,
		StartTicks:  99,
		BootID:      "boot-1",
		Attempt:     1,
		LogPath:     "/logs/j1.log",
	}
}

// TestIdempotentSame: zweiter Aufruf mit gleichem (agent_id, request_id)
// und gleichem Canonical liefert existed=true, die bestehende job_id und
// es gibt genau eine Zeile.
func TestIdempotentSame(t *testing.T) {
	s := newTestStore(t)

	r1 := jobBaseline("j-1", "a1", "req-1", "queued")
	id, existed, conflict, err := s.CreateJobIdempotent(r1, `{"cmd":"make"}`)
	if err != nil {
		t.Fatalf("CreateJobIdempotent(1): %v", err)
	}
	if existed || conflict || id != "j-1" {
		t.Fatalf("erster Aufruf: id=%q existed=%v conflict=%v, wollen j-1/false/false", id, existed, conflict)
	}

	// Zweiter Aufruf: gleicher Schluessel, gleicher Canonical — aber
	// eine ANDERE JobID im Record, die nicht verwendet werden darf.
	r2 := jobBaseline("j-anderer", "a1", "req-1", "queued")
	id2, existed2, conflict2, err := s.CreateJobIdempotent(r2, `{"cmd":"make"}`)
	if err != nil {
		t.Fatalf("CreateJobIdempotent(2): %v", err)
	}
	if !existed2 || conflict2 || id2 != "j-1" {
		t.Fatalf("zweiter Aufruf: id=%q existed=%v conflict=%v, wollen j-1/true/false", id2, existed2, conflict2)
	}

	jobs, err := s.List(ListFilter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("len(jobs) = %d, wollen 1 (Idempotenz waere verletzt)", len(jobs))
	}
	if jobs[0].JobID != "j-1" {
		t.Errorf("JobID = %q, wollen j-1", jobs[0].JobID)
	}
}

// TestIdempotentConflict: gleicher Schluessel, anderer Canonical →
// conflict=true, erste Zeile bleibt unangetastet.
func TestIdempotentConflict(t *testing.T) {
	s := newTestStore(t)

	r := jobBaseline("j-1", "a1", "req-1", "queued")
	if _, _, _, err := s.CreateJobIdempotent(r, `{"cmd":"make"}`); err != nil {
		t.Fatalf("CreateJobIdempotent: %v", err)
	}

	rB := jobBaseline("j-2", "a1", "req-1", "queued")
	id, existed, conflict, err := s.CreateJobIdempotent(rB, `{"cmd":"make test"}`)
	if err != nil {
		t.Fatalf("CreateJobIdempotent(conflict): %v", err)
	}
	if conflict != true || existed != false {
		t.Fatalf("conflict=%v existed=%v, wollen true/false", conflict, existed)
	}
	if id != "j-1" {
		t.Errorf("id = %q, wollen die bestehende job_id j-1", id)
	}

	// Erste Zeile unveraendert: Canonical und ID bleiben die ersten.
	got, err := s.Get("j-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.PayloadJSON != `{"cmd":"make"}` {
		t.Errorf("PayloadJSON = %q, erste Zeile wurde veraendert", got.PayloadJSON)
	}
	jobs, _ := s.List(ListFilter{})
	if len(jobs) != 1 {
		t.Errorf("len(jobs) = %d, wollen 1", len(jobs))
	}
}

// TestDuplicateAcrossReopen: Store schliessen und wieder oeffnen —
// die Idempotenz uebersteht den Neustart.
func TestDuplicateAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diener.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	r := jobBaseline("j-1", "a1", "req-1", "queued")
	if _, _, _, err := s.CreateJobIdempotent(r, `{"cmd":"make"}`); err != nil {
		t.Fatalf("CreateJobIdempotent: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("Open(2): %v", err)
	}
	defer s2.Close()
	r2 := jobBaseline("j-2", "a1", "req-1", "queued")
	id, existed, conflict, err := s2.CreateJobIdempotent(r2, `{"cmd":"make"}`)
	if err != nil {
		t.Fatalf("CreateJobIdempotent(nach Reopen): %v", err)
	}
	if !existed || conflict || id != "j-1" {
		t.Fatalf("id=%q existed=%v conflict=%v, wollen j-1/true/false", id, existed, conflict)
	}
}

// TestQueueSeqMonotone: drei Jobs bekommen aufsteigende queue_seq und
// List liefert sie in FIFO-Reihenfolge.
func TestQueueSeqMonotone(t *testing.T) {
	s := newTestStore(t)

	var seqs []int64
	for i := 1; i <= 3; i++ {
		r := jobBaseline("j-"+string(rune('0'+i)), "a1", "req-"+string(rune('0'+i)), "queued")
		id, _, _, err := s.CreateJobIdempotent(r, `{"n":1}`)
		if err != nil {
			t.Fatalf("CreateJobIdempotent(%d): %v", i, err)
		}
		got, err := s.Get(id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		seqs = append(seqs, got.QueueSeq)
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] <= seqs[i-1] {
			t.Fatalf("queue_seq nicht monoton aufsteigend: %v", seqs)
		}
	}

	listed, err := s.List(ListFilter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("len(listed) = %d, wollen 3", len(listed))
	}
	for i := 1; i < len(listed); i++ {
		if listed[i].QueueSeq <= listed[i-1].QueueSeq {
			t.Errorf("List nicht FIFO: %v", listed[i].QueueSeq)
		}
	}
}

// TestUpdateStateCAS: UpdateState ist ein Compare-and-Swap — passt der
// von-Zustand nicht, kommt ein lauter Fehler und der Zustand bleibt.
func TestUpdateStateCAS(t *testing.T) {
	s := newTestStore(t)
	r := jobBaseline("j-1", "a1", "req-1", "queued")
	if _, _, _, err := s.CreateJobIdempotent(r, `{"cmd":"make"}`); err != nil {
		t.Fatalf("CreateJobIdempotent: %v", err)
	}

	if err := s.UpdateState("j-1", "queued", "running"); err != nil {
		t.Fatalf("UpdateState(queued->running): %v", err)
	}
	// Falscher von-Zustand → Fehler, Zustand bleibt running.
	err := s.UpdateState("j-1", "queued", "failed")
	if err == nil {
		t.Fatal("UpdateState mit falschem von-Zustand: wollen Fehler")
	}
	if !strings.Contains(err.Error(), "running") {
		t.Errorf("Fehler nennt den Ist-Zustand nicht: %v", err)
	}
	got, _ := s.Get("j-1")
	if got.State != "running" {
		t.Errorf("State = %q, wollen running", got.State)
	}
	// Unbekannter Job → Fehler.
	if err := s.UpdateState("j-x", "queued", "running"); err == nil {
		t.Fatal("UpdateState auf fehlenden Job: wollen Fehler")
	}
}

// TestMarkInterruptedRunning: running-Zeilen mit eigener BootID werden
// zu interrupted; Zeilen mit fremder BootID bleiben running.
func TestMarkInterruptedRunning(t *testing.T) {
	s := newTestStore(t)

	for _, j := range []struct {
		id, boot, state string
	}{
		{"j-1", "boot-1", "running"},
		{"j-2", "boot-2", "running"},
		{"j-3", "boot-1", "queued"},
	} {
		r := jobBaseline(j.id, "a1", "req-"+j.id, j.state)
		r.BootID = j.boot
		if _, _, _, err := s.CreateJobIdempotent(r, `{"n":1}`); err != nil {
			t.Fatalf("CreateJobIdempotent(%s): %v", j.id, err)
		}
	}

	interrupted, err := s.MarkInterruptedRunning("boot-1")
	if err != nil {
		t.Fatalf("MarkInterruptedRunning: %v", err)
	}
	if len(interrupted) != 1 || interrupted[0].JobID != "j-1" {
		t.Fatalf("MarkInterruptedRunning = %+v, wollen nur j-1", interrupted)
	}
	if interrupted[0].State != "interrupted" {
		t.Errorf("zurueckgegebener State = %q, wollen interrupted", interrupted[0].State)
	}

	// Persistenz pruefen: j-1 interrupted, j-2 (fremde BootID) running,
	// j-3 bleibt queued.
	got1, _ := s.Get("j-1")
	if got1.State != "interrupted" {
		t.Errorf("j-1 State = %q, wollen interrupted", got1.State)
	}
	got2, _ := s.Get("j-2")
	if got2.State != "running" {
		t.Errorf("j-2 State = %q, wollen running (fremde BootID)", got2.State)
	}
	got3, _ := s.Get("j-3")
	if got3.State != "queued" {
		t.Errorf("j-3 State = %q, wollen queued", got3.State)
	}

	// Zweiter Lauf mit derselben BootID findet nichts mehr.
	again, err := s.MarkInterruptedRunning("boot-1")
	if err != nil {
		t.Fatalf("MarkInterruptedRunning(2): %v", err)
	}
	if len(again) != 0 {
		t.Errorf("zweiter Lauf = %+v, wollen leer", again)
	}
}

// TestListRunningByBoot: nur running-Zeilen mit eigener BootID, in FIFO-
// Reihenfolge (queue_seq), mit intakten Prozess-Spalten — und der Zustand
// bleibt running (read-only; der Worker braucht das fuer den Restart-Kill
// VOR MarkInterruptedRunning).
func TestListRunningByBoot(t *testing.T) {
	s := newTestStore(t)

	for _, j := range []struct {
		id, boot, state string
	}{
		{"j-1", "boot-own", "running"},
		{"j-2", "boot-own", "running"},
		{"j-3", "boot-fremd", "running"}, // fremde BootID: nicht uns
		{"j-4", "boot-own", "done"},      // schon beendet: laeuft nicht
		{"j-5", "", "queued"},            // nicht running
	} {
		r := jobBaseline(j.id, "a1", "req-"+j.id, j.state)
		r.BootID = j.boot
		if _, _, _, err := s.CreateJobIdempotent(r, `{"n":1}`); err != nil {
			t.Fatalf("CreateJobIdempotent(%s): %v", j.id, err)
		}
	}

	jobs, err := s.ListRunningByBoot("boot-own")
	if err != nil {
		t.Fatalf("ListRunningByBoot: %v", err)
	}
	if len(jobs) != 2 || jobs[0].JobID != "j-1" || jobs[1].JobID != "j-2" {
		t.Fatalf("ListRunningByBoot = %+v, wollen genau j-1, j-2 in FIFO", jobs)
	}
	for _, j := range jobs {
		if j.State != "running" {
			t.Errorf("%s: State = %q, wollen running (read-only)", j.JobID, j.State)
		}
		// Prozess-Spalten intakt — der Restart-Kill lebt davon.
		if j.CgroupPath != "/sys/fs/cgroup/diener/j1" || j.PGID != 4242 || j.StartTicks != 99 {
			t.Errorf("%s: Prozess-Spalten nicht intakt: %+v", j.JobID, j)
		}
	}
	// Zweiter Lauf aendert nichts.
	again, err := s.ListRunningByBoot("boot-own")
	if err != nil || len(again) != 2 {
		t.Fatalf("ListRunningByBoot(2) = %+v, %v — wollen unveraendert 2", again, err)
	}
}

// TestGetListSetResult deckt Get, List-Filter und SetResult ab.
func TestGetListSetResult(t *testing.T) {
	s := newTestStore(t)

	if _, err := s.Get("j-x"); err == nil {
		t.Fatal("Get auf fehlenden Job: wollen Fehler")
	} else if !strings.Contains(err.Error(), "j-x") {
		t.Errorf("Fehler nennt den Job nicht: %v", err)
	}

	for _, j := range []struct {
		id, agent, state, origin string
	}{
		{"j-1", "a1", "queued", `{"project":"proj-a"}`},
		{"j-2", "a2", "running", `{"project":"proj-b"}`},
		{"j-3", "a1", "running", `{"project":"proj-a"}`},
	} {
		r := jobBaseline(j.id, j.agent, "req-"+j.id, j.state)
		r.OriginJSON = j.origin
		if _, _, _, err := s.CreateJobIdempotent(r, `{"n":1}`); err != nil {
			t.Fatalf("CreateJobIdempotent(%s): %v", j.id, err)
		}
	}

	// Vollstaendigkeit: alle Felder des Baseline-Records kommen zurück.
	got, err := s.Get("j-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	want := jobBaseline("j-1", "a1", "req-j-1", "queued")
	want.OriginJSON = `{"project":"proj-a"}`
	want.QueueSeq = got.QueueSeq // queue_seq vergibt der Store selbst
	if *got != *want {
		t.Errorf("Record =\n%+v\nwollten\n%+v", got, want)
	}

	// Filter: Status
	running, err := s.List(ListFilter{Status: "running"})
	if err != nil {
		t.Fatalf("List(Status): %v", err)
	}
	if len(running) != 2 {
		t.Errorf("List(Status=running) = %d, wollen 2", len(running))
	}
	// Filter: AgentID
	agentA1, err := s.List(ListFilter{AgentID: "a1"})
	if err != nil {
		t.Fatalf("List(AgentID): %v", err)
	}
	if len(agentA1) != 2 {
		t.Errorf("List(AgentID=a1) = %d, wollen 2", len(agentA1))
	}
	// Filter: Project (LIKE auf origin_json)
	projB, err := s.List(ListFilter{Project: "proj-b"})
	if err != nil {
		t.Fatalf("List(Project): %v", err)
	}
	if len(projB) != 1 || projB[0].JobID != "j-2" {
		t.Errorf("List(Project=proj-b) = %+v, wollen nur j-2", projB)
	}
	// Filter: AfterSeq
	all, _ := s.List(ListFilter{})
	lastSeq := all[len(all)-1].QueueSeq
	after, err := s.List(ListFilter{AfterSeq: lastSeq})
	if err != nil {
		t.Fatalf("List(AfterSeq): %v", err)
	}
	if len(after) != 0 {
		t.Errorf("List(AfterSeq=%d) = %d Jobs, wollen 0", lastSeq, len(after))
	}
	// Filter: Limit
	limited, err := s.List(ListFilter{Limit: 2})
	if err != nil {
		t.Fatalf("List(Limit): %v", err)
	}
	if len(limited) != 2 {
		t.Errorf("List(Limit=2) = %d, wollen 2", len(limited))
	}

	// SetResult schreibt result_json.
	if err := s.SetResult("j-1", `{"ok":true}`); err != nil {
		t.Fatalf("SetResult: %v", err)
	}
	got, _ = s.Get("j-1")
	if got.ResultJSON != `{"ok":true}` {
		t.Errorf("ResultJSON = %q, wollen {\"ok\":true}", got.ResultJSON)
	}
	if err := s.SetResult("j-x", `{}`); err == nil {
		t.Fatal("SetResult auf fehlenden Job: wollen Fehler")
	}
}

// TestCreateValidiertPflichtfelder: leere JobID/AgentID/RequestID oder
// nil-Record sind laute Fehler.
func TestCreateValidiertPflichtfelder(t *testing.T) {
	s := newTestStore(t)

	cases := []*JobRecord{
		nil,
		{AgentID: "a1", RequestID: "r1"},
		{JobID: "j-1", RequestID: "r1"},
		{JobID: "j-1", AgentID: "a1"},
	}
	for i, r := range cases {
		if _, _, _, err := s.CreateJobIdempotent(r, `{}`); err == nil {
			t.Errorf("Fall %d: wollen Fehler wegen fehlender Pflichtfelder", i)
		}
	}
}

// TestAgentPflichtfelder: AddAgent ohne AgentID oder TokenHash ist ein
// lauter Fehler; doppelte Token-Hashes und AgentIDs werden abgelehnt.
func TestAgentPflichtfelder(t *testing.T) {
	s := newTestStore(t)

	a := &Agent{AgentID: "ag-1", AgentType: "cli", SourceHost: "rechner-a", KeyID: "k1", TokenHash: "hash-1", Active: true}
	if err := s.AddAgent(a); err != nil {
		t.Fatalf("AddAgent: %v", err)
	}
	if err := s.AddAgent(&Agent{AgentType: "cli"}); err == nil {
		t.Error("AddAgent ohne AgentID: wollen Fehler")
	}
	if err := s.AddAgent(&Agent{AgentID: "ag-2"}); err == nil {
		t.Error("AddAgent ohne TokenHash: wollen Fehler")
	}
	if err := s.AddAgent(&Agent{AgentID: "ag-2", TokenHash: "hash-1"}); err == nil {
		t.Error("AddAgent mit doppeltem TokenHash: wollen Fehler")
	}
	if err := s.AddAgent(a); err == nil {
		t.Error("AddAgent mit doppelter AgentID: wollen Fehler")
	}

	got, err := s.AgentByTokenHash("hash-x")
	if err == nil {
		t.Fatal("AgentByTokenHash(unbekannt): wollen Fehler")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("AgentByTokenHash-Fehler ist nicht ErrNotFound: %v", err)
	}
	if got != nil {
		t.Error("AgentByTokenHash(unbekannt) = nicht-nil")
	}
}

// TestConcurrentEnqueueDistinct: 8 Goroutines enqueuen gleichzeitig
// distincte Jobs (agent_id, request_id). Alle_muessen_ueberleben, die
// queue_seq-Werte muessen alle unterschiedlich sein, Gesamtzeilen == 8.
func TestConcurrentEnqueueDistinct(t *testing.T) {
	s := newTestStore(t)
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := jobBaseline(fmt.Sprintf("j-%d", i), fmt.Sprintf("a-%d", i), fmt.Sprintf("req-%d", i), "queued")
			_, _, _, errs[i] = s.CreateJobIdempotent(r, `{"n":1}`)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("Goroutine %d: CreateJobIdempotent: %v", i, err)
		}
	}
	if t.Failed() {
		return
	}
	rows, err := s.db.Query(`SELECT job_id, queue_seq FROM jobs ORDER BY queue_seq`)
	if err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	defer rows.Close()
	seen := map[int64]string{}
	count := 0
	for rows.Next() {
		var id string
		var seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		count++
		if prev, dup := seen[seq]; dup {
			t.Errorf("doppelte queue_seq %d: %q und %q (MAX+1-Race)", seq, prev, id)
		}
		seen[seq] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	if count != n {
		t.Errorf("Zeilen = %d, wollen %d", count, n)
	}
}

// TestQueueSeqUniqueIndexGuard: der UNIQUE-Index auf queue_seq ist der
// laute Wachter gegen MAX+1-Rassen — ein doppeltes queue_seq muss die
// INSERT-Anlage direkt abbrechen, auch wenn die Tx logisch getrennt war.
func TestQueueSeqUniqueIndexGuard(t *testing.T) {
	s := newTestStore(t)
	r := jobBaseline("j-1", "a1", "req-1", "queued")
	if _, _, _, err := s.CreateJobIdempotent(r, `{"n":1}`); err != nil {
		t.Fatalf("CreateJobIdempotent: %v", err)
	}
	// Bewusst defekter Zweitanlage-Path: gleicher queue_seq, andere IDs.
	r2 := jobBaseline("j-2", "a2", "req-2", "queued")
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
		INSERT INTO jobs (`+strings.Join(jobColumns, ", ")+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r2.JobID, r2.AgentID, r2.RequestID, r2.ClientRef, r2.Capability,
		r2.OriginJSON, r2.PayloadJSON, "x", r2.State, int64(1),
		r2.CreatedAt, r2.StartedAt, r2.FinishedAt, r2.ExecID, r2.Backend,
		r2.CgroupPath, r2.PGID, r2.StartTicks, r2.BootID, r2.Attempt,
		r2.ResultJSON, r2.LogPath)
	if err == nil {
		t.Fatal("doppeltes queue_seq wurde akzeptiert — UNIQUE-Index ux_queue_seq fehlt")
	}
	if !strings.Contains(err.Error(), "UNIQUE") && !strings.Contains(err.Error(), "unique") {
		t.Errorf("Fehler nennt UNIQUE nicht: %v", err)
	}
}

// TestListProjectFilterEscape: der Project-Filter escaped LIKE-Wildcards —
// ein Projektname mit "%" oder "_" darf nicht mehr als Wildcard streuen.
func TestListProjectFilterEscape(t *testing.T) {
	s := newTestStore(t)
	for _, j := range []struct{ id, project string }{
		{"j-1", "work"},
		{"j-2", "work%"},
		{"j-3", "proj_a"},
		{"j-4", "projxa"},
		{"j-5", `back\slash`},
		{"j-6", `backXslash`},
	} {
		r := jobBaseline(j.id, "a1", "req-"+j.id, "queued")
		r.OriginJSON = `{"project":"` + j.project + `"}`
		if _, _, _, err := s.CreateJobIdempotent(r, `{"n":1}`); err != nil {
			t.Fatalf("CreateJobIdempotent(%s): %v", j.id, err)
		}
	}
	for _, f := range []struct {
		project string
		want    string
	}{
		{"work%", "j-2"},      // % darf nicht "work" + alles treffen
		{"proj_a", "j-3"},     // _ darf nicht "projxa" treffen
		{`back\slash`, "j-5"}, // \ muss wörtlich bleiben
	} {
		got, err := s.List(ListFilter{Project: f.project})
		if err != nil {
			t.Fatalf("List(Project=%q): %v", f.project, err)
		}
		if len(got) != 1 || got[0].JobID != f.want {
			ids := make([]string, len(got))
			for i, g := range got {
				ids[i] = g.JobID
			}
			t.Errorf("List(Project=%q) = %v, wollen nur [%s] (Wildcard nicht escaped)", f.project, ids, f.want)
		}
	}
}
