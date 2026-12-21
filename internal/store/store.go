// Package store ist der SQLite-Store des Agenten-Dieners: Jobs mit
// Idempotenz (agent_id+request_id), FIFO-Sequenz, Zustandswechsel per
// Compare-and-Swap und die Agent-Tabelle. Grundsatz: laute Fehler —
// jede Ablehnung nennt Job, Agent und konkreten Ist-Zustand.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // Treiber "sqlite", pur Go, ohne CGO
)

// schemaVersion ist die aktuelle Schema-Version. Eine alternde Datenbank
// mit anderer Version wird abgelehnt, nicht still migriert.
const schemaVersion = 1

// ErrNotFound meldet, dass ein Job oder Agent nicht existiert.
var ErrNotFound = errors.New("nicht gefunden")

// JobRecord ist ein fullstaendiger Job wie in der jobs-Tabelle.
type JobRecord struct {
	JobID       string
	AgentID     string
	RequestID   string
	ClientRef   string
	Capability  string
	OriginJSON  string
	PayloadJSON string
	State       string
	QueueSeq    int64
	CreatedAt   string
	StartedAt   string
	FinishedAt  string
	ExecID      string
	Backend     string
	CgroupPath  string
	PGID        int
	StartTicks  uint64
	BootID      string
	Attempt     int
	ResultJSON  string
	LogPath     string
}

// ListFilter begrenzt List: leer = kein Filter.
type ListFilter struct {
	Status   string
	AgentID  string
	Project  string // LIKE auf origin_json: "project":"..."
	Limit    int
	AfterSeq int64 // nur queue_seq > AfterSeq
}

// jobColumns sind die Spalten in fester Reihenfolge fuer INSERT und Scan.
var jobColumns = []string{
	"job_id", "agent_id", "request_id", "client_ref", "capability",
	"origin_json", "payload_json", "payload_canonical", "state", "queue_seq",
	"created_at", "started_at", "finished_at", "exec_id", "backend",
	"cgroup_path", "pgid", "start_ticks", "boot_id", "attempt",
	"result_json", "log_path",
}

// Store kapselt die SQLite-Datenbank des Dieners.
type Store struct {
	db   *sql.DB
	path string
}

// Open oeffnet (oder legt an) die Datenbank unter path und bringt das
// Schema auf den aktuellen Stand.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("store %q: Verzeichnis %q nicht anlegbar: %w", path, dir, err)
		}
	}
	// Pragma pro Verbindung: der DSN-Parameter gilt fuer JEDE Pool-
	// Verbindung (PRAGMA per db.Exec trifft nur eine). busy_timeout(5000)
	// laesst konkurrierende Writer 5 s auf das SQLite-Lock warten,
	// statt sofort mit SQLITE_BUSY zu scheitern.
	dsn := path + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store %q: oeffnen fehlgeschlagen: %w", path, err)
	}
	// Single-Writer-Pool: der Diener ist ein Single-Prozess, alle Writes
	// laufen sequenziell ueber EINE Verbindung. Das serialisiert auch die
	// queue_seq-Vergabe (MAX+1) im Prozess und haertet sie gegen Races ab;
	// der UNIQUE-Index ux_queue_seq ist der laute Wachter dagegen.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrate legt Schema und meta-Tabelle an und prueft die Version.
