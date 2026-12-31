# Agenten-Diener Phase 1 (Kern + Supervisor + Mehragenten-Identität) — Implementierungsplan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Go-Daemon `agenten-diener` (Sidecar pro Maschine, Port 8471), der Jobs von **mehreren namentlich bekannten Agenten** über REST und signierten Drop-Ordner annimmt, transaktional idempotent in SQLite queued, über einen Process Supervisor (cgroup v2 / setpgid) mit nachgewiesenem Cleanup ausführt und strukturierte, herkunftsgesättigte Ergebnisse liefert.

**Architecture:** Sidecar pro LAN-Maschine; ein statisches Go-Binary; Capability-Registry als Erweiterungsmechanik; Process Supervisor mit zwei Backends (cgroup v2 mit Selbst-Shim, setpgid als deklariertes Notbackend); Agent Registry mit individuellen Token (nur Hash gespeichert) und Ed25519-Signatur für Drop-Aufträge; Idempotenz über (`agent_id`, `request_id`).

**Tech Stack:** Go 1.22 (GOTOOLCHAIN=local), `modernc.org/sqlite` v1.34.5, `github.com/fsnotify/fsnotify` v1.7.0, `golang.org/x/sys`. Ed25519 und ULID ohne zusätzliche Abhängigkeiten (crypto/ed25519 ist Standard; ULID ~40 Zeilen selbst gebaut). Kein CGO, kein Plugin-Mechanismus.

**Spec:** `/work/hermes/home/agenten_diener/docs/superpowers/specs/2026-12-20-agenten-diener-design-v0.3.md` (Phasenbezug: §14 Phase 1 inkl. §16; Sessions/Services = eigene Pläne)

## Global Constraints

- Go 1.22.2, `GOTOOLCHAIN=local`; Abhängigkeiten exakt: `modernc.org/sqlite v1.34.5`, `fsnotify v1.7.0` (neuere Versionen brauchen Go ≥1.23, gesperrt).
- Bau: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o diener ./cmd/diener` → ein statisches Binary.
- Port 8471/TCP; Token-Header `X-Diener-Token`; ohne Token nur `GET /health`.
- Daten unter `~/.agenten-diener/{inbox,tmp,queue/ingested,inbox/rejected,journal,outbox,logs,capabilities/scripts}`.
- **Identität:** `agent_id` aus Token-Zuordnung (Registry, Token nur als SHA-256-Hash gespeichert, Vergleich timing-safe). Payload darf Identität nur bestätigen, nie ersetzen: Widerspruch → 400, laut. Registrierung nur über lokalen Admin-Subcommand (`diener admin add-agent|rotate-token|add-key|list`), keine Selbstregistrierung.
- **IDs:** `job_id` = serverseitige ULID (48-bit Millisekunden + 80-bit Zufall, Crockford-Base32, 26 Zeichen). `request_id` = Clientfeld. Eindeutiger Index über (`agent_id`,`request_id`). FIFO-Reihenfolge über eigene Spalte `queue_seq`, nicht über ULID.
- **Drop-Signatur:** Umschlag JSON `{key_id, payload_b64, signature_b64}`; signiert werden die exakt dekodierten Payload-Bytes mit Präfix `agenten-diener/drop/v1` + `\x00`; Payload enthält `request_id`, `target_diener_id`, `issued_at`. Prüfung: key_id bekannt, Signatur gültig, `target_diener_id` == eigene Config-Identität (`diener_id`), `issued_at` im Fenster (Default ±900 s), Dateigröße ≤ 1 MB. Private Schlüssel bleiben beim Agenten.
- **Idempotenz:** gleiches (`agent_id`,`request_id`) + gleicher normalisierter Payload → vorhandene `job_id` zurück (kein zweiter Eintrag). Gleiches Schlüsselpaar, anderer Payload → 409 bzw. strukturierte Drop-Ablehnung. Annahme + ID + Queue in **einer** SQLite-Transaktion.
- Cleanup-Zustände exakt: `verified` | `unverified` | `failed`. setpgid meldet **nie** `verified`. Kein stiller Backend-Fallback: Config `auto|cgroup2|setpgid`, unavailable → lauter Startfehler.
- Laute Fehler, keine versteckten Fallback-Ketten. Abgelehnte Inbox-Dateien → `inbox/rejected/` + `.grund.txt`.
- Repo: Gitea `pott/agenten_diener` (`git@2gb-git:pott/agenten_diener.git`), Arbeitsast `agent/hermes`, Lieferast `main`. Commit pro Task, Meldung Deutsch, Präfix `feat:`/`test:`/`fix:`/`chore:`.

## Review Focus

1. **Kaputter/teilweiser JSON in inbox/** → `rejected/` mit Grund, Daemon läuft weiter (Task 10).
2. **Doppelte (`agent_id`,`request_id`)** — REST wie Drop, auch über Diener-Absturz hinweg → genau ein Eintrag; fremder Payload bei gleichem Schlüssel → 409 (Task 3, 10, 12).
3. **Identitätsfälschung:** Token von A, Payload nennt B → 400; unbekanntes Token → 401; manipulierte Drop-Signatur → rejected (Task 4, 5, 10, 12).
4. **Payload-Pfad außerhalb `allowed_roots`** → laute Ablehnung vor Einreihung (Task 1, 8).
5. **Enkel via `setsid` / Diener-Crash mit PID-Reuse** → cgroup `verified` nur bei leerer `cgroup.procs`; Reaper tötet nur bei Startzeit-Übereinstimmung; setpgid nie falsch-`verified` (Task 6, 7, 11, 13).

---

## Dateistruktur

```
go.mod
cmd/diener/main.go                 — Flags, Subcommands "shim"/"admin"/"sign", Wiring, Backend-Selbsttest
internal/config/config.go          — Config (u.a. diener_id, drop_window_sec, max_drop_bytes)
internal/paths/paths.go            — ExpandTilde, ValidateAgainstRoots
internal/ulid/ulid.go              — New(), Validate()
internal/journal/journal.go        — Append(Event{ActorID...}), Query(since, actorID, limit)
internal/store/store.go            — SQLite: jobs (+queue_seq, Idempotenz), Zustands-CAS, Transaktionen
internal/store/agents.go           — Agent-Registry (Token-Hash, Key-ID, active, last_seen)
internal/auth/auth.go              — Token→agent_id (Hash, timing-safe), Middleware
internal/supervisor/supervisor.go  — Backend-Interface, ExecSpec, Handle, Status-Konstanten
internal/supervisor/setpgid.go
internal/supervisor/cgroup2.go
internal/registry/registry.go      — Capability-Registry
internal/caps/exec.go, runscript.go, fileops.go, gpustatus.go, journalq.go
internal/drop/envelope.go          — Umschlag parsen/prüfen (Verify), Signieren (SignPayload)
internal/inbox/inbox.go            — Watcher, Ingest (drop-geprüft), Reconcile, rejected
internal/worker/worker.go          — Pumpe, Slots, Pause/Resume, Retry, StartupRecovery+Reaper
internal/api/api.go                — REST + Filter + /agents
deploy/agenten-diener.service, deploy/deploy_16gb.sh
```

## Kern-Signaturen (gelten über alle Tasks)

```go
// internal/supervisor/supervisor.go
type ExecSpec struct {
    Argv       []string
    Dir        string   // bereits tilde-expandiert und validiert
    Env        []string
    TimeoutSec int
    GraceSec   int      // Default 10
    LogPath    string
}
type Handle struct {
    ExecID     string
    Backend    string   // "cgroup2" | "setpgid"
    PGID       int
    CgroupPath string   // "" bei setpgid
    StartTicks uint64   // /proc/<pid>/stat Feld 22
}
type CleanupStatus string
const (
    Verified   CleanupStatus = "verified"
    Unverified CleanupStatus = "unverified"
    Failed     CleanupStatus = "failed"
)
type Backend interface {
    Name() string
    Available() (bool, string)
    Start(id string, spec ExecSpec) (*Handle, error)
    Wait(h *Handle) (exitCode int, err error)
    Cancel(h *Handle) CleanupStatus
    Cleanup(h *Handle) CleanupStatus // nach normalem Ende: Nachzügler nachweisen
}

