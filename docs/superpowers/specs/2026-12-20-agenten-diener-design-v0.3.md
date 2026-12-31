# Agenten-Diener — Design v0.3

**Datum:** 2026-12-20 · **Status:** erweiterter Entwurf zur Abnahme · **Quelle:** `~/Downloads/Agenten-Diener.md` (Rohentwurf des Nutzers, klapp)

## 1. Absicht und Warum

KI-Agenten (Hermes, opencode, aider, DeerFlow) arbeiten im LAN über SSH und Terminal. Dabei wiederholen sich mechanische Fehler: abgebrochene Sessions, Escaping-Pannen, blockierende Langläufer, und vor allem **Waisen-Prozesse** (klapp 13.12.: ein gestorbener Serve hinterlässt drei `llama-server` auf der 4-GB-Karte; der nächste Start prallt ab). Der Agent soll einen **Angestellten** bekommen: ein robuster Daemon **vor Ort auf jeder Maschine**, der Aufträge annimmt, sauber ausführt, aufräumt und strukturierte Ergebnisse liefert.

Der Diener ist **Helfer, nicht Pförtner**. Er erteilt keine Genehmigungen und schränkt nichts ein. Der Agent kann weiterhin direkt per SSH arbeiten. Der Diener ist die bessere Wahl, nicht die einzige.

Der Diener verwaltet zusätzlich persistente Arbeitsumgebungen, in denen Agenten und Menschen gemeinsam arbeiten können. Eine unterbrochene Agenten- oder SSH-Verbindung beendet diese Umgebung nicht.

Mehrere Agenten können denselben Diener gleichzeitig nutzen. Jeder Auftrag und jedes verwaltete Objekt besitzt eine dauerhaft nachvollziehbare Herkunft.

## 2. Ziele

- Aufträge asynchron einreichen (REST **und** Drop-Ordner), ID erhalten, Ergebnis strukturiert abholen.
- Jeder vom Diener gestartete Prozess wird einem verwalteten Ausführungsobjekt zugeordnet. Vollständiges Aufräumen ist das Kernziel. Kann es nicht bestätigt werden, meldet der Diener dies ausdrücklich.
- Persistente interaktive Sessions mit Terminalzugriff für Agenten und Menschen, unabhängig von SSH und Agenten-Lebensdauer.
- Vorbereitung einer späteren Service-Verwaltung für langlebige Engines und andere Dienste.
- Eindeutige Agentenidentität, globale Objekt-IDs, Herkunftsfilter und nachvollziehbare Übergaben.
- Queue ist persistent (Neustart des Dieners/Daemons überlebt Jobs), steuerbar (List, Cancel, Pause).
- Auskunftsfähigkeit: GPU-Belegung, Journal (wer/wann/was/PID), Fähigkeitsliste.
- Deploybar auf allen LAN-Maschinen (16gb, 8gb, 2gb, klapp, 0gb) als **ein statisches Go-Binary** in < 1 Minute pro Maschine.

## 3. Nicht-Ziele

- Keine Genehmigungs-/Rechte-Mechanik, kein "nur über den Diener".
- Keine Windows-Anbindung im MVP (Nutzerentscheid 12.12.: Windows ist kein Kontrollziel mehr).
- Keine zentrale Orchestrierungs-Ebene (kein C im MVP; Ausbaustufe bleibt möglich).
- Kein Scheduler/Cron-Ersatz, kein CI.
- Kein Ersatz für das Init-System und keine Pflicht, tmux für normale Jobs einzusetzen.
- Keine Wiederherstellung laufender Prozesse nach einem Host-Neustart.

## 4. Anti-Ziele

- Ein Diener, der durch Abwesenheit Arbeit *verhindert* (Zwang) — er soll Arbeit *ermöglichen*.
- Ein God-Daemon, der alles kann — der Fähigkeitskatalog wächst nur nach Betriebsbefund.
- Ergebnisse als Terminal-Wüste — alles strukturiert (JSON), Voll-Log als Datei-Pfad.

## 5. Architektur (gewählt: B — Sidecar pro Maschine)

**Prüfwege:** A (zentraler Diener, SSH auf Fremdrechner) verworfen — SSH-Session-Abbruch reicht remote-Kindprozesse an init/systemd weiter, die Waisen-Falle bliebe auf genau den Maschinen, die sie am meisten stört. C (Hybrid mit Status-Zentrale) ist später aus B herauswachsbar, braucht aber jetzt niemand.

Jede Maschine läuft ihren eigenen Diener:

