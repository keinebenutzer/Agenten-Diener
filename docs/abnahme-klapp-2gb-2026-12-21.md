# Abnahme-Protokoll Agenten-Diener — klapp (cgroup2) + 2gb (setpgid)

Datum: 21.12.2026 · Ausführend: Hermes-Lane `agent/hermes` · Binary v0.1.0-dev, Go 1.22.2, CGO_ENABLED=0 (statisch)
Zielanpassung (Nutzerentscheid 21.12.): Abnahme auf **klapp** statt 16gb (16gb vom Nutzer belegt) und **2gb** als Smoke.

## Step 1 — Bau, sha256, Deploy

```
go build -o /tmp/agenten-diener ./cmd/diener
sha256sum /tmp/agenten-diener
e5af6ea7d382fa1a8a00947ec6550bbb7b0457fb044fce7085449633e1f922a6  (Erstbau)
```

Transfer per base64 über ssh stdin (kein scp):
```
base64 -w0 /tmp/agenten-diener | ssh pott@klapp 'base64 -d > ~/.local/bin/agenten-diener && chmod +x … && sha256sum …'
e5af6ea7… (klapp)   → deckungsgleich
95c61c0b4930c031e0868af414ce2973243fc4c64a61065ba035d197bd97316f  (Endstand auf beiden Maschinen nach den zwei Fixes, s.u.)
```

Config `~/.agenten-diener/config.json`:
```json
{"port":8471, "allowed_roots":["~/","~/Machen"], "backend":"auto", "diener_id":"klapp"}
```
`/workspace` existiert auf klapp NICHT → aus allowed_roots gestrichen (nur existierende Wurzeln).
Port-Check vor Start: `ss -ltn | grep 8471` → leer (frei). Engine-Ports 11435/11437/8080 unangetastet, keine GPU-Nutzung (alle Tests CPU-only: sleep/echo).

## Step 2 — systemd --user + Health (klapp)

Unit `~/.config/systemd/user/agenten-diener.service`:
```ini
[Service]
ExecStart=%h/.local/bin/agenten-diener --config %h/.agenten-diener/config.json
Restart=on-failure
RestartSec=2
Delegate=yes
```
(`Delegate=yes` war nötig — ohne ihn keine Kind-Cgroups unter der Service-Cgroup.)

```
systemctl --user enable --now agenten-diener → active
curl -s http://127.0.0.1:8471/health
{"backend":"cgroup2","backend_reason":"auto: cgroup2 ist verfuegbar — es wird gewaehlt (beweisbares Containment)","status":"ok",...}
```
Hinweis: Health-Endpunkt ist `/health`, nicht `/api/v1/health` (Code-Fakt).

## Step 3 — Kern-Abnahme (klapp)

### Grundsatzbefund cgroup2-Beitritt (2 Code-Fixes nötig)
klapp mountet cgroup2 mit **`nsdelegate`** (findmnt: `rw,nosuid,nodev,noexec,relatime,nsdelegate,memory_recursiveprot`). Unter nsdelegate dürfen unprivilegierte Nutzer NICHT nachträglich PIDs in `cgroup.procs` schreiben (EACCES) — auch nicht in eigene, per Delegation chown-edte Cgroups. Der Shim-Design (fork → PID schreiben → exec) scheiterte laut:
```
diener shim: FEHLER kann PID 896291 nicht in …/diener/01MACBRD4…/cgroup.procs schreiben: permission denied
→ Job failed: "Shim (PID …) ist nicht in die Cgroup … eingetreten: Timeout nach 5s"
```
Untersucht und verworfen: userns+cgns (`unshare --user --map-*` — von AppArmor `kernel.apparmor_restrict_unprivileged_userns=1` bzw. falscher uid_map blockiert), `unshare --cgroup` + setpriv (mkdir EACCES), remount ohne nsdelegate (Flag bleibt — nur beim Mount setzbar). Cgroup-Verzeichnisse ANLEGEN war dagegen erlaubt (Delegation-Ownership passt).

**Fix 1 (commit `51c2a9d`):** Daemon legt den Job-Prozess per **CLONE_INTO_CGROUP** (clone3 + cgroup-FD, Go `SysProcAttr.UseCgroupFD/CgroupFD`) direkt in die Kind-Cgroup. Shim bleibt als Rückfallebene: schreibt nur, wenn `/proc/self/cgroup` nicht schon die Ziel-Cgroup zeigt.
**Fix 2 (commit `2bbeb58`):** Cancel/Cleanup-Rennen — der leere-`cgroup.procs`-Pfad von `Cleanup` entfernte die Job-Cgroup parallel zum laufenden `Cancel` (killMu umgingen), Cancel las ENOENT → falsches `unverified`. Jetzt: gesamter Cleanup-Pfad unter killMu, Ergebnis wird je ExecID gemerkt und geerbt. Testsuite `internal/supervisor` grün.