// internal/store/store.go
type JobRecord struct {
    JobID, AgentID, RequestID, ClientRef, Capability string
    OriginJSON string  // instance_id, project — Selbstauskunft, ungeprüft gespeichert
    PayloadJSON string
    State string // queued|running|done|failed|cancelled|interrupted|cleanup_failed
    QueueSeq int64
    CreatedAt, StartedAt, FinishedAt string // RFC3339
    ExecID, Backend, CgroupPath string
    PGID int; StartTicks uint64; BootID string
    Attempt int
    ResultJSON, LogPath string
}
func Open(path string) (*Store, error)
func (s *Store) CreateJobIdempotent(r *JobRecord, payloadCanonical string) (jobID string, existed bool, conflict bool, err error)
    // EINE Transaktion: SELECT WHERE agent_id+request_id → fehlt: INSERT (ULID+queue_seq);
    // vorhanden + payload_canonical gleich: existed=true, vorhandene JobID; anderer Canonical: conflict=true
func (s *Store) Get(jobID string) (*JobRecord, error)
func (s *Store) List(f ListFilter) ([]*JobRecord, error) // Status, AgentID, Project, Limit/AfterSeq
func (s *Store) UpdateState(jobID, from, to string) error // CAS; Fehler bei Abweichung
func (s *Store) SetResult(jobID, resultJSON string) error
func (s *Store) MarkInterruptedRunning(bootID string) ([]*JobRecord, error)

// internal/store/agents.go
type Agent struct { AgentID, AgentType, SourceHost, KeyID string; TokenHash string; Active bool; LastSeen string }
func (s *Store) AddAgent(a Agent) error
func (s *Store) RotateToken(agentID, newHash string) error
func (s *Store) AgentByTokenHash(h string) (*Agent, error)
func (s *Store) ListAgents() ([]Agent, error)

