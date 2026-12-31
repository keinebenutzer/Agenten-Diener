# Add-on-Plan: TLS für den Agenten-Diener (optional)

Status: **vorbereitet, noch nicht beauftragt** (Nutzer 21.12.2026: "eigentlich nicht, ich
kann es nicht leiden — als optionales Addon; Frage im setup: TLS aktivieren? (J/N);
machen wir später").

## Grundhaltung

TLS ist **aus**. Default bleibt nacktes HTTP auf 8471 — nichts wird angefasst, umgestellt
oder vorausgesetzt. Wer es will, schaltet es pro Maschine explizit ein. Laute Fehler,
keine versteckten Ketten: kein automatischer Fallback TLS→HTTP oder zurück.

## Task A — Config + Server (internal/config, internal/api, cmd/diener)

- Config-Feld `tls`: `{ "cert": "<pfad>", "key": "<pfad>" }`. Fehlt das Feld oder ist es
  leer → HTTP wie bisher (bestehende Configs unverändert gültig).
- Ist `tls` gesetzt: Start mit `ListenAndServeTLS`. Cert/Key fehlen oder unlesbar →
  **Start bricht laut ab** (Exit ≠ 0), kein stiller HTTP-Notbetrieb.
- `/health` bekommt `"tls": true|false` (ohne Token sichtbar, damit Clients gleich wissen,
  was sie erwarten).
- Token-Header, Routen, Capabilities: unverändert — nur der Transport.

## Task B — Zertifikats-Helfer (cmd/diener: `setup --tls-init`)

- Erzeugt in `~/.agenten-diener/tls/`: eigene CA (`ca.crt`, `ca.key` 600) +
  Server-Zertifikat (SAN: hostname, `localhost`, alle Maschinen-IPs; Laufzeit 825 Tage),
  signiert von der CA. Reine stdlib (`crypto/x509`, `crypto/ecdsa` P-256).
- Idempotent: bestehende CA wird wiederverwendet, nur das Server-Zertifikat erneuert;
  laute Meldung, was passiert ist.
- Client-Seite: `curl --cacert ~/.agenten-diener/tls/ca.crt https://<maschine>:8471/...`
  — die CA-Datei ist der Pin; kein System-Zertifikatsspeicher nötig.

## Task C — setup-Frage (internal/setup)

- `setup --install` fragt in einer **interaktiven** Installation:
  `TLS aktivieren? (J/N) [N]` — Default N, Enter = N.
- Nicht-interaktiv (kein TTY) oder `--yes`: **N**, mit Zeile `install: TLS nicht aktiviert (Default)`.
- Bei J: `--tls-init` aus Task B ausführen, `tls`-Feld in die Config schreiben, Unit
  unverändert (Pfade sind absolut).
- `setup --check` zeigt TLS als Prüfpunkt: `OK tls: deaktiviert` / `OK tls: aktiv (Cert gültig bis …)` /
  `FEHLT tls: tls gesetzt aber Cert fehlt` + Behebungsbefehl.

## Task D — Tests + Auslieferung

- Table-getestet: Config-Parsing (tls fehlend/leer/vollständig), Cert-Erzeugung
  (Round-Trip Verify, SAN-Inhalt, CA-Wiederverwendung), httptest-TLS-Server (Health antwortet
  über TLS, `tls:true` im Body), setup-Frage (J/N/Nicht-Interaktiv → erwartetes Verhalten).
- go vet/gofmt clean; deutsche Commits (feat:/fix:).
- Auslieferung: neue statische Binary auf alle fünf Maschinen (klapp, 16gb, 2gb, 0gb,
  Container). **Config bleibt überall ohne `tls` → Verhalten unverändert HTTP.**
  GitHub-Spiegel: nur auf ausdrücklichen Befehl (LAN-Marker-Regel wie bisher).

## Reihenfolge & Aufwand

A → B → C → D, je Implementist + Reviewer (SDD-Bewährtes). Geschätzt 4 Task-Runden;
TLS-Code ist stdlib-pur, keine neuen Abhängigkeiten (Go-1.22-Pin bleibt).
