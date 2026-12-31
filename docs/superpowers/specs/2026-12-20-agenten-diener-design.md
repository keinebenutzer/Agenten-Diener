# Agenten-Diener — Design

**Datum:** 2026-12-20 · **Status:** zur Abnahme · **Quelle:** `~/Downloads/Agenten-Diener.md` (Rohentwurf des Nutzers, klapp)

## 1. Absicht und Warum

KI-Agenten (Hermes, opencode, aider, DeerFlow) arbeiten im LAN über SSH und Terminal. Dabei wiederholen sich mechanische Fehler: abgebrochene Sessions, Escaping-Pannen, blockierende Langläufer, und vor allem **Waisen-Prozesse** (klapp 13.12.: ein gestorbener Serve hinterlässt drei `llama-server` auf der 4-GB-Karte; der nächste Start prallt ab). Der Agent soll einen **Angestellten** bekommen: ein robuster Daemon **vor Ort auf jeder Maschine**, der Aufträge annimmt, sauber ausführt, aufräumt und strukturierte Ergebnisse liefert.

Der Diener ist **Helfer, nicht Pförtner**. Er erteilt keine Genehmigungen und schränkt nichts ein. Der Agent kann weiterhin direkt per SSH arbeiten. Der Diener ist die bessere Wahl, nicht die einzige.

## 2. Ziele

- Aufträge asynchron einreichen (REST **und** Drop-Ordner), ID erhalten, Ergebnis strukturiert abholen.
- Jeder vom Diener gestartete Prozess gehört ihm: eigene Prozessgruppe, hartes Timeout, **besenreines Aufräumen** — ein Diener-Job hinterlässt nie eine Waise.
- Queue ist persistent (Neustart des Dieners/Daemons überlebt Jobs), steuerbar (List, Cancel, Pause).
- Auskunftsfähigkeit: GPU-Belegung, Journal (wer/wann/was/PID), Fähigkeitsliste.
- Deploybar auf allen LAN-Maschinen (16gb, 8gb, 2gb, klapp, 0gb) als **ein statisches Go-Binary** in < 1 Minute pro Maschine.

## 3. Nicht-Ziele

- Keine Genehmigungs-/Rechte-Mechanik, kein "nur über den Diener".
- Keine Windows-Anbindung im MVP (Nutzerentscheid 12.12.: Windows ist kein Kontrollziel mehr).
- Keine zentrale Orchestrierungs-Ebene (kein C im MVP; Ausbaustufe bleibt möglich).
- Kein Scheduler/Cron-Ersatz, kein CI.

## 4. Anti-Ziele

- Ein Diener, der durch Abwesenheit Arbeit *verhindert* (Zwang) — er soll Arbeit *ermöglichen*.
- Ein God-Daemon, der alles kann — der Fähigkeitskatalog wächst nur nach Betriebsbefund.
- Ergebnisse als Terminal-Wüste — alles strukturiert (JSON), Voll-Log als Datei-Pfad.

## 5. Architektur (gewählt: B — Sidecar pro Maschine)

**Prüfwege:** A (zentraler Diener, SSH auf Fremdrechner) verworfen — SSH-Session-Abbruch reicht remote-Kindprozesse an init/systemd weiter, die Waisen-Falle bliebe auf genau den Maschinen, die sie am meisten stört. C (Hybrid mit Status-Zentrale) ist später aus B herauswachsbar, braucht aber jetzt niemand.

Jede Maschine läuft ihren eigenen Diener:

```
Agent (Hermes & Co.)  --HTTP :8471-->  agenten-diener (Go, statisch)
                                          ├── REST-API (Token)
                                          ├── Inbox-Watcher (inotify, atomares mv)
                                          ├── Queue (SQLite, persistent)
                                          ├── Worker (Prozessgruppe, Timeout, Cleanup)
                                          ├── Journal (appendbar, abfragbar)
                                          └── Capability-Registry (modular, s. 7)
```