// internal/drop/envelope.go
type Envelope struct { KeyID string; PayloadB64 string; SignatureB64 string }
func Verify(env Envelope, lookupKey func(keyID string) (ed25519.PublicKey, error), selfDienerID string, now time.Time, window time.Duration, maxBytes int) (payload []byte, err error)
func SignPayload(priv ed25519.PrivateKey, payload []byte) Envelope

// internal/auth/auth.go
func Middleware(store *store.Store, next http.Handler) http.Handler // 401 ohne/falsches/inaktives Token; AgentID in Request-Kontext
```

---

### Task 1: Grundgerüst, Config, Pfad-Validator

**Files:** `go.mod`, `cmd/diener/main.go` (Platzhalter: Version-Konstante, `--config`, `--home`), `internal/config/config.go`, `internal/paths/paths.go`, Tests: `internal/paths/paths_test.go`, `internal/config/config_test.go`

**Interfaces:** `config.Config{Port int, AllowedRoots []string, MaxConcurrency int, Backend string, Home string, DienerID string, DropWindowSec int, MaxDropBytes int}`; `config.Load(path string) (*Config, error)`; `paths.ExpandTilde(p, home string) string`; `paths.ValidateAgainstRoots(p string, roots []string) error`.

- [ ] **Step 1:** Test `TestExpandTildeLeadingOnly`: `~/a` → `/home/pott/a`; `x/~/a` bleibt unverändert; `~` allein → home. `TestValidateRejectsOutside`: `/etc/passwd` gegen Roots `["/home/pott","/workspace"]` → Fehler mit Pfad im Text; `/home/pott/Machen/x` → nil; Symlink-Escape: Root `/home/pott`, Pfad `/home/pott/link/../../etc` → Fehler (`filepath.Abs` + `EvalSymlinks` vor Vergleich).
- [ ] **Step 2:** `go test ./internal/paths/` — FAIL.
- [ ] **Step 3:** Implementieren; `Load` liest JSON; Defaults: Roots Home + `/workspace` + `~/Machen` + `/work` (nur wenn existent), `Port 8471`, `MaxConcurrency 1`, `Backend "auto"`, `DropWindowSec 900`, `MaxDropBytes 1048576`.
- [ ] **Step 4:** Tests PASS, `go vet ./...` sauber.
- [ ] **Step 5:** Commit `feat: Grundgerüst, Config und Pfad-Validator`.

### Task 2: Journal (mit Akteur)

**Files:** `internal/journal/journal.go`, `journal_test.go`

**Interfaces:** `Event{Time, Kind, ActorID, JobID, Detail string; PID int}`; `New(path string) *Journal`; `Append(e Event) error` (JSONL, O_APPEND); `Query(sinceRFC3339, actorID string, limit int) ([]Event, int, error)` (zweiter Wert = übersprungene kaputte Zeilen; leerer actorID = kein Filter).

- [ ] **Step 1:** Test: 3 Events; `since`-Filter liefert die richtigen zwei; `actorID`-Filter nur dessen Events; kaputte Zeile wird übersprungen und mitgezählt.
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: Journal mit Akteur-Sicht`.

### Task 3: Store — jobs + Idempotenz + FIFO + Agent-Tabelle

**Files:** `internal/store/store.go`, `internal/store/agents.go`, `store_test.go`, `agents_test.go`

**Interfaces:** wie Kern-Signaturen. Schema: `jobs(job_id TEXT PRIMARY KEY, agent_id TEXT NOT NULL, request_id TEXT NOT NULL, payload_canonical TEXT, ..., queue_seq INTEGER NOT NULL)`, `CREATE UNIQUE INDEX ux_agent_request ON jobs(agent_id, request_id)`; `agents(agent_id TEXT PRIMARY KEY, agent_type TEXT, source_host TEXT, key_id TEXT, token_hash TEXT UNIQUE, active INTEGER, last_seen TEXT)`; Migrationstabelle `meta(schema_version INTEGER)`. `MarkInterruptedRunning(bootID)`: `running` mit eigener Boot-ID → `interrupted`; fremde Boot-ID nur zählen.

- [ ] **Step 1:** Tests: `TestIdempotentSame` (zweiter Aufruf → existed, gleiche job_id, ein Row); `TestIdempotentConflict` (gleicher Schlüssel, anderer Canonical → conflict=true, erster Row unverändert); `TestDuplicateAcrossReopen` (Store zu/auf → Idempotenz hält); `TestQueueSeqMonotone` (drei Jobs → aufsteigende queue_seq); `TestAgentsRoundtrip` (AddAgent, AgentByTokenHash, RotateToken → alter Hash findet nichts mehr); `TestUpdateStateCAS`; `TestMarkInterruptedRunning` (eigene BootID → interrupted; fremde bleibt running).
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren (modernc; SELECT-then-INSERT in einer Transaktion, kein UPSERT-Trick für die Canonical-Vergleichslogik). **Step 4:** PASS. **Step 5:** Commit `feat: SQLite-Store mit Idempotenz, FIFO-Sequenz und Agent-Tabelle`.

### Task 4: ULID + Token-Auth

**Files:** `internal/ulid/ulid.go`, `internal/auth/auth.go`, Tests