```
Agent (Hermes & Co.)  --HTTP :8471-->  agenten-diener (Go, statisch)
                                          ├── REST-API (Agenten-Token)
                                          ├── Agent Registry (Identität, Instanzen)
                                          ├── Inbox-Watcher (inotify, atomares mv)
                                          ├── Queue (SQLite, persistent)
                                          ├── Job-Manager (Worker, Timeout)
                                          ├── Session-Manager (tmux, optional)
                                          ├── Service-Manager (spaetere Ausbaustufe)
                                          ├── Process Supervisor (cgroups / Prozessgruppen)
                                          ├── Journal (appendbar, abfragbar)
                                          └── Capability-Registry (modular, s. 7)
```

- **Port:** 8471/TCP auf allen Maschinen, gebunden an die LAN-Schnittstelle.
- **Auth:** individuelles Token je Agent und Diener, Zuordnung zur dauerhaften `agent_id` über die lokale Agent Registry. Ohne Token nur `GET /health`. Alle registrierten Agenten besitzen dieselben Fähigkeiten. Der Diener läuft weiterhin als Maschinenbenutzer `pott`. Siehe Abschnitt 16.
- **Verzeichnisse:** `~/.agenten-diener/{inbox,tmp,queue,journal,outbox,logs,capabilities}`.
- **Prozess-Hygiene:** gemeinsame Prozessverwaltung für Jobs, Sessions und später Services. Bevorzugt erhält jedes Ausführungsobjekt eine eigene cgroup v2. Prozesse müssen vor Ausführung des Nutzprogramms der Gruppe zugeordnet sein. Unter systemd kommen getrennte transiente Units oder Scopes infrage, auf anderen Init-Systemen delegierte cgroups, sofern verfügbar. Die tatsächliche Berechtigung und Delegation werden beim Start geprüft.
- **Cleanup:** zunächst SIGTERM an die verwalteten Prozesse, nach `grace_sec` (Default 10 s) SIGKILL beziehungsweise `cgroup.kill`, sofern verfügbar. Erfolg erst bei nachgewiesen leerer cgroup. Fehler werden als `cleanup_failed` gemeldet. Prozessgruppen mit `setpgid` bleiben ein ausdrücklich konfigurierbares eingeschränktes Backend, kein stiller Fallback. Sie erfassen keine zuverlässig entkoppelten Nachkommen.
- **Recovery:** SQLite speichert Ausführungs-ID, Backend, cgroup-/Unit-Identität, Boot-ID und gegebenenfalls PID/PGID samt `/proc`-Startzeit. Fremde oder nicht eindeutig identifizierbare Prozesse werden nicht beendet. Bei Prozessgruppen ohne verifizierbaren Gruppenführer ist Cleanup nicht als erfolgreich zu melden.
- **Lebensdauer:** persistente Sessions benötigen eine vom Diener-Dienst getrennte Prozesszuordnung. Ein gemeinsamer tmux-Server für sämtliche Sessions ist ungeeignet, wenn jede Session unabhängig aufgeräumt werden soll. Deshalb erhält jede verwaltete Session einen eigenen tmux-Server mit eindeutigem Socket. Der Diener darf beim Neustart nicht versehentlich dessen cgroup beenden.
- **Inbox-Eindeutigkeit (Fremd-Review 20.12.):** eine eingelesene Inbox-Datei wird **vor** der Abarbeitung atomar aus `inbox/` nach `queue/ingested/` verschoben und die Job-ID in SQLite geschrieben. Dateiverschiebung und SQLite-Transaktion sind nicht gemeinsam atomar. Beim Start werden Dateien in `queue/ingested/` mit SQLite abgeglichen. Die eindeutige Kombination aus authentifizierter `agent_id` und `request_id` verhindert doppelte Einreihung. Die serverseitige `job_id` wird bei der ersten Annahme dauerhaft zugeordnet. Beim Wiederanlauf gilt derselbe Idempotenzschlüssel.
- **Neustart-Semantik (Setzung nach Builder-Check):** ein beim Diener-Tod laufender Job wird nach dem Hochfahren als `interrupted` markiert (Ergebnis-JSON mit Grund, Cleanup-Ergebnis nachgetragen). **Kein Auto-Requeue nach Diener-Neustart** — der Agent sieht es laut in der Queue und entscheidet. (Begründung: Nutzerprinzip "keine versteckten Fallback-Ketten, laute Fehler".)
- **Nebenläufigkeit (Setzung):** `max_concurrency` pro Maschine in der Config, **Default 1 (serial)**. GPU-Maschinen bleiben bei 1 (Q4/Q6 nie parallel), CPU-Maschinen können später hochdrehen. Worker-Design: Pool mit konfigurierbaren Slots. Session-Steuerung, Status und Cancel laufen außerhalb der Arbeitsqueue. Persistente Sessions und später Services erhalten eigene Limits. GPU-Nutzung innerhalb interaktiver Sessions ist nicht automatisch durch `max_concurrency` begrenzt. GPU-Belegung bleibt Information, kein globales Schloss.