- **Port:** 8471/TCP auf allen Maschinen, gebunden an die LAN-Schnittstelle.
- **Auth:** ein statisches Token pro Maschine in `~/.agenten-diener/token`; ohne Token nur `GET /health`. Kein Benutzerwechsel: der Diener läuft als der normale Maschinen-Benutzer (`pott`), weil er dessen Modelle, CUDA-Umgebung und Dateien braucht. (Meine Setzung gegenüber dem Rohentwurf mit `agent-worker`+sudoers — Begründung: LAN-vertraut, sonst wäre Engine-Start gegen dessen Home unmöglich.)
- **Verzeichnisse:** `~/.agenten-diener/{inbox,tmp,queue,journal,outbox,logs,capabilities}`.
- **Prozess-Hygiene (Kernversprechen):** jeder Kindprozess startet mit `setpgid`; Job-Ende (Erfolg, Fehler, Timeout, Cancel) → `SIGTERM` an die Gruppe, nach `grace_sec` (Default 10 s) `SIGKILL` an die Gruppe. Der Diener selbst wird als systemd-Unit geführt; `Restart=on-failure`. Bleibt der Diener tot, leben seine Kinder weiter — deshalb schreibt jeder laufende Job seine PGID in die Queue und der Diener räumt beim Hochfahren auf (Reaper-Lauf: verwaiste PGIDs aus der Queue killen). **Reaper-Treffercheck (Fremd-Review 20.12.):** vor dem Kill vergleicht der Reaper die in der Queue gespeizierte Startzeit (`/proc/<pgid>/stat`, Feld starttime) mit der laufenden — nur bei Übereinstimmung wird gekillt, sonst gilt die PGID als neu vergeben und der Eintrag ruht als `interrupted`.
- **Inbox-Eindeutigkeit (Fremd-Review 20.12.):** eine eingelesene Inbox-Datei wird **vor** der Abarbeitung atomar aus `inbox/` nach `queue/ingested/` verschoben und die Job-ID in SQLite geschrieben. Ein Neustart des Dieners kann denselben Auftrag nicht ein zweites Mal einreihen; doppelte `job_id` wird laut abgelehnt.
- **Neustart-Semantik (Setzung nach Builder-Check):** ein beim Diener-Tod laufender Job wird nach dem Hochfahren als `interrupted` markiert (Ergebnis-JSON mit Grund, PGID-Cleanup nachgetragen). **Kein Auto-Requeue** — der Agent sieht es laut in der Queue und entscheidet. (Begründung: Nutzerprinzip "keine versteckten Fallback-Ketten, laute Fehler".)
- **Nebenläufigkeit (Setzung):** `max_concurrency` pro Maschine in der Config, **Default 1 (serial)**. GPU-Maschinen bleiben bei 1 (Q4/Q6 nie parallel), CPU-Maschinen können später hochdrehen. Worker-Design: Pool mit konfigurierbaren Slots.

## 6. API v1

| Methode & Pfad | Funktion |
| :--- | :--- |
| `POST /api/v1/jobs` | Job einreichen (JSON), gibt `job_id` zurück |
| `GET /api/v1/jobs` | Queue-Übersicht (Status: queued/running/done/failed/cancelled) |
| `GET /api/v1/jobs/{id}` | Status oder fertiges Ergebnis-JSON |
| `POST /api/v1/jobs/{id}/cancel` | Sauber abbrechen (SIGTERM → SIGKILL auf Gruppe) |
| `POST /api/v1/queue/pause` / `resume` | Abarbeitung an/aus |
| `GET /api/v1/capabilities` | Selbstbeschreibung: was dieser Diener kann (Name, Schema, Version) |
| `GET /api/v1/gpu` | Auskunft: Prozesse mit VRAM (nvidia-smi), freie MiB — Information, kein Schloss |
| `GET /api/v1/journal?since=...` | Wer/wann/was/PID/Exit |
| `GET /health` | Ohne Token: alive, Version, Uptime |

Drop-Eingang: Agent schreibt nach `tmp/` und verschiebt atomar nach `inbox/` (z. B. `job_4711.json`); der Diener vergibt die ID (Client-Vorschlag wird übernommen, sonst generiert), validiert gegen das Capability-Schema und reiht ein. Abgelehnte Dateien landen in `inbox/rejected/` mit Grund.

## 7. Modularität: der Fähigkeitskatalog

Grundprinzip nach Nutzervorgabe: statischer Freund, aber der Katalog wächst im Betrieb.

- **Capability = ein Go-Paket**, das sich bei Start in eine Registry einträgt: `Name`, `Schema` (JSON-Schema der Payload), `Handler`. Registry-Eintrag ist die einzige Wahrheit; `/capabilities` liefert sie.
- **Neue Fähigkeit = neue Datei + Rebuild.** Der Rebuild ist kreuzkompiliert ~30 s, Deploy = ein Binary tauschen. Kein Plugin-.so-Mechanismus (Bruchgefahr, keine Windows-/glibc-Bindung, verlorene Statik).
- **Der universelle Adapter:** die Capability `run_script` (Benennung eines Skripts aus `capabilities/scripts/` + Argumentliste) deckt die meisten Betriebsbefunde ab, **ohne** neuen Build — neue Skripte sind Drop-Ins. Das ist die schnelle Erweiterung; Go-Pakete sind die dauerhafte.