**Interfaces:** `ulid.New() string`, `ulid.Validate(string) bool`. `auth.Middleware(store, next)`: Token aus `X-Diener-Token` → SHA-256 → `AgentByTokenHash`, nur `active=1`, `subtle.ConstantTimeCompare`; AgentID in Kontext (`auth.AgentIDFrom(r) string`). `last_seen` still aktualisieren (kein Journal-Spam pro Request).

- [ ] **Step 1:** Tests: `TestULIDShape` (26 Zeichen, Crockford-Alphabet, `Validate` falsch bei 25/27 Zeichen und bei `u`/`l`/`i`); `TestMiddlewareHappy` (Kontext-agent_id gesetzt); `TestMiddlewareUnknown` 401; `TestMiddlewareInactive` 401; `TestMiddlewareRotated` (nach RotateToken: altes Token 401, neues 200).
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: ULID und Token-Auth gegen Agent-Registry`.

### Task 5: Admin-Subcommands + Ed25519-Umschlag + Signier-Helfer

**Files:** `cmd/diener/main.go` (Unterbefehle `admin`, `sign`), `internal/drop/envelope.go`, `envelope_test.go`

**Interfaces:** CLI: `diener admin add-agent --agent-id X --type T --host H` (generiert Token, druckt ihn EINMAL, speichert nur Hash); `rotate-token --agent-id X`; `add-key --agent-id X --key-file pub` (32-Byte Hex oder PEM-Public); `list`. `diener sign --key <seed-datei> --payload <datei.json>` → Umschlag-JSON auf stdout. `drop.Verify` wie Kern-Signatur; Präfix-Konstante exakt `agenten-diener/drop/v1\x00`.

- [ ] **Step 1:** Tests: `TestSignVerifyRoundtrip`; `TestTamperedPayload` (ein Byte → Signaturfehler); `TestWrongDienerID` (target != self → Fehler, vor Signaturprüfung ok, aber Ablehnung sicher); `TestExpiredIssuedAt` (±900 s Fenster); `TestOversize` (>1 MB → Fehler vor Signaturarbeit); `TestUnknownKeyID` → Fehler.
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: Admin-Subcommands, Ed25519-Umschlag, Signier-Helfer`.

### Task 6: Supervisor — setpgid-Backend

**Files:** `internal/supervisor/supervisor.go`, `setpgid.go`, `setpgid_test.go`

**Interfaces:** wie Kern-Signaturen. `NewSetpgid() Backend`. Start: `exec.Command` + `SysProcAttr{Setpgid: true}`, stdout/stderr → `LogPath`, `StartTicks` aus `/proc/<pid>/stat`.

- [ ] **Step 1:** Tests: `TestStartWaitExit` (`/bin/sleep 0.1` → 0); `TestCancelKillsGroup` (`sh -c "sleep 30 & sleep 30"` → Cancel → kein Prozess mit dieser pgrp mehr, Status `Unverified`); `TestTimeout` (TimeoutSec 1 auf `sleep 30` → Wait Exit ≠0 in ≤3 s); `TestStartTicksRecorded` > 0.
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: Supervisor setpgid-Backend`.

### Task 7: Supervisor — cgroup-v2-Backend + Shim

**Files:** `internal/supervisor/cgroup2.go`, `cgroup2_test.go`, `cmd/diener/main.go` (Subcommand `shim`)

**Interfaces:** `NewCgroup2(selfExe string) Backend`. `Available()`: cgroup2fs UND Kind-Verzeichnis unter eigener Cgroup anlegbar (Test-Mkdir sofort entfernen). Root: eigene Cgroup (`/proc/self/cgroup`, Präfix `0::`) + `diener/<execID>`. Start: argv `selfExe shim --cgroup <pfad> -- <payload...>`; Shim schreibt eigene PID in `cgroup.procs`, dann `syscall.Exec`; Schreibfehler → Exit 97. `Cancel`/`Cleanup`: `cgroup.kill`=1, warten bis `cgroup.procs` leer (≤ grace_sec), dann Verzeichnis entfernen → `Verified`; sonst `Failed`.

- [ ] **Step 1:** Tests mit Guard `if !cgroupAvailable() { t.Skip("cgroup im Container read-only — Beweis auf 16gb, Task 13") }`: `TestCgroupCleanupVerified` (`sh -c "sleep 30 & sleep 30; wait"` → Cancel → `Verified`); `TestEscapedGrandchild` (`sh -c "setsid sleep 30 & sleep 30"` — Shim ist vor Exec in der Cgroup, also wird das Kind erfasst; erwartet `Verified` + Enkel tot).
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren (Shim-Zweig vor normalem Start: `os.Args[1]=="shim"`). **Step 4:** PASS (lokal SKIP → in Commit-Message vermerken). **Step 5:** Commit `feat: cgroup-v2-Backend mit Selbst-Shim`.

### Task 8: Capability-Registry + `exec` + `run_script`

**Files:** `internal/registry/registry.go`, `internal/caps/exec.go`, `internal/caps/runscript.go`, Tests je Paket

**Interfaces:** `Capability{Name, SchemaJSON string; Handle func(payload json.RawMessage, run RunCtx) (*Result, error)}`; `RunCtx{ActorID, Home, AllowedRoots, ScriptsDir string; Sup supervisor.Backend; LogDir string}`; `Result{ExitCode int, Status string, Detail string}`; `Register`, `Lookup`, `Describe`. `exec`-Payload `{argv, working_dir, env, timeout_sec, grace_sec}`; `run_script`-Payload `{script_name, args, working_dir, ...}` → argv = `<ScriptsDir>/<script_name>` + args (kein Pfad in `script_name`).

- [ ] **Step 1:** Tests: `TestExecEcho`; `TestExecRejectsBadDir` (außerhalb Roots → Fehler vor Start, Mock-Backend zählt 0 Starts); `TestRunScriptRejectsPathTraversal` (`"../x"` → Fehler); `TestRunScriptDropIn` (Skript anlegen, ausführen, Exit 0).
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren (Tilde+Roots-Validierung für `working_dir`; argv direkt, kein Shell-Parser). **Step 4:** PASS. **Step 5:** Commit `feat: Capability-Registry, exec, run_script`.

### Task 9: `file_stat`, `file_fetch`, `gpu_status`, `journal_query`

**Files:** `internal/caps/fileops.go`, `gpustatus.go`, `journalq.go` + Tests

**Interfaces:** `file_stat` → `{exists, size, sha256}`; `file_fetch` → Base64, Deckel 10 MB (darüber Fehler mit Größe); `gpu_status` → `nvidia-smi --query-compute-apps=pid,used_memory --format=csv,noheader` + `/proc/<pid>/comm`; fehlendes nvidia-smi → `{available:false, grund}`; `journal_query` → `{events:[...]}`.

- [ ] **Step 1:** Tests: stat/fetch Temp-Datei (sha256 gegen bekannte Konstante); 11 MB → Fehler; gpu_status ohne nvidia-smi im PATH → `available:false`; journal_query gegen Task-2-Journal.
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: Datei-, GPU- und Journal-Capabilities`.