func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta (
			schema_version INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS jobs (
			job_id           TEXT PRIMARY KEY,
			agent_id         TEXT NOT NULL,
			request_id       TEXT NOT NULL,
			client_ref       TEXT NOT NULL DEFAULT '',
			capability       TEXT NOT NULL DEFAULT '',
			origin_json      TEXT NOT NULL DEFAULT '',
			payload_json     TEXT NOT NULL DEFAULT '',
			payload_canonical TEXT NOT NULL DEFAULT '',
			state            TEXT NOT NULL DEFAULT '',
			queue_seq        INTEGER NOT NULL,
			created_at       TEXT NOT NULL DEFAULT '',
			started_at       TEXT NOT NULL DEFAULT '',
			finished_at      TEXT NOT NULL DEFAULT '',
			exec_id          TEXT NOT NULL DEFAULT '',
			backend          TEXT NOT NULL DEFAULT '',
			cgroup_path      TEXT NOT NULL DEFAULT '',
			pgid             INTEGER NOT NULL DEFAULT 0,
			start_ticks      INTEGER NOT NULL DEFAULT 0,
			boot_id          TEXT NOT NULL DEFAULT '',
			attempt          INTEGER NOT NULL DEFAULT 0,
			result_json      TEXT NOT NULL DEFAULT '',
			log_path         TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS ux_agent_request ON jobs(agent_id, request_id)`,
		// Laute Wachter gegen queue_seq-Races (MAX+1): doppelte
		// Sequenzwerte brechen den INSERT ab, statt still zu verdoppeln.
		`CREATE UNIQUE INDEX IF NOT EXISTS ux_queue_seq ON jobs(queue_seq)`,
		`CREATE INDEX IF NOT EXISTS ix_jobs_queue_seq ON jobs(queue_seq)`,
		`CREATE TABLE IF NOT EXISTS agents (
			agent_id   TEXT PRIMARY KEY,
			agent_type TEXT NOT NULL DEFAULT '',
			source_host TEXT NOT NULL DEFAULT '',
			key_id     TEXT NOT NULL DEFAULT '',
			token_hash TEXT NOT NULL UNIQUE,
			active     INTEGER NOT NULL DEFAULT 1,
			last_seen  TEXT NOT NULL DEFAULT '',
			-- Ed25519-Public-Key (64 Hex-Stellen) fuer signierte Drops.
			-- Pre-Release: Schema-Version bleibt 1, es existieren keine
			-- deployed DBs mit altem agents-Schema.
			pubkey     TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("store %q: Schema-Anlage fehlgeschlagen: %w", s.path, err)
		}
	}

	var version int
	err := s.db.QueryRow(`SELECT schema_version FROM meta LIMIT 1`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.db.Exec(`INSERT INTO meta(schema_version) VALUES (?)`, schemaVersion); err != nil {
			return fmt.Errorf("store %q: meta(schema_version) nicht schreibbar: %w", s.path, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("store %q: meta lesen fehlgeschlagen: %w", s.path, err)
	}
	if version != schemaVersion {
		return fmt.Errorf("store %q: Schema-Version %d in der Datei, erwartet %d — kein stiller Umbau", s.path, version, schemaVersion)
	}
	return nil
}

// Close schliesst die Datenbank.
func (s *Store) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("store %q: schliessen fehlgeschlagen: %w", s.path, err)
	}
	return nil
}

