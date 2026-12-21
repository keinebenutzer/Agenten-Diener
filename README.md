# Agenten-Diener

Ein kleiner Daemon (Go, statisches Einzel-Binary), der auf jedem Rechner eines
Heim-/Labor-Netzes läuft und KI-Agenten (oder Menschen) **Aufträge asynchron
ausführen** lässt: einreichen, warten, sauberes Ergebnis bekommen — und vor
allem: **keine verwaisten Prozesse**, wenn etwas schiefgeht oder der Agent
verschwindet.

Grundprinzip: **Helfer, nicht Pförtner.** Der Diener erteilt keine
Genehmigungen und schränkt nichts ein. Er arbeitet die Aufträge sauber ab,
meldet Fehler laut und ehrlich, und räumt seine Prozesse garantiert auf.

## Warum

Direkt per SSH gestartete Prozesse werden bei Abbruch der Session an init
weitergereicht — sie laufen als Waisen weiter und blockieren Ressourcen
(GPU, Ports). Der Diener besitzt die Prozesse vor Ort in einer eigenen
cgroup (Linux cgroup v2) und tötet den gesamten Baum nachweislich ab.

- Backend **cgroup2** (bevorzugt): als einziger Nachweis `cleanup: verified`
  (= cgroup leer UND Verzeichnis entfernt).
- Backend **setpgid** (Notbetrieb auf cgroup-v1-Systemen): Prozessgruppen-Kill,
  meldet grundsätzlich nur `unverified` — ehrlich statt falscher Garantie.

## Bau

Voraussetzung: Go ≥ 1.22 (stdlib plus zwei pinne Abhängigkeiten).

```bash
GOTOOLCHAIN=local CGO_ENABLED=0 go build -o agenten-diener ./cmd/diener
go test ./...
```

## Einrichtung auf einem Rechner

```bash
./agenten-diener setup --check     # read-only: cgroup-Delegation, tmux, Port,
                                   # systemd --user + Linger, Verzeichnisse —
                                   # bei FEHLT steht der Behebungsbefehl dabei
./agenten-diener setup --install   # Verzeichnisse, Config-Skelett (überschreibt
                                   # nie), systemd-User-Unit, Linger;
                                   # startet den Daemon NICHT von selbst
systemctl --user start agenten-diener.service   # Start bleibt ein eigener Schritt
```

Ohne systemd (z. B. Devuan): Daemon manuell starten
(`agenten-diener --config ~/.agenten-diener/config.json`) und den Start in die
Init-Schicht des Systems eintragen.

Konfiguration: `~/.agenten-diener/config.json` (Port Default 8471,
`max_concurrency` Default 1, Backend `auto`, Timeout-Deckel
`job_default_timeout_sec` 3600, Pfad-Whitelist `allowed_roots`).

## Benutzung

Agent anlegen (Token wird genau einmal angezeigt, gespeichert nur der
SHA-256-Hash):

```bash
./agenten-diener admin add-agent --agent-id hermes --type hermes --host rechner-a
# Token sicher ablegen, z. B. ~/.agenten-diener-token/hermes (chmod 600)
```

Auftrag einreichen und abholen:

```bash
T=$(cat ~/.agenten-diener-token/hermes)
curl -X POST http://127.0.0.1:8471/api/v1/jobs \
  -H "X-Diener-Token: $T" -H "Content-Type: application/json" \
  -d '{"capability":"exec","payload":{"argv":["/bin/echo","hallo"],"timeout_sec":30},
       "request_id":"beispiel-1"}'
curl -H "X-Diener-Token: $T" http://127.0.0.1:8471/api/v1/jobs/<job_id>
```

`request_id` macht die Einreichung idempotent: gleiche Anfrage noch einmal →
dieselbe Job-ID, kein zweiter Lauf.

### API (Port 8471, Header `X-Diener-Token`)

| Route | Zweck |
|---|---|
| `GET /health` | Status ohne Token (Backend + Begründung) |
| `GET /api/v1/capabilities` | Selbstbeschreibung inkl. JSON-Schema |
| `POST /api/v1/jobs` | Auftrag einreichen |
| `GET /api/v1/jobs?agent_id=&project=&status=&limit=&after_seq=` | Liste (Cursor) |
| `GET /api/v1/jobs/{id}` | Einzeljob inkl. Ergebnis |
| `POST /api/v1/jobs/{id}/cancel` | Abbrechen (Prozessbaum wird getötet) |
| `POST /api/v1/queue/pause` / `resume` | Pumpe anhalten/weiter |
| `GET /api/v1/agents` | Agentenliste ohne jegliche Secrets |
| `GET /api/v1/journal` | Ereignisprotokoll (JSONL, filterbar) |

### Capabilities (Katalog v1, wächst modular)

`exec` (argv direkt, kein Shell-Parser), `run_script` (Skript aus
`~/.agenten-diener/scripts/`), `file_stat`, `file_fetch` (Base64, 10-MB-Deckel),
`gpu_status` (read-only-Auskunft), `journal_query`.

### Drop-Inbox (auftrag als signierte Datei)

Für Agenten ohne HTTP-Zugang: signierten Umschlag (Ed25519) als JSON in
`~/.agenten-diener/inbox/` ablegen; der Diener nimmt ihn atomar an, lehnt
Manipuliertes laut in `inbox/rejected/` ab. Signieren mit
`agenten-diener sign --key … --payload … --key-id …`.

## Verhalten in Kurzform

- Laute Fehler, keine versteckten Fallback-Ketten; jeder Zustand ist messbar
  gemeldet (`done/failed/timeout/cancelled/interrupted`,
  `cleanup: verified/unverified/failed`).
- Daemon-Neustart: laufende Jobs werden `interrupted` (kein automatischer
  Wiederanlauf), alte Prozesse werden vorher über ihre cgroup bzw. per
  Startzeit-Gate (PID-Recycling-Schutz) getötet.
- Auth: statisches Token pro Agent; optional Ed25519-signierte Aufträge mit
  Herkunftsprüfung.