### Task 10: Inbox mit signierten Umschlägen

**Files:** `internal/inbox/inbox.go`, `inbox_test.go`

**Interfaces:** `New(layout, store, reg, j, dropCfg) *Inbox`; `IngestOnce()` (Scan + fsnotify rufen dasselbe): Datei parsen als Umschlag → `drop.Verify` (lookupKey aus Store) → Payload parsen + Schema-Check → `CreateJobIdempotent` → Erfolg/existed: Datei atomar nach `queue/ingested/<job_id>.json` (existed: als `dupe-<job_id>.json`); Ablehnung: `inbox/rejected/<name>.json` + `.grund.txt`. `Reconcile()` beim Start: `queue/ingested/` gegen Store; fehlender Job → neu einreihen; **gespeicherte Annahme schlägt abgelaufenes Zeitfenster** (ingested-Datei ist der Annahmebeleg).

- [ ] **Step 1:** Tests: `TestSignedHappy` (signiert mit Testschlüssel → queued, job_id im ULID-Format); `TestBadSignature` → rejected + Grund; `TestPlainJSONRejected` (unsigniert → rejected, Grund "kein Umschlag"); `TestReplaySameRequest` (zweimal gleicher Umschlag → eine job_id, zweite als dupe markiert); `TestReconcileCrashWindow` (Datei in ingested, Job fehlt → Reconcile reiht ein; bereits im Store → keine Doppelung); `TestExpiredButAccepted` (issued_at abgelaufen, aber Datei in ingested → Reconcile reiht ein).
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: signierte Inbox mit Idempotenz und Crashfenster-Abgleich`.

### Task 11: Worker-Pumpe (Slots, Pause, Retry, StartupRecovery+Reaper)

**Files:** `internal/worker/worker.go`, `worker_test.go`

**Interfaces:** `New(store, reg, sup, j, outboxDir, logDir, maxConc int) *Worker`; `Run(ctx)` (FIFO über queue_seq); `Pause()`, `Resume()`; `StartupRecovery(bootID string)`: `MarkInterruptedRunning` + Reaper pro Ergebnis (Handle rekonstruieren; cgroup: `cgroup.kill` nur wenn Verzeichnis existiert und Startzeit-Prozess zu `StartTicks` passt; setpgid: nur wenn `/proc/<pgid>/stat`-Startzeit == gespeichert; sonst `stale_pid` ohne Kill) + Outbox-Ergebnis `status:"interrupted"`. Journal-Events mit ActorID.

- [ ] **Step 1:** Tests (Mock-Backend mit Zählern, steuerbare Wait-Kanäle): `TestSerialSlots` (maxConc=1, zwei queued → nie zwei running); `TestPauseResume`; `TestRetryOnlyOnTimeout` (Timeout + max_retries=1 → genau zwei Starts; nonzero-Exit → genau ein Start); `TestStartupRecoveryInterrupts` (running+eigene BootID → interrupted + Outbox-Datei; Mock-Handle mit falscher Startzeit → kein Kill-Aufruf).
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: Worker-Pumpe, Recovery und Reaper`.

### Task 12: REST-API + main-Wiring

**Files:** `internal/api/api.go`, `cmd/diener/main.go` (voll), `api_test.go`