// CreateJobIdempotent legt einen Job an oder erkennt ihn wieder. Ein einziger
// Transaktionsblock: SELECT ueber (agent_id, request_id); fehlt der Eintrag,
// wird mit der vom Aufrufer gegebenen JobID und der naechsten monotonen
// queue_seq eingefuegt. Existiert er mit gleichem payloadCanonical, kommt
// existed=true mit der bestehenden job_id; bei anderem Canonical conflict=true
// und die erste Zeile bleibt unangetastet.
func (s *Store) CreateJobIdempotent(r *JobRecord, payloadCanonical string) (jobID string, existed bool, conflict bool, err error) {
	if r == nil {
		return "", false, false, fmt.Errorf("store %q: CreateJobIdempotent: Record ist nil", s.path)
	}
	if r.JobID == "" || r.AgentID == "" || r.RequestID == "" {
		return "", false, false, fmt.Errorf("store %q: CreateJobIdempotent: job_id, agent_id und request_id sind Pflicht (bekommen: %q/%q/%q)",
			s.path, r.JobID, r.AgentID, r.RequestID)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return "", false, false, fmt.Errorf("store %q: Transaktion fuer Job %q nicht startbar: %w", s.path, r.JobID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		existingID string
		canonical  string
	)
	row := tx.QueryRow(`SELECT job_id, payload_canonical FROM jobs WHERE agent_id = ? AND request_id = ?`, r.AgentID, r.RequestID)
	err = row.Scan(&existingID, &canonical)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Neu: queue_seq monotone vergroessern, in derselben Transaktion.
		var nextSeq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(queue_seq), 0) + 1 FROM jobs`).Scan(&nextSeq); err != nil {
			return "", false, false, fmt.Errorf("store %q: queue_seq-Ermittlung fuer Job %q: %w", s.path, r.JobID, err)
		}
		_, err := tx.Exec(`
			INSERT INTO jobs (`+strings.Join(jobColumns, ", ")+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.JobID, r.AgentID, r.RequestID, r.ClientRef, r.Capability,
			r.OriginJSON, r.PayloadJSON, payloadCanonical, r.State, nextSeq,
			r.CreatedAt, r.StartedAt, r.FinishedAt, r.ExecID, r.Backend,
			r.CgroupPath, r.PGID, r.StartTicks, r.BootID, r.Attempt,
			r.ResultJSON, r.LogPath)
		if err != nil {
			return "", false, false, fmt.Errorf("store %q: INSERT Job %q (%s/%s): %w", s.path, r.JobID, r.AgentID, r.RequestID, err)
		}
		if err := tx.Commit(); err != nil {
			return "", false, false, fmt.Errorf("store %q: COMMIT Job %q: %w", s.path, r.JobID, err)
		}
		return r.JobID, false, false, nil

	case err != nil:
		return "", false, false, fmt.Errorf("store %q: SELECT Job %s/%s: %w", s.path, r.AgentID, r.RequestID, err)

	default:
		if err := tx.Commit(); err != nil { // Lesetransaktion schliessen.
			return "", false, false, fmt.Errorf("store %q: COMMIT (Idempotenz-Pruefung %s/%s): %w", s.path, r.AgentID, r.RequestID, err)
		}
		if canonical == payloadCanonical {
			return existingID, true, false, nil
		}
		return existingID, false, true, nil
	}
}

// Get liefert den Job mit der gegebenen job_id.
func (s *Store) Get(jobID string) (*JobRecord, error) {
	rec, err := s.scanJob(s.db.QueryRow(`SELECT `+strings.Join(jobColumns, ", ")+` FROM jobs WHERE job_id = ?`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("store %q: Job %q: %w", s.path, jobID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store %q: Job %q lesen: %w", s.path, jobID, err)
	}
	return rec, nil
}

// escapeLike escaped die LIKE-Wildcards %, _ und das Escape-Zeichen \ in
// einem Filterwert, damit sie in LIKE-Mustern wörtlich gematcht werden.
// Ein einzelner Lauf ueber alle Runen: jedes Sonderzeichen wird genau
// einmal mit \ praefixiert, auch \ selbst. Der Aufrufer muss ESCAPE '\'
// im SQL-Muster setzen.
func escapeLike(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// List liefert Jobs gefiltert, aufsteigend nach queue_seq (FIFO).
func (s *Store) List(f ListFilter) ([]*JobRecord, error) {
	var (
		where []string
		args  []any
	)
	if f.Status != "" {
		where = append(where, "state = ?")
		args = append(args, f.Status)
	}
	if f.AgentID != "" {
		where = append(where, "agent_id = ?")
		args = append(args, f.AgentID)
	}
	if f.Project != "" {
		// LIKE auf origin_json: enthaelt "project":"<wert>". Die Wildcards
		// %, _ und das Escape-Zeichen \ im Filterwert werden geescaped,
		// damit sie wörtlich gematcht werden (ESCAPE '\').
		where = append(where, `origin_json LIKE '%"project":"' || ? || '"%' ESCAPE '\'`)
		args = append(args, escapeLike(f.Project))
	}
	if f.AfterSeq > 0 {
		where = append(where, "queue_seq > ?")
		args = append(args, f.AfterSeq)
	}
	query := `SELECT ` + strings.Join(jobColumns, ", ") + ` FROM jobs`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY queue_seq ASC"
	if f.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, f.Limit)
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store %q: List-Abfrage: %w", s.path, err)
	}
	defer rows.Close()

	jobs := []*JobRecord{}
	for rows.Next() {
		rec, err := s.scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store %q: List-Zeile: %w", s.path, err)
		}
		jobs = append(jobs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store %q: List-Lauf: %w", s.path, err)
	}
	return jobs, nil
}