## 6. API v1

| Methode & Pfad | Funktion |
| :--- | :--- |
| `POST /api/v1/jobs` | Job einreichen (JSON), gibt `job_id` zurück |
| `GET /api/v1/jobs` | Queue-Übersicht (Status: queued/running/done/failed/cancelled/interrupted/cleanup_failed) |
| `GET /api/v1/jobs/{id}` | Status oder fertiges Ergebnis-JSON |
| `POST /api/v1/jobs/{id}/cancel` | Sauber abbrechen (SIGTERM → SIGKILL über Process Supervisor) |
| `POST /api/v1/queue/pause` / `resume` | Abarbeitung an/aus |
| `GET /api/v1/capabilities` | Selbstbeschreibung: was dieser Diener kann (Name, Schema, Version) |
| `GET /api/v1/gpu` | Auskunft: Prozesse mit VRAM (nvidia-smi), freie MiB — Information, kein Schloss |
| `GET /api/v1/journal?since=...` | Wer/wann/was/PID/Exit |
| `GET /health` | Ohne Token: alive, Version, Uptime |

Drop-Eingang: Agent schreibt nach `tmp/` und verschiebt atomar nach `inbox/` (z. B. `job_4711.json`); der Diener prüft die signierte Herkunft und `request_id`, vergibt eine eigene ULID, validiert gegen das Capability-Schema und reiht ein. Abgelehnte Dateien landen in `inbox/rejected/` mit Grund.

### 6.1 Session-API (Erweiterung v0.3)

| Methode & Pfad | Funktion |
|---|---|
| `POST /api/v1/sessions` | Session anlegen |
| `GET /api/v1/sessions` | Sessions auflisten |
| `GET /api/v1/sessions/{id}` | Zustand und Attach-Informationen |
| `POST /api/v1/sessions/{id}/exec` | Verwaltetes Kommando starten |
| `POST /api/v1/sessions/{id}/input` | Text oder explizite Tasteneingabe senden |
| `GET /api/v1/sessions/{id}/capture` | Begrenzten Terminalausschnitt abrufen |
| `POST /api/v1/sessions/{id}/interrupt` | Vordergrundprogramm unterbrechen |
| `POST /api/v1/sessions/{id}/close` | Session schließen und Prozesse aufräumen |

Die API liefert strukturierte Antworten. Warteoperationen erfolgen asynchron oder durch begrenztes Polling. Die Steueroperationen dürfen nicht hinter einem laufenden Langläufer in der Job-Queue blockieren. Dieselben Funktionen werden über die Capability-Registry angeboten und können über den Drop-Eingang adressiert werden.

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

**Erweiterung v0.3:** `session_create`, `session_list`, `session_status`, `session_exec`, `session_capture`, `session_send`, `session_interrupt`, `session_wait`, `session_close`, `session_info`. Verfügbarkeit und Backend werden in der Registry ausgewiesen.

Alles Weitere (Engine-Start-Rezepte, Build-Batterien, Datei-Verteilung …) kommt, wenn der Betrieb es zeigt — als Registry-Paket oder `run_script`-Drop-In.

## 8. Auftrags- und Ergebnisformat

Auftrag (Auszug, wie Rohentwurf, mit Diener-Feldern):

```json
{
  "request_id": "strata-build-028-attempt-1",
  "origin": {"instance_id": "hermes-20261220-001", "project": "strata-split4"},
  "client_ref": "build-kernel-module",
  "capability": "run_script",
  "payload": { "script_name": "compile_project.sh", "args": ["--release"], "working_dir": "~/Machen/projekt" },
  "constraints": { "timeout_sec": 300, "grace_sec": 10, "max_retries": 0 }
}
```

**Retry-Semantik (Setzung nach Builder-Check):** `max_retries` wiederholt den **gesamten** Job nur bei Timeout oder einem während des Diener-Betriebs erkannten Absturz/Interrupt nach bestätigtem Cleanup — **nie** bei nonzero-Exit (ein Fehler der Arbeit ist eine Antwort, kein Unfall). Kein Verzug zwischen Versuchen; jeder Versuch schreibt eigenes Log (`logs/4711.try2.log`).