**Interfaces:** Routen Spec §6 **plus** `GET /api/v1/agents` (ohne Credentials/Felder) und `GET /api/v1/jobs?agent_id=&project=&status=&limit=&after_seq=`. `POST /jobs`: Payload-`agent_id` ≠ Token-Identität → 400; fehlt → Token-Identität gesetzt; existed → 200 mit vorhandener job_id; conflict → 409; Schema-Fehler → 400. `GET /health` ohne Token: Version, Uptime, Backend + `backend_reason`. `main`: Config, Backend-Auswahl (`auto`: cgroup2 wenn Available, sonst setpgid; fest konfiguriert + unavailable → Start abbrechen), Store/Journal/Registry/Inbox/Worker/API verkabeln, Inbox-Watcher, SIGTERM-Handler.

- [ ] **Step 1:** Tests (`httptest`): `TestAuthRequired` (401 ohne Token, /health frei); `TestPostHappy` (201, ULID, Store queued); `TestIdempotentReplay` (200, gleiche job_id, ein Row); `TestConflict` (409); `TestIdentityMismatch` (400); `TestFilterAgentAndProject`; `TestAgentsListNoSecrets` (kein token_hash/key_id-Inhalt in Antwort); `TestCancelCallsWorker`.
- [ ] **Step 2:** FAIL. **Step 3:** Implementieren. **Step 4:** PASS. **Step 5:** Commit `feat: REST-API mit Filtern, Idempotenz und main-Wiring`.

### Task 13: Deployment + Live-Abnahme auf 16gb (Kern + §16.5)

**Files:** `deploy/agenten-diener.service` (User-Unit, `ExecStart=%h/.local/bin/agenten-diener --config %h/.agenten-diener/config.json`, `Restart=on-failure`), `deploy/deploy_16gb.sh`, Protokoll `docs/abnahme-16gb-<datum>.md`

- [ ] **Step 1:** Bau + sha256; Binary/Unit/Config per base64-SSH nach 16gb; Config mit `diener_id:"16gb"`, AllowedRoots Home/`~/Machen`/`/workspace`. `diener admin add-agent` für `hermes-16gb` und `test-zwei`; ausgegebene Token in `~/.agenten-diener-token/` (chmod 600); Ed25519-Key-Paar für Hermes generieren (Privatteil beim Agenten im Container unter `~/.agenten-diener-keys/`, Public per `add-key`).
- [ ] **Step 2:** `systemctl --user enable --now agenten-diener`; `curl localhost:8471/health` → `backend:"cgroup2"` (Delegations-Nachweis im Feld).
- [ ] **Step 3:** Kern-Abnahme: (a) `run_script`-Drop-In `echo.sh` → done; (b) exec `sh -c "sleep 30 & sleep 30; wait"` → cancel → `cleanup_status:"verified"`, keine Prozesse; (c) Langläufer-Job, `systemctl --user kill -s KILL agenten-diener` → Neustart → Job `interrupted`, Kind tot, Cgroup weg; (d) signierter Drop-Auftrag (via `diener sign`) → done; (e) `working_dir:"/etc"` → rejected mit Grund.
- [ ] **Step 4:** Mehragenten-Abnahme (§16.5): zwei Agenten, gleichnamige Aufträge → getrennte ULIDs/Logs; Payload nennt fremde Identität → 400; unbekanntes Token → 401; manipulierte Signatur → rejected; Replay (REST und Drop) → genau ein Eintrag, auch nach `kill -9` zwischen Annahme und Ausführung; Filter `agent_id`/`project` korrekt; Token-Rotation: Historie unverändert; grep über Journal + Logs nach beiden Klartext-Token → 0 Treffer.
- [ ] **Step 5:** Gitea-Push `agent/hermes` (Repo `pott/agenten_diener` vorher anlegen — Nutzer kurz informieren); Protokoll committen; Rückmeldung an Nutzer mit Berechtigung für Rollout klapp (tmux dort = Phase-2-Thema).

---

## Selbstprüfung (durchlaufen 2026-12-20, v0.3-Scope)

- Spec-Abdeckung §14 Phase 1 + §16: REST ✓ (12), signierter Drop ✓ (5,10), SQLite/ULID/Migration ✓ (3,4), Agent Registry + Rotation ✓ (3,4,5), transaktionale Idempotenz ✓ (3,10,12), Herkunftsfilter ✓ (12), FIFO via queue_seq ✓ (3,11), Abnahme §16.5 ✓ (13). Session-Owner/Transfer bewusst Phase 2 (Sessions sind eigener Plan).
- Typkonsistenz: `JobRecord`, `Handle`, `CleanupStatus`, `Envelope`, `Agent`, `RunCtx.ActorID` überall identisch.
- Review-Focus-Abdeckung: 1→T10, 2→T3/T10/T12, 3→T4/T5/T10/T12, 4→T1/T8, 5→T6/T7/T11/T13.

---

## Task 14 (Phase-2-Nachtrag, Nutzer 21.12.): Setup-Selbstprüfung + Installation

Der Diener bringt `setup` als Unterbefehl mit (Nutzer: "das setup zur installation muß prüfen ob alles da ist und eine installation verlangen oder machen").