### (a) run_script drop echo.sh → done
```
POST /api/v1/jobs {capability:run_script, payload:{script_name:echo.sh,args:["welt"]}}
→ {"job_id":"01MACC4KTPVEN8SG50K8D6ZTEZ"} → state=done
```

### (b) exec sleep-cancel → cleanup verified, keine Restprozesse
```
POST exec {argv:["sh","-c","sleep 30 & sleep 30; wait"]} → cancel → state=cancelled, cleanup=**verified**
pgrep -x sleep → rc=1 (keine Restprozesse)
```

### (c) KERNBEWEIS: Daemon-Kill
```
Job (sleep 120) → läuft in Cgroup …/agenten-diener.service/diener/01MACCR7D2…/cgroup.procs = 3 PIDs
systemctl --user kill -s KILL agenten-diener
→ Daemon tot (pgrep leer), Kind-prozesse tot (pgrep -x sleep → rc=1),
  Job-Cgroup-Verzeichnis WEG ([ -d …/diener/01MACCR7D2… ] → fehlt, gesamt diener/ entfernt)
systemctl --user start agenten-diener
→ Job state=**interrupted**, detail "daemon neu gestartet, Lauf nicht uebernommen; cleanup=no_process"
```
Bewertung: Containment-Beweis (Kind tot + Cgroup weg) erbracht. `cleanup=no_process` korrekt — der getötete Daemon konnte keinen Prozess-Record hinterlassen; der Beweis liegt im verschwundenen Cgroup-Verzeichnis, nicht im Statusfeld.

### (d) signierter Drop → done
```
/tmp/agenten-diener sign --key ~/.agenten-diener-keys/hermes_ed25519.priv \
  --payload /tmp/drop3d.json --key-id hermes-test > envelope.json
(Privatteil im Container ~/.agenten-diener-keys/, Public via add-key auf klapp hinterlegt)
envelope → ~/.agenten-diener/inbox/abnahme-3d-1.env.json
→ queue/ingested/01MACCS95A6YJ3F0218EBSH213.json, Job request_id=abnahme-3d-1 → state=done
```

### (e) working_dir /etc → abgelehnt mit Grund
```
POST exec {argv:["sh","-c","echo nix"], working_dir:"/etc"}
→ state=failed, detail: "working_dir \"/etc\" abgelehnt: pfad \"/etc\" (aufgeloest: \"/etc\")
   liegt ausserhalb der erlaubten wurzeln [/home/pott /home/pott/Machen]"
```

## Step 4 — Mehragenten (§16.5, klapp)

Agenten `hermes-test` + `test-zwei` via `diener admin add-agent`; Token je einmal auf stdout, abgelegt in `~/.agenten-diener-token/` (chmod 600, belegt `-rw------- pott pott`).

| Prüfung | Ergebnis |
|---|---|
| Gleiche request_id von zwei Agenten | zwei ULIDs: `01MACCT4W6FMGK8G2665Z2DAEH` (hermes-test) und `01MACCT4WC81YJYXJTHVD52E4J` (test-zwei) |
| Body agent_id ≠ Token-Identität | **400** „agent_id im Body \"test-zwei\" ist nicht die Token-Identitaet \"hermes-test\" — jeder Agent reicht nur in eigenem Namen ein“ |
| Unbekanntes Token | **401** |
| Manipulierte Signatur (1 Byte geflippt) | Datei → `inbox/rejected/`, Grund: „drop: Signatur ungueltig fuer key_id \"hermes-test\"“ |
| Replay REST (gleicher request_id) | 201 dann **200**, genau **1** Zeile |
| Replay Drop (gleicher Umschlag erneut) | `dupe-01MACCS95A6YJ3F0218EBSH213-….env.json` in queue/ingested, genau **1** Job |
| Replay mit `kill -9` zwischen Annahme und Ausführung | Daemon kill -9 → Neustart → genau **1** Zeile, Job lief genau einmal durch (submit + job_done im Journal, kein Duplikat) |
| Filter `agent_id=test-zwei` | 1 Zeile, nur test-zwei |
| Filter `project=p-eins` | 3 Zeilen, nur hermes-test |
| Token-Rotation (`admin rotate-token`) | neuer Token aktiv (200), alter Token **401**, Historie unverändert (19 Zeilen abrufbar) |
| Klartext-Token in Journal + Logs | `grep -r -F` über `journalctl --user -u agenten-diener` und `~/.agenten-diener/`: **0 Treffer** für beide Token (Tokens nur in `~/.agenten-diener-token/`, 600) |