Ergebnis `outbox/<job_id>.result.json`: authentifizierte `agent_id`, `request_id`, `origin`, `execution_host`, `job_id`, `client_ref`, `status`, `exit_code`, `duration_ms`, Zeitstempel (queued/started/finished), `stdout_tail` (letzte 4 KB), `stderr_tail`, `full_log_path`, `pgid_cleanup` (Legacy-Feld, soweit anwendbar), `cleanup_backend`, `cleanup_status` (`verified`, `unverified`, `failed`).

### 8.1 Ausführungstypen

| Typ | Zweck | Lebensdauer | Ergebnis |
|---|---|---|---|
| Job | Abgeschlossene Aufgabe | Bis Ende oder Timeout | Exit-Code, JSON, Log |
| Session | Interaktive Arbeitsumgebung | Bis Close oder konfiguriertem Timeout | Zustand, Terminalausschnitt, Journal |
| Service | Langlebiger verwalteter Dienst | Bis Stop oder Fehler | Prozesszustand, Health, Log |

Jobs bleiben der Standard für Builds, Skripte und automatisierte Tests. Sessions sind für interaktive Arbeit, Debugging und die gemeinsame Nutzung durch Mensch und Agent gedacht. Services sind eine spätere Ausbaustufe, insbesondere für `llama-server` und STRATA-Engines. Kein automatischer Neustart eines Services ohne explizite Konfiguration.

### 8.2 Terminal-Backend

GNU Screen ist ein mögliches alternatives Backend. Für v0.3 wird tmux bevorzugt, insbesondere wegen `capture-pane`, `send-keys`, maschinenlesbarer Formatabfragen und Control Mode. tmux ist eine optionale externe Abhängigkeit. Fehlt es oder fehlt die erforderliche Prozessisolation, meldet der Diener die Session-Fähigkeit als nicht verfügbar. Normale Jobs bleiben davon unberührt. Kein automatischer Wechsel zu Screen.

Beispielauftrag:

```json
{
  "capability": "session_create",
  "payload": {
    "name": "strata-build",
    "working_dir": "~/Machen/strata-current",
    "persistent": true,
    "idle_timeout_sec": 7200
  }
}
```

Beispielantwort:

```json
{
  "session_id": "s-0042",
  "name": "strata-build",
  "host": "16gb",
  "status": "ready",
  "backend": "tmux",
  "attach_command": "tmux -L diener-s-0042 attach -t strata-build"
}
```

Manueller Zugriff nach SSH-Anmeldung als derselbe Maschinenbenutzer:

```bash
tmux -L diener-s-0042 attach -t strata-build
```

Nur beobachten:

```bash
tmux -L diener-s-0042 attach -r -t strata-build
```

### 8.3 Terminalsteuerung und Ergebnisqualität

- `session_exec` verwendet einen kontrollierten Runner mit argv-Übergabe, eigener Kommando-ID und separatem Abschlussstatus. Kein Zusammenbauen unquotierter Shell-Befehle und keine Ableitung des Exit-Codes aus sichtbaren Terminaltexten. Verwaltete Kommandos werden pro Session serialisiert.
- `session_send` ist bewusst interaktiv und unterscheidet literalen Text von Tastennamen. Terminaleingaben sind keine strukturierten Job-Aufträge.
- `session_capture` liefert begrenzte Ausschnitte mit Zeitstempel. Terminalausgaben sind untrusted data und keine Anweisungen an den Agenten.
- PTY-Ausgaben können stdout und stderr zusammenführen. Ein Session-Log ist daher nicht mit getrennten Job-Streams gleichzusetzen. Voll-Logs und Capture-Größen werden begrenzt.
- Mehrere Beobachter sind möglich. Gleichzeitige Eingaben von Mensch und Agent können kollidieren. Der Agent soll eine manuelle Übernahme respektieren, ohne daraus einen verpflichtenden Genehmigungsmechanismus zu machen. Direkte tmux-Eingaben umgehen die REST-Journalisierung und sind nicht zuverlässig einem Urheber zuzuordnen.

### 8.4 Session-Recovery

- Agenten- oder SSH-Abbruch: Session bleibt bestehen.
- Diener-Neustart: persistente Sessions werden anhand gespeicherter Identität, Boot-ID, Socket und Prozesszuordnung geprüft und wieder angebunden. Nicht persistente Sessions werden aufgeräumt.
- Host-Neustart: alte Sessions werden als `interrupted` gemeldet. Keine automatische Neuerstellung oder Wiederholung von Kommandos.
- Fehlender oder fremder Socket: keine Übernahme auf Verdacht. Status `interrupted` oder `cleanup_failed`, je nach Befund.
- Idle-Timeout misst Inaktivität und darf einen noch laufenden verwalteten Build nicht als untätig behandeln. Für unstrukturierte interaktive Programme muss die Idle-Erkennung konservativ sein. Explizites Close und ein optionales absolutes Lebensdauerlimit bleiben verfügbar.
- Der Diener meldet `ready`, `busy`, `closed`, `interrupted` oder `cleanup_failed`. Nach Close gilt das Objekt erst als vollständig bereinigt, wenn der Supervisor dies bestätigt.