**Files:** `internal/setup/setup.go`, `cmd/diener/main.go`, `setup_test.go`

- `diener setup --check` (read-only, immer laut, Exit 0/1): prüft auf der Maschine — cgroup2 Available()+Delegation (sonst setpgid-Hinweis), tmux vorhanden+Version (Session-Caps brauchen ihn), Port 8471 frei, systemd --user erreichbar + linger gesetzt, Home/Verzeichnisse beschreibbar, allowed_roots existieren. Ausgabe: eine Zeile je Prüfpunkt OK/FEHLT + bei FEHLT exakter Befehl zur Behebung (z.B. `sudo apt-get install -y tmux`, `loginctl enable-linger $USER`).
- `diener setup --install` (nur explizit): macht alles ohne root: Verzeichnisse anlegen, Config-Skelett (bestehende niemals überschreiben), systemd --user Unit schreiben + enable, linger setzen; für root-Pflichtiges (tmux): `sudo -n` Versuch, sonst lauter Hinweis + Exit 1. Keine versteckten Ketten: jeder Schritt meldet was er tat.
- Tests: Prüfpunkt-Logik als reine Helfer (Input → OK/FEHLT+Befehl) table-getestet; tmux-Version-Parsing; Config-Skelett schreibt nicht über bestehende.

---

## Task 15 (Nachtrag, Nutzer 21.12.): stdout_tail im Ergebnis

Problem: das Ergebnis verweist nur auf `log_path`; ein Agent ohne Lesezugriff auf die
Zielmaschine muss second-hop `file_fetch` machen.

- `worker.WriteResult` liest das **Ende der Logdatei (letzte 4096 Byte, rune-sicher —
  nicht mitten in einem UTF-8-Zeichen abschneiden)** und bettet es als
  `"stdout_tail": "..."` ins Outbox-JSON ein; bei Kürzung `"stdout_truncated": true`.
- Leere/kaputte Logdatei → leerer String + lautes Detail, kein Weglassen des Felds.
- GET /jobs/{id} bettet das Outbox-JSON wie bisher ein — Feld kommt automatisch durch.
- Tests: Tail-Helfer table-getestet (kurz, exakt 4096, lang, UTF-8-Mehrbayten an der
  Schnittkante, fehlende Datei).

## Task 16 (Nachtrag, Nutzer 21.12.): diener-cli — das Agenten-Werkzeug

Zweites statisches Binary `cmd/diener-cli` (stdlib pur), damit JEDER Agent mit Shell den
Diener bedient. MCP-Wrapper später obendrauf (Nutzer: "klingt robuster als MCP-Server").

- Fleet-Config `~/.diener-cli.json`: `{"hosts": {"klapp": "http://klapp:8471", ...},
  "agent": "hermes", "token_dir": "~/.agenten-diener-token/"}`. Unbekannter Host →
  lauter Fehler mit Liste der bekannten Hosts (keine Rät-Kette).
- Unterbefehle:
  - `submit --host H --cap C (--argv '["make","-j4"]' | --payload-json '{"...":...}')
     [--request-id R (Default: generierter ULID)] [--project P] [--wait] [--timeout S]`
  - `status --host H JOBID`  —  `cancel --host H JOBID`  —  `jobs --host H [--status s] [--limit n]`
  - `caps --host H`  —  `fleet` (hosts + Health je Host, einer pro Zeile)
- Token: `token_dir/<agent>` (chmod-600-Datei), `--agent A` überschreibt; fehlt Datei →
  lauter Fehler mit Pfad.
- `--wait`: pollt 1s/2s/4s (Deckel `--timeout`, Default 600 s) bis terminal; gibt das
  komplette Ergebnis-JSON (inkl. stdout_tail aus Task 15) auf stdout aus.
- Exit-Codes: done→0; failed/timeout/cancelled/interrupted→1; Transport/Config→2.
- request_id-Default ULID (aus internal/ulid) → Idempotenz geschenkt; `--request-id`
  erlaubt bewusst gleiches Wiederverwenden.
- Tests: httptest-Server (submit/wait/cancel/jobs/caps), Config-Parsing, argv→payload,
  Exit-Code-Mapping, unbekannter Host, fehlender Token.

## Task 18 (Nachtrag, Nutzer 21.12.): self_restart — der Diener startet sich selbst neu

Nutzer: "ein diener muss praktisch sein. und nicht hemmen." Grundsatz: der Diener
beendet sich SELBST, der Supervisor (systemd Restart=always) holt ihn zurück. Niemals
`systemctl restart` als Job (Kind im eigenen cgroup-Baum würde das Ergebnis ersticken).

- Neue Capability `self_restart`, Payload {} (optional {"reason": "..."} im Detail).
- Supervisor-Gate VOR Annahme: /proc/1/comm == systemd UND Daemon läuft als systemd-Unit
  (INVOCATION_ID oder NOTIFY_SOCKET in der Prozessumgebung). Sonst lauter Fehler
  "kein Supervisor, der mich zurückholt" + Hinweis auf setup --install.