**Katalog v1 (bewusst klein):**
1. `exec` — direktes argv-Kommando (kein Shell-Parser → keine Escaping-Falle), cwd/Env/Timeout als Felder.
2. `run_script` — benanntes Skript aus dem Skript-Ordner, Argumente als Liste.
3. `gpu_status` — VRAM-Belegung und Halter (read-only).
4. `file_stat` / `file_fetch` — Existenz, Größe, sha256; kleine Dateien abholen (Base64, Deckel 10 MB).
5. `journal_query` — eigene Historie durchsuchen.

Alles Weitere (Engine-Start-Rezepte, Build-Batterien, Datei-Verteilung …) kommt, wenn der Betrieb es zeigt — als Registry-Paket oder `run_script`-Drop-In.

## 8. Auftrags- und Ergebnisformat

Auftrag (Auszug, wie Rohentwurf, mit Diener-Feldern):

```json
{
  "job_id": "4711",
  "client_ref": "build-kernel-module",
  "capability": "run_script",
  "payload": { "script_name": "compile_project.sh", "args": ["--release"], "working_dir": "~/Machen/projekt" },
  "constraints": { "timeout_sec": 300, "grace_sec": 10, "max_retries": 0 }
}
```

**Retry-Semantik (Setzung nach Builder-Check):** `max_retries` wiederholt den **gesamten** Job nur bei Timeout oder Absturz/Interrupt — **nie** bei nonzero-Exit (ein Fehler der Arbeit ist eine Antwort, kein Unfall). Kein Verzug zwischen Versuchen; jeder Versuch schreibt eigenes Log (`logs/4711.try2.log`).

Ergebnis `outbox/4711.result.json`: `job_id`, `client_ref`, `status`, `exit_code`, `duration_ms`, Zeitstempel (queued/started/finished), `stdout_tail` (letzte 4 KB), `stderr_tail`, `full_log_path`, `pgid_cleanup` (bestätigt: keine Nachzügler).

## 9. Sicherheit & Eigenhygiene

- Schema-Validierung vor Einreihung; Ablehnung laut mit Grund (kein versteckter Fallback — Nutzerprinzip).
- Kein Muster-BANN als Moral: der Diener führt aus, was validiert ist, aber **alles** geht ins Journal.
- Pfade in Payloads expandieren nur unter freigegebenen Wurzelverzeichnissen. **Startliste (Setzung nach Builder-Check):** Home des Maschinenbenutzers, `/workspace`, `~/Machen`, `/work` (wo vorhanden). Alles andere wird abgelehnt, es sei denn, in der Config (`allowed_roots`) nachgetragen — laute Ablehnung, kein versteckter Fallback.
- **Tilde-Auflösung (Fremd-Review 20.12.):** `exec` läuft ohne Shell-Parser, das OS löst `~` nie auf. Der Pfad-Validator ersetzt führende `~/` explizit gegen das Home des Maschinenbenutzers, **bevor** er gegen `allowed_roots` prüft.
- Token im Header `X-Diener-Token`; Token-Datei chmod 600.

## 10. Betrieb

- systemd-Unit `agenten-diener.service` pro Maschine (User-Unit auf klapp, System-Unit wo pott systemd hat).
- Bau: `GOOS=linux GOARCH=amd64 go build` → ein Binary, auf alle Maschinen.
- Version in `/health`; Binärdatei mit sha256 deployt, Rollback = alte Datei zurück.
- Backup: Queue/Journal unter `~/.agenten-diener/` bleiben lokal; Verlust ist verkraftbar (Ergebnisse sind zusätzlich beim Agenten).

## 11. Geben & Nehmen mit dem Agenten (Hermes)

- Hermes bekommt ein Skill (`agenten-diener`): Jobs einreichen, pollen, Ergebnisse lesen; Anbindung auch als MCP-Wrapper möglich (später).
- Erste Inbetriebnahme-Reihenfolge: 16gb → klapp → 8gb → 2gb → 0gb.

## 12. Offene Punkte (dem Builder freigestellt, wenn nicht anders gesagt)

- SQLite vs. reine JSON-Datei-Queue: Builder wählt (SQLite bevorzugt, ist in Go als CGO-freier Treiber verfügbar: `modernc.org/sqlite`).
- Internes Job-ID-Schema (Numerisch fortlaufend vs. kurz-UUID).
- Log-Rotation der Voll-Logs (Default: 200 Dateien behalten).

## 13. Prüfwege (Rekapitulation der Wahl)

| Weg | Tradeoff | Urteil |
|---|---|---|
| A zentral + SSH | Waisen-Falle auf Fremdrechnern bleibt; ein GAU | verworfen |
| **B Sidecar pro Maschine** | N Deploys (billig: statisches Binary); keine Status-Zentrale | **gewählt** |
| C Hybrid | mehr Teile im MVP | als Ausbaustufe offen |