// UpdateState ist ein Compare-and-Swap: SET state=to, nur wenn der
// Ist-Zustand von ist. Passt nichts, kommt ein lauter Fehler mit dem
// tatsaechlichen Zustand.
func (s *Store) UpdateState(jobID, from, to string) error {
	res, err := s.db.Exec(`UPDATE jobs SET state = ? WHERE job_id = ? AND state = ?`, to, jobID, from)
	if err != nil {
		return fmt.Errorf("store %q: UpdateState %q (%s->%s): %w", s.path, jobID, from, to, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	// Nothing doing: Ist-Zustand laut ermitteln, damit die Ablehnung konkret ist.
	var actual string
	err = s.db.QueryRow(`SELECT state FROM jobs WHERE job_id = ?`, jobID).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store %q: UpdateState %q (%s->%s): Job %q: %w", s.path, jobID, from, to, jobID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("store %q: UpdateState %q: Ist-Zustand nicht lesbar: %w", s.path, jobID, err)
	}
	return fmt.Errorf("store %q: UpdateState %q (%s->%s) abgelehnt: Ist-Zustand ist %q, nicht %q", s.path, jobID, from, to, actual, from)
}

// SetResult schreibt das Ergebnis-JSON.
func (s *Store) SetResult(jobID, resultJSON string) error {
	res, err := s.db.Exec(`UPDATE jobs SET result_json = ? WHERE job_id = ?`, resultJSON, jobID)
	if err != nil {
		return fmt.Errorf("store %q: SetResult %q: %w", s.path, jobID, err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	return fmt.Errorf("store %q: SetResult %q: Job %q: %w", s.path, jobID, jobID, ErrNotFound)
}

// ClaimNextJob nimmt den aeltesten queued-Job (FIFO ueber queue_seq) atomar
// an: queued->running als CAS plus started_at (RFC3339) und boot_id in
// derselben Transaktion — so kann der Worker seine Jobs spaeter ueber die
// boot_id wiederfinden (MarkInterruptedRunning). Gibt es keinen queued-Job,
// kommen (nil, nil) zurueck. Verliert der CAS gegen einen fremden Eingriff,
// ist das ein lauter Fehler mit dem Ist-Zustand.
func (s *Store) ClaimNextJob(bootID string) (*JobRecord, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("store %q: Transaktion fuer ClaimNextJob nicht startbar: %w", s.path, err)
	}
	defer func() { _ = tx.Rollback() }()

	var jobID string
	err = tx.QueryRow(`SELECT job_id FROM jobs WHERE state = 'queued' ORDER BY queue_seq ASC LIMIT 1`).Scan(&jobID)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil { // Lesetransaktion schliessen.
			return nil, fmt.Errorf("store %q: COMMIT (ClaimNextJob leer): %w", s.path, err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store %q: ClaimNextJob SELECT queued: %w", s.path, err)
	}

	now := time.Now().Format(time.RFC3339)
	res, err := tx.Exec(`UPDATE jobs SET state = 'running', started_at = ?, boot_id = ? WHERE job_id = ? AND state = 'queued'`,
		now, bootID, jobID)
	if err != nil {
		return nil, fmt.Errorf("store %q: ClaimNextJob UPDATE %q: %w", s.path, jobID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		var actual string
		err := tx.QueryRow(`SELECT state FROM jobs WHERE job_id = ?`, jobID).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("store %q: ClaimNextJob %q: Job verschwunden: %w", s.path, jobID, ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("store %q: ClaimNextJob %q: Ist-Zustand nicht lesbar: %w", s.path, jobID, err)
		}
		return nil, fmt.Errorf("store %q: ClaimNextJob %q: CAS queued->running abgelehnt: Ist-Zustand ist %q, nicht %q", s.path, jobID, actual, "queued")
	}

	rec, err := s.scanJob(tx.QueryRow(`SELECT `+strings.Join(jobColumns, ", ")+` FROM jobs WHERE job_id = ?`, jobID))
	if err != nil {
		return nil, fmt.Errorf("store %q: ClaimNextJob %q nachladen: %w", s.path, jobID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store %q: COMMIT ClaimNextJob %q: %w", s.path, jobID, err)
	}
	return rec, nil
}

// ListRunningByBoot liefert alle running-Jobs mit dieser BootID in FIFO-
// Reihenfolge (queue_seq), vollstaendig inkl. Prozess-Spalten
// (cgroup_path, pgid, start_ticks) — OHNE den Zustand zu aendern. Der
// Worker braucht das fuer den Restart-Kill: die alten Prozesse werden
// bereinigt, BEVOR MarkInterruptedRunning sie als interrupted erklaert.
func (s *Store) ListRunningByBoot(bootID string) ([]*JobRecord, error) {
	rows, err := s.db.Query(`SELECT `+strings.Join(jobColumns, ", ")+` FROM jobs WHERE state = 'running' AND boot_id = ? ORDER BY queue_seq ASC`, bootID)
	if err != nil {
		return nil, fmt.Errorf("store %q: SELECT running (boot %q): %w", s.path, bootID, err)
	}
	defer rows.Close()

	jobs := []*JobRecord{}
	for rows.Next() {
		rec, err := s.scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store %q: running-Zeile (boot %q): %w", s.path, bootID, err)
		}
		jobs = append(jobs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store %q: running-Lauf (boot %q): %w", s.path, bootID, err)
	}
	return jobs, nil
}

// MarkInterruptedRunning setzt alle running-Jobs mit dieser BootID auf
// interrupted und liefert sie zurueck (State schon gesetzt). Jobs mit
// fremder BootID bleiben running — ihr Zaehlen ist Journal-Sache.
func (s *Store) MarkInterruptedRunning(bootID string) ([]*JobRecord, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("store %q: Transaktion fuer MarkInterruptedRunning: %w", s.path, err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(`SELECT `+strings.Join(jobColumns, ", ")+` FROM jobs WHERE state = 'running' AND boot_id = ? ORDER BY queue_seq ASC`, bootID)
	if err != nil {
		return nil, fmt.Errorf("store %q: SELECT running (boot %q): %w", s.path, bootID, err)
	}
	running := []*JobRecord{}
	for rows.Next() {
		rec, err := s.scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("store %q: running-Zeile (boot %q): %w", s.path, bootID, err)
		}
		running = append(running, rec)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store %q: running-Lauf (boot %q): %w", s.path, bootID, err)
	}

	if len(running) > 0 {
		if _, err := tx.Exec(`UPDATE jobs SET state = 'interrupted' WHERE state = 'running' AND boot_id = ?`, bootID); err != nil {
			return nil, fmt.Errorf("store %q: UPDATE interrupted (boot %q): %w", s.path, bootID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store %q: COMMIT interrupted (boot %q): %w", s.path, bootID, err)
	}

	for _, rec := range running {
		rec.State = "interrupted"
	}
	return running, nil
}

// scanJob liest eine Zeile mit jobColumns in einen JobRecord.
func (s *Store) scanJob(sc scanner) (*JobRecord, error) {
	rec := &JobRecord{}
	err := sc.Scan(
		&rec.JobID, &rec.AgentID, &rec.RequestID, &rec.ClientRef, &rec.Capability,
		&rec.OriginJSON, &rec.PayloadJSON, new(string), &rec.State, &rec.QueueSeq,
		&rec.CreatedAt, &rec.StartedAt, &rec.FinishedAt, &rec.ExecID, &rec.Backend,
		&rec.CgroupPath, &rec.PGID, &rec.StartTicks, &rec.BootID, &rec.Attempt,
		&rec.ResultJSON, &rec.LogPath,
	)
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// scanner deckt *sql.Row und *sql.Rows ab.
type scanner interface {
	Scan(dest ...any) error
}