- Ablauf: neue Aufträge annehmen -> stoppen; laufende Jobs drainen (Default 30 s,
  Payload drain_sec 1..300); dieses Job-Ergebnis (status done, Detail mit reason)
  ZUERST ins Outbox schreiben, Journal-Eintrag mit Akteur; dann Exit 0.
- Units: setup renderUnit ergänzt Restart=always + RestartSec=2 (bestehende Units
  werden beim nächsten setup --install erneuert; Rollout-Schritt dokumentieren).
- Tests: Gate-Tabelle (kein systemd / keine Unit-Umgebung -> loud), Drain-Zeitachse
  (Mock-Jobs enden vor Exit), Outbox-vor-Exit-Reihenfolge (Test liest Outbox-Datei
  nach Run-Ende), drain_sec-Grenzen.

## Task 19 (Nachtrag, Nutzer 21.12.): update_stage — Binary-Austausch mit Rückweg

- Neue Capability `update_stage`: payload {"source_path": "...", "verify_args": ["--help"]
  (Default), "drain_sec": 30}. Der Agent hat den neuen Binary vorher hingeschoben
  (scp/file_write) — der Diener führt ihn NICHT als Root und lädt ihn nicht herunter.
- Schritte (jeder Fehler laut, Abbruch ohne Nebenwirkung):
  1. source_path: reguläre Datei, >= 1 MB, lesbar.
  2. Verifikation: source_path + verify_args ausführen (gleicher User, Timeout 10 s,
     Exit 0 verlangt; Ausgabe nur als Tail im Detail).
  3. Aktuellen Pfad via os.Executable; aktuelle Version -> <pfad>.vorher kopieren
     (überschreibt alte .vorher, meldet das).
  4. source_path -> Binary-Pfad per rename (gleites Dateisystem; EXDEV -> lauter
     Fehler "über Dateisysteme hinweg nicht möglich").
  5. chmod 0755. Ergebnis: alt/neu sha256 im Detail.
- Rückweg ist update_stage mit source_path=<pfad>.vorher. Kein automatischer Rollback.
- Jobs, die während des Austauschs laufen, bleiben unberührt (alter Inode läuft weiter).
- Tests: Happy-Pfad (Mini-Elf-Binary gegen --help, .vorher vorhanden, sha im Detail),
  Quelle fehlt/zu klein/Verifikation schlägt fehl (Exit ungleich 0) -> keine
  Binäränderung, EXDEV-Simulation (Cross-Mount nur wenn möglich, sonst SKIP mit Grund),
  .vorher-Überschreiben wird gemeldet.

---

## Nachtrag: Task 21 — DIENER_PORT (Umgebungsvariable ueber Config)

Auftrag Nutzer 22.12.2026. Port ist bereits per config.json konfigurierbar; neu ist
die Override-Variable:

- `DIENER_PORT` (beim Daemon-Start gelesen): gueltige Zahl 1..65535 ueberschreibt
  den Wert aus der Config (Prioritaet: DIENER_PORT > config.json > Default 8471).
- Leere Variable = nicht gesetzt. Ungueltiger Wert (kein Integer, <1, >65535) =
  **lauter Startfehler mit Exit != 0**, kein Raten, kein Weiterlaufen mit Default.
- Journal-Eintrag beim Start: Portquelle nennen (variable|config|default).
- /health bleibt unveraendlich (Port ist dort nicht noetig).
- Tests: Prioritaetenvierer (nur Default, nur Config, Config+Variable, Variable
  ungueltig -> Fehler), leere Variable ignoriert.
- Commit: `feat: DIENER_PORT — Umgebungs-Override fuer den Dient-Port`.

## Nachtrag: Task 22 — TLS als optionales Addon (Plan 2026-12-21-addon-tls umsetzen)

Auftrag Nutzer 22.12.2026. Massgeblich ist der fertige Plan
`docs/superpowers/plans/2026-12-21-agenten-diener-addon-tls.md` (Tasks A–D dort).
Kurzfassung der Abnahme-Kriterien:

- A: Config-Feld `tls {cert,key}`; gesetzt => ListenAndServeTLS, fehlendes Cert =>
  lauter Startabbruch (kein HTTP-Notbetrieb); `/health` traegt `tls: true|false`.
- B: `setup --tls-init` erzeugt CA + Server-Zert (SAN hostname/localhost/IPs,
  ECDSA P-256, 825 Tage, stdlib pur); idempotent (CA wiederverwenden).
- C: `setup --install` fragt interaktiv `TLS aktivieren? (J/N) [N]`; nicht-interaktiv
  immer N mit Meldung; `setup --check` zeigt TLS-Pruefpunkt inkl. Gueltigkeit.
- D: Tests (Parsing, Cert-Roundtrip, httptest ueber TLS, Setup-Frage J/N/nicht-interaktiv);
  vet/gofmt clean; deutsche Commits.
- Grundhaltung eisern: Default bleibt HTTP; KEIN Fallback in irgendeine Richtung;
  bestehende Configs unveraendert gueltig.
- Auslieferung NACH Abnahme: Binary auf alle 5 Maschinen; Config ohne tls-Feld =>
  Verhalten unveraendert. (Auslieferung ist Controller-Schritt, nicht Task des
  Implementisten.)