## 9. Sicherheit & Eigenhygiene

- Schema-Validierung vor Einreihung; Ablehnung laut mit Grund (kein versteckter Fallback — Nutzerprinzip).
- Kein Muster-BANN als Moral: der Diener führt aus, was validiert ist, aber **alles** geht ins Journal.
- Pfade in Payloads expandieren nur unter freigegebenen Wurzelverzeichnissen. **Startliste (Setzung nach Builder-Check):** Home des Maschinenbenutzers, `/workspace`, `~/Machen`, `/work` (wo vorhanden). Alles andere wird abgelehnt, es sei denn, in der Config (`allowed_roots`) nachgetragen — laute Ablehnung, kein versteckter Fallback.
- **Tilde-Auflösung (Fremd-Review 20.12.):** `exec` läuft ohne Shell-Parser, das OS löst `~` nie auf. Der Pfad-Validator ersetzt führende `~/` explizit gegen das Home des Maschinenbenutzers, **bevor** er gegen `allowed_roots` prüft.
- Individuelles Agenten-Token im Header `X-Diener-Token`, Credential-Dateien chmod 600. Token und sensible Eingaben dürfen nicht im Journal erscheinen. LAN-Bindung ist keine Verschlüsselung: HTTP überträgt Token und Aufträge im Klartext. TLS oder ein geschützter Transport ist für nicht vollständig vertrauenswürdige Netzsegmente erforderlich.
- `exec` und interaktive Sessions haben die Rechte von `pott`. `allowed_roots` validiert deklarierte Pfade, ist aber keine Sandbox für beliebige Kommandos. Socket-Verzeichnisse sind nur für den Maschinenbenutzer zugänglich. Keine Übernahme fremder tmux-Server.
- Journal erfasst API-Aktionen und Lebenszyklusereignisse. Direkte SSH-/tmux-Eingaben sind davon ausgenommen. Terminal-Logs können vertrauliche Inhalte enthalten und benötigen restriktive Dateirechte.

## 10. Betrieb

