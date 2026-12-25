# Agenten-Diener

English: [README.en.md](README.en.md)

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

**Windows:** der Setup-Installer (`setup-<build>.exe`, elevated;
TLS-Variante: `setup-tls-<build>.exe` — siehe „Optionale
Transportverschlüsselung") legt den
Dienst `agenten-diener` per mitgeliefertem NSSM an (NSSM 2.24.1 Win64,
sha256-Pin im Installer, GPL-Lizenz daneben in `.agenten-diener\`:
Starttyp Automatisch (**Boot ohne Anmeldung**), NSSM startet den Daemon bei
jedem Exit neu (15 s Verzögerung), Konsolenausgabe läuft nach
`%USERPROFILE%\.agenten-diener\logs\service.log`. Eine alte ONLOGON-Aufgabe
früherer Builds wird automatisch entfernt. Steuerung:

```
nssm status agenten-diener       ; RUNNING/STOPPED
nssm start agenten-diener        ; Start von Hand
nssm stop agenten-diener         ; geplantes Anhalten (NICHT Task-Kill —
                                 ; NSSM würde sofort neu starten)
setup-<build>.exe --uninstall    ; Dienst, Firewall, Programmliste weg
```

Der Dienst läuft als LocalSystem; Daemon-Verzeichnisse bleiben im
Nutzerprofil (`--home` wird vom Dienst gesetzt, Config/Token/Logs wie unter
Linux).

Konfiguration: `~/.agenten-diener/config.json` (Port Default 8471,
`max_concurrency` Default 1, Backend `auto`, Timeout-Deckel
`job_default_timeout_sec` 3600, Pfad-Whitelist `allowed_roots`).

## Optionale Transportverschlüsselung (TLS)

Default ist nacktes HTTP — im eigenen LAN schützt das Agent-Token. TLS ist ein
optionales Addon pro Maschine, ohne Fallback in irgendeine Richtung: ohne
`tls`-Feld in der Config lauscht der Daemon HTTP, mit dem Feld HTTPS — dabei
sind `cert` UND `key` Pflicht (eine halbe Angabe ist ein lauter
Startabbruch, kein HTTP-Notbetrieb).

Aktivieren auf der Maschine:

```bash
./agenten-diener setup --tls-init
# erzeugt ~/.agenten-diener/tls/:
#   ca.crt / ca.key     eigene CA (ECDSA P-256, 10 Jahre; ca.key Modus 0600)
#   server.crt / .key   Server-Zertifikat (ECDSA P-256, 825 Tage), SAN:
#                       Hostname, localhost und alle Nicht-Loopback-IPs
# schreibt das tls-Feld {cert, key} in config.json; idempotent — die CA wird
# wiederverwendet, nur das Server-Zertifikat erneuert (auch vor Ablauf
# erneut ausführen)
systemctl --user restart agenten-diener.service
curl --cacert ~/.agenten-diener/tls/ca.crt https://127.0.0.1:8471/health
# /health meldet dann "tls": true
```

Ein interaktives `setup --install` fragt `TLS aktivieren? (J/N) [N]`;
nicht-interaktiv bleibt es immer bei N. `setup --check` meldet den Zustand:
`deaktiviert (HTTP)`, `aktiv (Cert gültig bis …)` oder `fehlt` — mit
Behebungsbefehl `setup --tls-init`.

Client-Seite: Das Zertifikat stammt von einer eigenen CA, der kein
System-Speicher traut — jeder Client pinnt die CA-Datei (`ca.crt`, öffentlich)
der Zielmaschine:

```bash
curl --cacert ~/.agenten-diener/tls/ca.crt https://rechner-a:8471/health
```

In der Fleet-Config der Agenten-CLI heißt das Feld `ca_cert`:

```json
{"hosts": {"rechner-a": "https://rechner-a:8471"},
 "agent": "hermes",
 "token_dir": "~/.agenten-diener-token",
 "ca_cert": "/home/user/.agenten-diener-ca/rechner-a.crt"}
```

Ohne `ca_cert` nutzt die CLI die System-Roots — ein https-Diener mit eigener
CA scheitert dann laut am Transport, nie still unsicher; eine fehlende oder
unlesbare CA-Datei ist ebenso ein lauter Fehler. Mehrere TLS-Maschinen: ihre
`ca.crt`-Dateien lassen sich zu einer PEM-Datei zusammenfügen (mehrere
Zertifikate pro Datei sind erlaubt). Die privaten Schlüssel (`ca.key`,
`server.key`) verlassen die Zielmaschine nie.

**Windows:** dieselbe Bedienung — `setup --tls-init` auf der Maschine, der
Daemon dient HTTPS. Der klickbare Installer gibt es in zwei Varianten:
`agenten-diener-setup-<build>.exe` (HTTP, Default) und
`agenten-diener-setup-tls-<build>.exe` (TLS-Variante: läuft nach der
Installation `setup --tls-init` und dient ab dem ersten Start HTTPS).
Ein Mischbetrieb beider Varianten in einer Flotte ist ausdrücklich möglich:
jede Maschine dient, was ihre Variante sagt; die Fleet-Config trägt pro
Host `http://` oder `https://`, das `ca_cert`-Bundle sammelt alle
öffentlichen `ca.crt` der TLS-Maschinen. Direkt `agenten-diener setup
--install` in einer Konsole stellt auch auf Windows die Frage
`TLS aktivieren? (J/N) [N]`; der setup.exe-Kindprozess ist kein TTY und
beantwortet sie mit dem Default N.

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

## Neue Maschine in die Flotte aufnehmen

Eine Flotte besteht aus beliebig vielen Maschinen, jede mit eigenem Daemon.
Ein neuer Rechner ist ein normaler Vorgang, kein Fehlerfall — in vier Schritten:

1. **Neue Maschine installieren.** Windows: `setup.exe` elevated starten
   (endet sichtbar mit „Installation erfolgreich"; der Installer legt den
   Dienst `agenten-diener` per mitgebrachtem NSSM an und entfernt eine alte
   ONLOGON-Aufgabe automatisch). Linux: `setup --install`
   (siehe „Einrichtung auf einem Rechner").
2. **Gemeinsamen Agent-Token verwenden.** Flottenkonvention: EIN gemeinsamer
   Token pro Agent auf allen Maschinen — er ist der Ausführungsschlüssel der
   ganzen Flotte. **Der Token liegt niemals auf GitHub.** Quelle des Tokens:
   - Hat die Flotte schon Maschinen (z. B. Linux-Diener), liegt er dort schon:
     `~/.agenten-diener-token/hermes` — einfach auf die neue Maschine kopieren.
   - Dauerhafte Ablage des Betreibers ist ein privates Gitea-Repo
     `diener-token` (LAN-only, Datei `hermes`):
     `git clone git@<gitea-host>:<benutzer>/diener-token.git`.
   Die Token-Datei **vor** dem Installieren ablegen — Windows:
   `%USERPROFILE%\.agenten-diener-token\hermes`, Linux:
   `~/.agenten-diener-token/hermes`. Der Installer benutzt eine vorhandene
   Datei unverändert (Logzeile „Token vorhanden (NICHT geaendert)"); fehlt
   sie, erzeugt er einen Zufalls-Token. Wurde versehentlich schon ohne
   vorhandenen Token installiert, gleicht ihn der Betreiber an:
   `diener admin rotate-token --agent-id hermes --token-file <token-datei>`.
3. **Host auf Agentenseite eintragen.** In der `diener-cli.json` des Agenten
   unter `hosts` ergänzen: `"<name>": "http://<ip>:8471"`.
4. **Abnehmen.** `diener-cli fleet` (neue Maschine „ok"), dann ein Testauftrag
   mit absichtlichem Fehlerende — er beweist Annahme, Ausführung, Exit-Code
   und `stdout_tail` in einem:
   `diener-cli submit --host <name> --cap exec --argv '["/bin/sh","-c","echo BELEG; exit 3"]' --wait`
   (Windows-Ziel: `--argv '["cmd","/c","echo BELEG & exit 3"]'`).
   Erwartung: `state=failed`, `exit_code=3`, `stdout_tail` enthält `BELEG`.

## Fehlersuche

**Symptom: `diener-cli fleet` meldet „Transport zu … fehlgeschlagen" oder „i/o timeout", Port 8471 ist geschlossen.**
Das heißt: der Daemon läuft auf der Zielmaschine NICHT — es ist kein Netzwerkproblem. Häufigste Ursachen:

- **Rechner neu gestartet, aber der Dienst läuft trotzdem nicht.** Der Daemon ist seit dem Betreiberentscheid 22.12. ein echter Windows-Dienst (NSSM, im Setup mitgeliefert) und startet beim Boot — eine Anmeldung ist nicht mehr nötig. Läuft er trotzdem nicht: Dienst fehlt (`sc query agenten-diener`) oder NSSM-Dienst defekt (`nssm status agenten-diener`).
- **Prozess beendet, automatischer Neustart.** NSSM startet den Daemon bei jedem Exit neu (Verzögerung 15 s). Geplantes Anhalten deshalb immer über `nssm stop agenten-diener` — nicht über Task-Kill.
- **Rechner im Schlafmodus** (Laptops) — erst aufwecken.

Prüfen auf der Zielmaschine (Windows, normale Eingabeaufforderung):

```
sc query agenten-diener
nssm status agenten-diener
tasklist /FI "IMAGENAME eq agenten-diener.exe"
```

Starten: `nssm start agenten-diener`. Linux: `systemctl status agenten-diener` bzw. `sudo /etc/init.d/agenten-diener restart`.

**Symptom: jede Anfrage liefert 401.** Der Token in `token_dir/<agent>` passt nicht zum auf der Maschine registrierten Token. Flottenkonvention: EIN gemeinsamer Token pro Agent auf allen Maschinen. Angleichen mit:

```
diener admin rotate-token --agent-id <agent> --token-file <datei-mit-token>
```

## Agenten-Werkzeuge: diener-cli und diener-mcp

`diener-cli` ist das Werkzeug fuer Agenten, die Flotte zu bedienen
(mehrsprachig nutzbar, keine Abhaengigkeiten):

```
diener-cli --config fleet.json --agent hermes submit --host H --cap exec \
    --argv '["make","-j4"]' --project bau --wait
diener-cli ... wait --host H JOBID        # an laufendem Auftrag andocken
diener-cli ... status|cancel --host H JOBID
diener-cli ... jobs --host H [--status done] [--project P]
diener-cli ... caps --host H              # Faehigkeiten eines Dieners
diener-cli ... fleet                      # Health aller Hosts
```

Exit-Codes: 0 done, 1 Job endete nicht erfolgreich, 2 Infrastruktur-/
Benutzungsfehler (laut, mit Host/Kontext). Fleet-Config: `{"hosts":
{"name":"http://host:8471"}, "token_dir": "~/.agenten-diener-token"}` —
für https-Diener zusätzlich `"ca_cert": "<Pfad zur CA-Datei>"`
(abschnitt „Optionale Transportverschlüsselung").

`diener-mcp` ist ein duenner MCP-Server (stdio, JSON-RPC 2.0) darueber:
dieselben sieben Werkzeuge (`submit`, `wait`, `status`, `cancel`, `jobs`,
`caps`, `fleet`) fuer Agenten mit MCP-Unterstuetzung. Er enthaelt keine
eigene Logik — jeder Aufruf laeuft durch die CLI, Fehler und Exit-Codes
sind identisch (`isError` im Ergebnis). Start:

```
diener-mcp --config fleet.json --agent hermes
```

### Dem Agenten beibringen

Zwei Wege, beide kombinierbar:

**1. CLI-Weg (funktioniert mit jedem Agenten, der Shell-Befehle kennt).**
Baue beide Binarys (`go build -o diener-cli ./cmd/diener-cli`,
`go build -o diener-mcp ./cmd/diener-mcp`) und lege `diener-cli` auf den
`PATH` des Agenten. Fleet-Config und Token-Datei gehören dem Agenten-Namen,
z. B.:

```json
// fleet.json
{"hosts": {"rechner-a": "http://rechner-a:8471"},
 "token_dir": "/home/user/.agenten-diener-token"}
```

Dann dem Agenten in seine Arbeitsanweisung (AGENTS.md, Systemprompt o. ä.)
ein paar Zeilen geben — mehr braucht er nicht:

> Aufträge laufen asynchron auf fernen Rechnern. Einreichen:
> `diener-cli --config fleet.json --agent <name> submit --host H --cap exec
> --argv '[...]' --wait`. Lange Aufträge ohne `--wait` einreichen und mit
> `wait --host H JOBID` andocken. Was ein Rechner kann: `caps --host H`,
> Gesundheit aller: `fleet`. Exit 0 = done, 1 = Job fehlgeschlagen,
> 2 = Bedienfehler.

**2. MCP-Weg (für Agenten mit MCP-Unterstützung).**
`diener-mcp` in der MCP-Konfiguration des Agenten anmelden:

```json
{"mcpServers": {"agenten-diener": {
  "command": "/home/user/bin/diener-mcp",
  "args": ["--config", "/home/user/fleet.json", "--agent", "hermes"]
}}}
```

Der Agent sieht dann `submit`, `wait`, `status`, `cancel`, `jobs`, `caps`
und `fleet` als native Werkzeuge — inklusive Fehlermeldungen und
Exit-Bewertung (`isError`). Beide Wege führen durch dieselbe CLI;
Verhalten, Fehler und Token-Handhabung sind identisch.