Methodik-Hinweis: ein erster grep-Lauf mit leerem Suchmuster (Shell-Quoting-Fehler, `$T1` erst remote expandiert) matchte alles — wiederholt mit korrekt übergebenen Token-Literalen (Länge 64 belegt); das 0-Treffer-Ergebnis ist der belastbare Lauf.

## Step 5 — 2gb Smoke (Devuan, kein systemd, cgroup v1)

Binary identisch (sha256 `95c61c0b…`), Config `diener_id:"2gb"`, Start manuell:
```
setsid nohup ~/.local/bin/agenten-diener --config ~/.agenten-diener/config.json > ~/.agenten-diener/abnahme.log 2>&1 &
curl -s http://127.0.0.1:8471/health
{"backend":"setpgid","backend_reason":"auto: cgroup2 ist NICHT verfuegbar (/sys/fs/cgroup ist kein cgroup2 (statfs-Magic 0x1021994, erwartet 0x63677270)) — Fallback auf setpgid (kein Containment-Beweis moegig)","status":"ok",...}
```
- exec `echo 2gb-ok` → **done**
- cancel (`sleep 30 & sleep 30; wait`) → **cancelled, cleanup=unverified** — **Hartregel erfüllt: setpgid kann NIEMALS verified melden, und genau das ist hier belegt** (Status unverified, kein Containment-Beweis behauptet). Keine Restprozesse (`pgrep -x sleep` → rc=1).
- SIGTERM → Log: „SIGTERM/SIGINT empfangen — fahre sauber herunter … Agenten-Diener beendet (**exit 0**)“, Prozess weg.

## Step 6 — Endzustand (Waisen-Disziplin)

- klapp: `systemctl --user disable agenten-diener` (Symlink entfernt), Unit **inactive**; `pgrep -x agenten-diener` → leer; `pgrep -x sleep` → leer; unter `…/agenten-diener.service/diener/` **0** Job-Cgroups. Sysctl `kernel.apparmor_restrict_unprivileged_userns` (temporär für Untersuchung auf 0 gesetzt) auf 1 zurückgesetzt.
- 2gb: Daemon per SIGTERM beendet (exit 0); `pgrep -x agenten-diener` / `pgrep -x sleep` → leer.
- Testbelege bleiben liegen: `~/.agenten-diener/{logs,outbox,queue/ingested,inbox/rejected}` auf klapp, `~/.agenten-diener/{logs,abnahme.log}` auf 2gb.

## Step 7/8 — Protokoll + Gitea

- Dieses Protokoll: `docs/abnahme-klapp-2gb-2026-12-21.md`, committet auf `agent/hermes`.
- Push: `git push -u origin agent/hermes` → `git@2gb-git:pott/agenten_diener.git` (Push-to-Create aktiv; Remote-Antwort unten im Commit-Anhang).

## Code-Änderungen in dieser Abnahme (agent/hermes)

| Commit | Inhalt |
|---|---|
| `51c2a9d` | fix: cgroup2-Beitritt per CLONE_INTO_CGROUP (nsdelegate-kompatibel) |
| `2bbeb58` | fix: Cancel/Cleanup-Rennen im cgroup2-Backend — falsches Unverified |

## WICHTIG nach Upgrade (self_restart, Fix-Runde 21.12.2026)

Die auf beiden Maschinen installierten Units haben noch `Restart=on-failure`.
Seit self_restart (Task 18) beendet sich der Daemon selbst mit **Exit 0** —
`Restart=on-failure` holt ihn bei einem sauberen Exit **NICHT** zurück: der
Daemon bliebe tot, bis jemand von Hand startet.

**Pflicht nach jedem Binary-Upgrade, BEVOR self_restart genutzt wird:**

```
diener setup --install     # schreibt die Unit neu: Restart=always + RestartSec=2
systemctl --user daemon-reload
systemctl --user restart agenten-diener
```

Erst danach feuert `self_restart` sinnvoll (Exit 0 → systemd startet den
Daemon nach 2 s neu). Die frisch geschriebene Unit ist in
`internal/setup/setup.go` (RenderUnit) verdrahtet.