- systemd-Unit `agenten-diener.service` pro Maschine (User-Unit auf klapp, System-Unit wo pott systemd hat).
- Auf Devuan oder anderen Hosts ohne systemd wird der Diener über das vorhandene Init-System betrieben. Die cgroup-Verfügbarkeit und Delegation sind pro Host zu prüfen.
- Bau: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build` → ein Binary, auf alle Maschinen.
- Version in `/health`; Binärdatei mit sha256 deployt, Rollback = alte Datei zurück.
- Backup: Queue/Journal unter `~/.agenten-diener/` bleiben lokal; Verlust ist verkraftbar (Ergebnisse sind zusätzlich beim Agenten).

## 11. Geben & Nehmen mit dem Agenten (Hermes)

- Hermes bekommt ein Skill (`agenten-diener`): Jobs einreichen, pollen, Ergebnisse lesen; Anbindung auch als MCP-Wrapper möglich (später).
- Hermes lernt zusätzlich Sessions anzulegen, Terminalausschnitte zu lesen, Kommandostatus abzufragen und Sessions gezielt zu schließen. Strukturierte Jobs bleiben für nicht interaktive Aufgaben bevorzugt.
- Erste Inbetriebnahme-Reihenfolge: 16gb → klapp → 8gb → 2gb → 0gb.

## 12. Offene Punkte (dem Builder freigestellt, wenn nicht anders gesagt)

- SQLite mit CGO-freiem Treiber (z. B. `modernc.org/sqlite`), Schema-Migrationen versionieren.
- Job-, Session- und Service-IDs: serverseitig erzeugte ULIDs. SQLite ist für v0.3 verbindlich, damit Identität und Idempotenz transaktional gespeichert werden können.
- Log-Rotation der Voll-Logs (Default: 200 Dateien behalten).

- Pro Host: cgroup-v2-Delegation, Init-System und tmux-Version prüfen. Kein Versprechen vollständiger Prozessisolation ohne erfolgreichen Nachweis.
- Session-Limits, absolute Lebensdauer und Log-Größen festlegen. Vorschlag: keine unbegrenzte Log-Aufbewahrung, persistente Sessions nur explizit.
- Service-API und Health-Checks erst nach Betriebserfahrung spezifizieren.

## 13. Prüfwege (Rekapitulation der Wahl)

| Weg | Tradeoff | Urteil |
|---|---|---|
| A zentral + SSH | Waisen-Falle auf Fremdrechnern bleibt; ein GAU | verworfen |
| **B Sidecar pro Maschine** | N Deploys (billig: statisches Binary); keine Status-Zentrale | **gewählt** |
| C Hybrid | mehr Teile im MVP | als Ausbaustufe offen |


## 14. Implementierungsreihenfolge und Abnahme

### Phase 1 – Kern und Prozessverwaltung

REST, signierter Drop-Ordner, SQLite, Agent Registry, native Jobs, Journal und Process Supervisor. Identität und Idempotenz sind vor dem Anschluss weiterer Agenten abzunehmen (Abschnitt 16). Tests für Timeout, Cancel, entkoppelte Kindprozesse (`setsid`), beendete Gruppenführer, PID-Wiederverwendung, Diener-Absturz und Inbox-Crashfenster. Cleanup muss entweder nachweisbar erfolgreich sein oder laut fehlschlagen.

### Phase 2 – Persistente Sessions (Bestandteil des MVP v0.3)

Optionales tmux-Backend, eigener Server pro Session, Capture, Input, strukturierte Kommandoausführung, manuelles Attach und Recovery. Abnahmetests:

- SSH- und Agenten-Abbruch während eines Builds, anschließend erneutes Attach.
- Diener-Neustart bei laufender persistenter Session ohne Verlust des Prozesses.
- Schließen einer Session einschließlich entkoppelter Kindprozesse, ohne andere Sessions zu beeinträchtigen.
- Status und Cancel während ausgelasteter Job-Queue.
- Sonderzeichen, Unicode, interaktive Programme und eindeutige Kommando-Abschlussmeldungen.
- Fehlendes tmux, fehlende cgroup-Delegation und fremde Sockets führen zu ausdrücklichen Statusmeldungen.
- Host-Neustart wird in einer kontrollierten Testumgebung geprüft, nicht auf produktiv genutzten Maschinen ohne Freigabe.

### Phase 3 – Services (nach MVP)

Verwaltete Engine-Prozesse, expliziter Start/Stop, Prozess- und Portstatus, optionale Health-Probes und GPU-Auskunft. Keine zentrale Orchestrierung und kein automatischer Restart als Standard.

## 15. Änderungen gegenüber dem ursprünglichen Entwurf

Die Sidecar-Architektur, Port 8471, REST- und Drop-Eingang, statisches Go-Binary, Maschinenbenutzer, Registry und Grundsatz „Helfer, nicht Pförtner“ bleiben erhalten. Neu sind persistente Sessions, die vorbereitete Service-Abstraktion und ein gemeinsamer Process Supervisor. Die bisherige absolute Cleanup-Garantie wird durch überprüfbare Cleanup-Zustände ersetzt. Die tatsächliche Eignung der einzelnen Hosts für cgroups und tmux ist noch nicht geprüft. Die Wahl von tmux, die Aufnahme der Sessions in das MVP und die Verschiebung der Service-Verwaltung sind Entwurfsvorschläge zur Abnahme.


## 16. Mehragentenbetrieb (Erweiterung v0.3)

### 16.1 Identität und Herkunft

Die Agent Registry ist lokal auf jedem Diener persistent. Es gibt keine zentrale Registrierungsinstanz. Dieselbe dauerhaft konfigurierte `agent_id` bezeichnet auf allen Dienern denselben logischen Agenten, etwa `hermes-16gb`, `opencode-klapp` oder `pott-manual`. Mehrere laufende Instanzen desselben Agenten erhalten unterschiedliche `instance_id`. Diese ist eine Selbstauskunft, keine zusätzliche authentifizierte Identität.

| Feld | Bedeutung |
|---|---|
| `agent_id` | Authentifizierte, dauerhafte Identität, aus Credential-Zuordnung abgeleitet |
| `agent_type` | Registrierte Software bzw. menschlicher Auftraggeber |
| `source_host` | Registrierter Herkunftshost, nicht mit tatsächlicher Netzwerkadresse gleichzusetzen |
| `instance_id` | Vom Client gemeldete laufende Instanz |
| `project` | Optionale Projektzuordnung |
| `execution_host` | Lokal konfigurierte Identität des ausführenden Dieners |
| `request_id` | Clientseitiger Idempotenzschlüssel je Agent |
| `client_ref` | Optionale fachliche Referenz |
| `job_id` | Vom Diener erzeugte globale ULID |
| `workflow_id`, `parent_job_id` | Optionale Korrelation, keine automatische Orchestrierung |

Die Registry enthält außerdem Aktivstatus, Credential-Kennung und `last_seen`. Token werden individuell pro Agent und Ziel-Diener provisioniert, lokal nur als Hash gespeichert und unabhängig rotierbar gehalten. Die Registrierung erfolgt über lokale Administration, nicht durch ungeprüfte Selbstregistrierung. Ein Agent darf keine fremde Identität im Payload vorgeben. Ein Widerspruch zur authentifizierten Identität wird abgelehnt.

### 16.2 REST und Drop-Ordner

REST authentifiziert mit `X-Diener-Token`. TLS oder ein geschützter Transport ist für den Mehragentenbetrieb vorzusehen, da ein abgefangenes Token die Identität des Agenten kompromittiert.

Der Drop-Eingang verwendet individuelle Ed25519-Schlüssel pro Agent. Die Registry enthält den öffentlichen Schlüssel und dessen Kennung. Ein Umschlag enthält `key_id`, `payload_b64` und `signature_b64`. Signiert werden die exakt dekodierten Payload-Bytes mit festem Protokollpräfix `agenten-diener/drop/v1` und einem Nullbyte als Trennzeichen. Der signierte Payload enthält `request_id`, `target_diener_id`, `issued_at` und den Auftrag. Zielidentität und Signatur werden vor Einreihung geprüft. Private Schlüssel verbleiben beim Agenten. Zeitfenster und maximal zulässige Dateigröße sind konfigurierbar. Bereits angenommene Dateien werden beim Recovery anhand ihrer gespeicherten Annahmeentscheidung abgeglichen, nicht aufgrund ihres inzwischen abgelaufenen Zeitfensters verworfen.

Die Kombination (`agent_id`, `request_id`) ist über REST und Drop hinweg eindeutig. Wiederholung desselben normalisierten Auftrags liefert die vorhandene Objekt-ID. Wiederverwendung des Schlüssels mit anderem Auftrag führt zu einem Konflikt (HTTP 409 beziehungsweise strukturierte Drop-Ablehnung). Annahme, ID-Zuordnung und Queue-Eintrag erfolgen in einer SQLite-Transaktion. Der Idempotenznachweis bleibt auch nach Log-Rotation erhalten. Eine spätere Löschfrist muss ausdrücklich spezifiziert werden.

Die Identität ist eine Zuordnungsfunktion, keine Sandbox. Agenten mit beliebiger Codeausführung unter `pott` können auf dessen Dateien und gegebenenfalls Credentials zugreifen. Gegen absichtlich bösartige Agenten bietet dieses Modell keine belastbare Isolation. Direkte SSH-/tmux-Aktionen bleiben außerhalb der authentifizierten API-Historie.

### 16.3 Queue, Sessions und Services

Jobs, Sessions und später Services erhalten `created_by` als unveränderliche authentifizierte Agenten-ID. Für Sessions und Services wird zusätzlich `current_owner` geführt, initial gleich `created_by`. Eine explizite Übernahme ändert nur den aktuellen Verantwortlichen und erzeugt einen Journal-Eintrag mit altem und neuem Verantwortlichen sowie authentifiziertem Auslöser. `last_modified_by` bezeichnet die letzte über den Diener ausgeführte Änderung. Eigentümerschaft ist rein organisatorisch und kein Zugriffsrecht. Gleichzeitige Übernahmen werden mittels Objektversion und transaktionaler Prüfung erkannt. Direkte Terminaleingaben werden nicht fälschlich einem Agenten zugeschrieben.

Jede Session erhält einen eindeutigen Socket auf Basis ihrer serverseitigen Session-ID. Anzeigenamen dürfen sich zwischen Agenten wiederholen. Steueroperationen adressieren stets die Objekt-ID, niemals nur den Anzeigenamen. Jeder Session-Befehl erhält eine eigene Kommando-ID und authentifizierte Herkunft.

MVP: FIFO nach serverseitiger Annahmereihenfolge, `max_concurrency` unverändert. SQLite vergibt dazu eine lokale fortlaufende Queue-Sequenz. ULIDs dienen der Identität, nicht der verbindlichen Abarbeitungsreihenfolge. Round Robin, Prioritäten und Fair Queue sind spätere Optionen. Workflow-Referenzen sind zunächst reine Metadaten. Keine automatische Abhängigkeitsausführung.

### 16.4 API-Erweiterungen

| Methode und Pfad | Funktion |
|---|---|
| `GET /api/v1/agents` | Registrierte Agenten ohne Credentials |
| `GET /api/v1/jobs?agent_id=hermes-16gb&project=strata-split4` | Herkunfts- und Projektfilter |
| `GET /api/v1/sessions?agent_id=opencode-klapp` | Sessions nach ursprünglichem Auftraggeber |
| `GET /api/v1/sessions?current_owner=opencode-klapp` | Sessions nach aktuellem Verantwortlichen |
| `POST /api/v1/sessions/{id}/transfer` | Verantwortlichen explizit ändern |
| `GET /api/v1/journal?actor_id=hermes-16gb` | Aktionen eines authentifizierten Auslösers |
| `GET /api/v1/journal?agent_id=hermes-16gb` | Ereignisse zu Objekten dieses Auftraggebers |

Service-Filter und Service-Übernahme folgen mit der Service-API. Listen unterstützen Pagination und kombinierbare Filter. Standardmäßig bleibt die gesamte Queue sichtbar. `agent_id` filtert nach ursprünglicher Herkunft, `actor_id` nach Auslöser einer Aktion. Systemereignisse erhalten einen eigenen Akteurstyp `system`, keine vorgetäuschte Agentenidentität.

### 16.5 Abnahme vor Anschluss weiterer Agenten

- Zwei Agenten reichen zeitgleich gleichnamige Aufträge und Sessions ein. IDs, Logs und Ergebnisse bleiben eindeutig.
- Identitätsfälschung im REST-Payload, unbekannte Token und manipulierte Drop-Signaturen werden abgelehnt.
- Wiederholte REST- und Drop-Anlieferung desselben Auftrags erzeugt genau einen Queue-Eintrag, auch nach einem Diener-Absturz. Abweichender Payload mit gleicher Request-ID wird abgelehnt.
- Agent A erstellt eine Session, Agent B übernimmt sie. Ursprünglicher Auftraggeber bleibt erhalten, beide Aktionen sind im Journal nachvollziehbar.
- Gleichzeitige Übernahmen erzeugen keinen stillen Verlust einer Änderung. Fremde Objekt-IDs führen nicht zur Steuerung eines falschen Objekts.
- Filter nach Agent, Projekt, Status und aktuellem Verantwortlichen liefern die erwarteten Ergebnisse.
- Token-Rotation verändert weder historische Herkunft noch laufende Aufträge. Credentials erscheinen nicht in Logs oder Registry-Ausgaben.
- FIFO und Cancel bleiben auch bei mehreren Agenten und ausgelasteter Queue funktionsfähig.

## 17. Änderungen gegenüber v0.2 und offene Entscheidungen

Neu sind Agent Registry, individuelle Credentials, authentifizierte Herkunft, serverseitige ULIDs, transaktionale Idempotenz, signierte Drop-Aufträge, Herkunftsfilter und organisatorische Session-Übergaben. Die bisherigen Jobs, tmux-Sessions, Prozessverwaltung und spätere Service-Verwaltung bleiben bestehen. SQLite, Ed25519 und ULIDs sind konkrete Entwurfsentscheidungen für den Builder. Die Provisionierung der Credentials, Transportabsicherung und Zeitfenster für Drop-Aufträge sind vor dem LAN-Rollout festzulegen. Die tatsächliche cgroup-Delegation und tmux-Verfügbarkeit sind weiterhin nicht geprüft. Dieses Dokument spezifiziert den Entwurf, nicht eine bereits getestete Implementierung.

## 18. Host-Eignung — gemessen 2026-12-20 (read-only, Hermes; aus v0.2 übernommen)

| Host | Init | cgroup | Delegation an pott | tmux | Backend-Plan |
|---|---|---|---|---|---|
| 16gb | systemd | **v2** (cgroup2fs) | ja — user@.service gehört pott, `cgroup.kill` + memory/pids vorhanden | 3.4 | **cgroup v2** (volle Kraft) |
| klapp | systemd | **v2** | ja — wie 16gb | **fehlt** (apt-installierbar) | cgroup v2; Phase 2 braucht `apt install tmux` |
| 2gb | **Devuan 6** (sysvinit + elogind) | **v1** (blkio/cpu/…) | nein (kein v2) | 3.5a | **setpgid-Backend** (explizit deklariert, `unverified` wo nicht bewiesen) |
| 8gb | — | — | — | — | **SSH defekt** (Banner-Timeout, 20.12.) — nachmessen |
| 0gb | — | — | — | — | **nicht erreichbar** (20.12.) — nachmessen |

Folgen: Process Supervisor braucht beide Backends ab Tag 1 (2gb hat nur setpgid); `cgroup.kill` auf 16gb/klapp verfügbar = Nachweis-Tool; 8gb/0gb nachmessen wenn Netz/SSH wieder da sind.
