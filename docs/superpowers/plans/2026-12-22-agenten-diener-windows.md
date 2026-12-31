# Windows-Diener Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Agenten-Diener nativ auf windows/amd64 lauffaehig machen (jobobject-Backend, Task-XML-Autostart) und als EIN klickbares `agenten-diener-setup-<version>.exe` ausliefern.

**Architecture:** Ein Codebestand mit Build-Tags: die bestehende Backend-Abstraktion (`supervisor.Backend`) bekommt ein drittes Backend `jobobject` (Win32 Job Objects via `syscall.NewLazyDLL`). Autostart ist eine Aufgabenplanungs-Aufgabe (Task-XML, ONLOGON, RestartOnFailure). Der Installer ist ein eigenes `cmd/diener-setup`, das den Diener per `go:embed` enthaelt und Aufgabe/Firewall/Registry per `schtasks`/`netsh`/`reg`-Aufrufen einrichtet.

**Tech Stack:** Go 1.22.2 (`GOTOOLCHAIN=local`, `CGO_ENABLED=0`), modernc.org/sqlite, fsnotify — keine neuen Abhaengigkeiten. Win32-Aufrufe ausschliesslich ueber `syscall.NewLazyDLL`. Querbau aus dem Linux-Container; Windows-Lebendbeweis erst in der RDP-Abnahme.

**Spec:** `docs/superpowers/specs/2026-12-22-agenten-diener-windows-design.md` (beide Dateien immer zusammen lesen)

## Global Constraints

- Go 1.22.2, `GOTOOLCHAIN=local`, `CGO_ENABLED=0`. Querbau: `GOOS=windows GOARCH=amd64 go build ./...` muss nach Task 2 fuer ALLE Pakete durchlaufen (Vet genuegt nicht).
- Keine neuen Modul-Abhaengigkeiten. Win32 nur via `syscall.NewLazyDLL` (kernel32, advapi32 wo noetig). CLI-Wege (schtasks/netsh/reg) duerfen per exec aufgerufen werden.
- Fehlerkultur unveraendert: laute Fehler, unverwischter Exit-Code, keine versteckten Fallback-Ketten. Bestehende Config wird NIE überschrieben.
- Linux-Verhalten darf sich nicht aendern: nach JEDEM Task `go build ./... && go test ./...` (linux/amd64) gruuen.
- Windows-Code, der auf Linux nicht ausführbar ist, wird per `GOOS=windows go vet ./...` + `GOOS=windows go build ./...` + `GOOS=windows go test -run XXX_keine ./...` (Kompilieren der Tests!) abgesichert; Lebendbeweis ist Task 8.
- Token-Dateipfad Windows: `%USERPROFILE%\.agenten-diener-token\<agent>`; Daemon-Verzeichnis: `%LOCALAPPDATA%\agenten-diener\`.
- TLS-Addon bleibt Linux-only (Nicht-Ziel des Specs): Windows-Config mit `tls`-Feld = lauter Startabbruch.
- Commits auf Ast `agent/hermes`, Autorenschaft `hermes-agent <hermes-agent@local>`.

## Review Focus

1. **run_script ohne Exec-Bit:** Go meldet auf Windows fuer jede Datei Mode 0666 — der bestehende Exec-Bit-Check (`info.Mode()&0o111 == 0`) wuerde JEDEN run_script auf Windows unmoeglich machen. Erwartet: Interpreter-Praefix nach Endung, kein Mode-Check.
2. **Gross-/Kleinschreibung der Pfade:** `C:\Users\x` und `c:\users\x` sind derselbe allowed_root — Vergleich muss auf Windows case-insensitiv sein, auf Linux bleibt er sensibel.
3. **UNC-Pfade:** `\\server\share\...` als working_dir/Auftrag — laut ablehnen (bis Bedarf), nie still akzeptieren.
4. **self_restart ohne Supervisor-Marker:** von Hand gestarteter Diener (kein `DIENER_SUPERVISED=1`) muss self_restart laut ablehnen und darf NICHT exiten.
5. **Installer-Wiederholung und ohne Admin:** zweiter Lauf = Update (Config+Token bleiben, Binary atomar getauscht); UAC abgelehnt = Abbruch, BEVOR irgendetwas geschrieben wird.
6. **Fremde Admin-Credentials:** eleviert mit einem anderen Konto als dem Konsolensitzer -> der Installer bricht vor dem ersten Schreibschritt laut ab (Task/ARP/LOCALAPPDATA wuerden ins Admin-Profil wandern).

---

### Task 1: Plattform-Split des supervisor-Pakets + Backend-Auswahl

**Files:**
- Modify: `internal/supervisor/cgroup2.go` (Build-Tag oben), `internal/supervisor/setpgid.go` (Build-Tag oben)
- Modify: `internal/supervisor/cgroup2_test.go`, `cgroup2_race_test.go`, `setpgid_test.go` (Build-Tag oben)
- Modify: `cmd/diener/main.go` (pickBackend, Zeilen ~278-302, in eigene Dateien verlagern)
- Create: `cmd/diener/pickbackend_linux.go`, `cmd/diener/pickbackend_windows.go`
- Modify: `internal/config/config.go:86` (validBackends) + Fehlermeldung Zeile 282
- Test: `internal/config/config_test.go` (jobobject-Faelle)

**Interfaces:**
- Consumes: nichts Neues.
- Produces: `validBackends = {auto, cgroup2, setpgid, jobobject}`; `pickBackend(cfg *config.Config, selfExe string) (supervisor.Backend, string, error)` jetzt plattformgetrennt; Windows-Zweig: `auto` -> jobobject, fest gesetztes cgroup2/setpgid -> lauter Fehler.

- [ ] **Step 1:** `//go:build linux` als erste Zeile in cgroup2.go, setpgid.go und den drei zugehoerigen Testdateien einfügen (darunter `package supervisor`).
- [ ] **Step 2:** In `config_test.go` zwei Tests anlegen: `TestBackendJobobjectGueltig` (backend=jobobject laedt) und `TestBackendUnbekanntListetErlaubte` (fehlerhafter Wert; Fehlermeldung nennt `jobobject`). Laufen lassen: FAIL (jobobject noch ungültig).
- [ ] **Step 3:** validBackends um `jobobject` erweitern, Fehlermeldung auf `auto, cgroup2, setpgid, jobobject` aktualisieren. Tests: PASS.
- [ ] **Step 4:** pickBackend aus `cmd/diener/main.go` nach `pickbackend_linux.go` (identischer Code, `//go:build linux`) verschieben. `pickbackend_windows.go` (`//go:build windows`) anlegen: `auto` -> `supervisor.NewJobObject()`; fest gesetztes cgroup2/setpgid -> lauter Fehler. Damit das kompiliert, entsteht in DIESEM Task `internal/supervisor/jobobject_windows.go` als Stub: `Name()` = "jobobject", `Available()` = (true, Reason), `Start/Wait/Cancel/Cleanup` geben lauten "noch nicht implementiert"-Fehler; Task 2 fuellt ihn voll aus.
- [ ] **Step 5:** Verifizieren: `go build ./... && go test ./...` (linux) gruuen; `GOOS=windows GOARCH=amd64 go build ./...` laeuft durch (supervisor-Paket kompiliert jetzt unter Windows).
- [ ] **Step 6:** Commit: `feat: Plattform-Split supervisor (Build-Tags) + jobobject in validBackends`.

### Task 2: jobobject-Backend (Win32 Job Objects)

**Files:**
- Modify: `internal/supervisor/jobobject_windows.go` (Stub aus Task 1 -> voll)
- Create: `internal/supervisor/jobobject_decision.go` (ohne Build-Tag, plattformneutral, damit auf Linux testbar)
- Test: `internal/supervisor/jobobject_decision_test.go`

**Interfaces:**
- Consumes: `supervisor.Backend` (Name/Available/Start/Wait/Cancel/Cleanup), `ExecSpec`, `Handle` (Feldbelegung: `PGID` = Root-PID, `StartTicks` ungenutzt=0, `CgroupPath` leer).
- Produces: `NewJobObject() *JobObject` mit `Name() == "jobobject"`; `verified`-Regel als testbare Funktion `cleanupStatus(rootPID int, handleClosed bool, openProcessAlive bool) CleanupStatus` (in jobobject_decision.go, plattformneutral).
- Entscheidung (Builder-Check #6): der CleanupStatus bleibt zeichengetreu `verified`/`unverified`/`failed` — KEIN neuer Statusstring. Die root-pid-Listen-Einschraenkung (Spec 2c) steht in der Available()-Begruendung, im Startbanner und in der Doku; API-, Journal- und cli-Vergleiche (`== supervisor.Verified`) bleiben intakt.

- [ ] **Step 1:** Failing test `TestCleanupStatusRegel` in jobobject_decision_test.go: handleClosed && !alive -> Verified; handleClosed && alive -> Failed; !handleClosed && !alive -> Unverified. (Semantik aus Spec 2c: Close killt per Definition; ein lebender Root nach Close = Failed.)
- [ ] **Step 2:** `go test ./internal/supervisor/ -run TestCleanupStatusRegel` -> FAIL (Funktion fehlt).
- [ ] **Step 3:** `cleanupStatus` in jobobject_decision.go implementieren; Jobobject-Struktur in jobobject_windows.go: LazyDLL-Handles fuer `CreateJobObjectW`, `AssignProcessToJobObject`, `TerminateJobObject`, `CloseHandle`, `CreateProcessW`, `OpenProcess`, `WaitForSingleObject`, `GetExitCodeProcess`. Start: CreateProcessW mit `CREATE_SUSPENDED` (dwFlags 0x4) -> AssignProcessToJobObject -> ResumeThread; Log-Handle (LogPath, Append, von der Datei geerbt) als STARTUPINFOW hStdOut/hStdErr. Wait: WaitForSingleObject(TimeoutSec*1000); Timeout -> TerminateJobObject + CloseHandle, Exit-Code != 0, err == nil (Konvention wie Linux). Cancel: TerminateJobObject + CloseHandle, dann `cleanupStatus` mit OpenProcess(Root-PID)-Poll. Cleanup: CloseHandle + derselbe Pfad. Available(): immer `(true, "windows job object verfügbar")`. Exit-Code-DWORD aus GetExitCodeProcess unveraendert durchreichen (Spec 9).
- [ ] **Step 4:** `go test ./internal/supervisor/` (linux) PASS; `GOOS=windows GOARCH=amd64 go vet ./...` und `GOOS=windows GOARCH=amd64 go build ./...` sauber; `GOOS=windows go test -c ./internal/supervisor/ -o /dev/null` kompiliert die Windows-Tests.
- [ ] **Step 5:** pickbackend_windows.go: `auto` -> NewJobObject(); fest cgroup2/setpgid -> lauter Fehler (Meldung spiegelt Linux-Formulierung). Commit: `feat: supervisor jobobject-Backend (Kill-on-Close, verified=root-pid-Liste)`.

### Task 3: boot_id-Pendant + Recovery-Plattform-Split

**Files:**
- Modify: `internal/worker/worker.go:241-250` (maschineBootID aufgerufen, Implementierung verlagert)
- Create: `internal/worker/bootid_linux.go`, `internal/worker/bootid_windows.go`, `internal/worker/bootid_decision.go` (ohne Build-Tag)
- Modify: `internal/worker/recovery.go:223,274` (syscall.Kill-Aufrufe)
- Create: `internal/worker/kill_linux.go`, `internal/worker/kill_windows.go`
- Test: `internal/worker/bootid_decision_test.go`

**Interfaces:**
- Produces: `maschineBootID() string` (Signature unveraendert, jetzt plattformgetrennt); Windows-Lese-/Schreibpfad: `~/.agenten-diener/boot_id` (UUID v4 + Zeile `boot_wallclock` RFC3339). Decision-Funktion: `shouldRewriteBootID(storedWall time.Time, now time.Time, uptime time.Duration) bool` — neu schreiben, wenn `storedWall` in der Zukunft liegt ODER `now - uptime` deutlich (>= 120 s) vor `storedWall` liegt (Prozessstartzeit-Luecke = neuer Boot).
- Entscheidung (Builder-Check #1, Boot-Modell wie Linux): die UUID bleibt ueber Daemon-Neustarts innerhalb desselben Boots stabil und wird NUR bei echtem Reboot neu geschrieben. Damit findet eine neue Daemon-Generation die running-Jobs der vorherigen Generation desselben Boots (ListRunningByBoot/MarkInterruptedRunning) — self_restart-Rueckholung (Exit 3, Task holt binnen ~1 min) ueberlebt sie als `interrupted`, nicht als `failed`/`stale_pid`.
- Entscheidung (Builder-Check #1, Recovery-Kill): auf Windows ist der Recovery-Kill strukturell ein No-op — der tote Daemon schliesst seine Job-Handles, `KILL_ON_JOB_CLOSE` hat die Kinder schon getoetet. Es wird NIE per PID getoetet, daher entfaellt die PID-Recycling-Sorge (kein GetProcessTimes-Gate). Handle-Felder des jobobject-Backends: `PGID` = Root-PID (nur Auskunft/Journal), `StartTicks` = 0, `CgroupPath` = leer.
- Produces: `hardKillGroup(pgid int) error` und `hardKillPid(pid int) error`; Windows-Versionen geben `errKillNotNeeded = errors.New("jobobject: Kinder sterben mit dem Handle — kein Kill nötig")` als nil-äquivalent zurueck; recovery.go behandelt `errKillNotNeeded` als Erfolg mit Journal-Zeile.

- [ ] **Step 1:** Failing test `TestShouldRewriteBootID` in bootid_decision_test.go: (a) gespeicherter Wallclock vor 3 Tagen, uptime 5 min, now -> true (neuer Boot); (b) Wallclock = now - uptime +/- 10 s -> false (Daemon-Neustart ohne Boot); (c) Wallclock in der Zukunft -> true.
- [ ] **Step 2:** Test ausfuehren -> FAIL.
- [ ] **Step 3:** bootid_decision.go + bootid_linux.go (bisheriger /proc-Code) + bootid_windows.go (Datei lesen; fehlt oder shouldRewrite -> neue UUID schreiben; Fehler -> panic wie bisher) implementieren. worker.go ruft nur noch `maschineBootID()`.
- [ ] **Step 4:** kill_linux.go (beide syscall.Kill-Pfade aus recovery.go) + kill_windows.go (errKillNotNeeded) abspalten; recovery.go nutzt die Helfer.
- [ ] **Step 5:** `go test ./internal/worker/` PASS (linux); `GOOS=windows go build ./...` + `GOOS=windows go test -c ./internal/worker/ -o /dev/null` sauber. Commit: `feat: boot_id-Pendant (persistierte UUID) + Recovery-Kill plattformgetrennt`.

### Task 4: Pfade, exec, run_script auf Windows

**Files:**
- Modify: `internal/paths/paths.go` (isUnder/resolveRoot)
- Modify: `internal/caps/runscript.go` (Exec-Bit-Check + Interpreter)
- Create: `internal/caps/interpreter_windows.go`, `internal/caps/interpreter_other.go`
- Test: `internal/paths/paths_test.go` (neue Faelle), `internal/caps/runscript_test.go` (neue Faelle)

**Interfaces:**
- Produces: `isUnder(child, parent string, caseInsensitive bool) bool` (Signature-Änderung intern; Aufrufer reichen `runtime.GOOS == "windows"` bzw. Testparameter). Produces: `interpreterPrefix(scriptPath string) []string` — windows: `.ps1` -> `["powershell.exe","-NoProfile","-ExecutionPolicy","Bypass","-File",p]`, `.cmd`/`.bat` -> `["cmd.exe","/C",p]`, sonst direkt `[p]`; other: immer `[p]`. Exec-Bit-Check nur noch in `interpreter_other.go` (Spec 9: auf Windows übersprungen).

- [ ] **Step 1:** Failing tests: `TestIsUnderCaseInsensitive` (C:\Users\x vs c:\users\X -> true bei caseInsensitive=true, false bei false) und `TestUNCAbgelehnt` (ValidateAgainstRoots mit `\\server\share` -> Fehler, auch wenn ein Root `\\server\share` heisst — UNC laut ablehnen mit eigenem Grund). In runscript_test.go: `TestInterpreterPrefixPs1/Cmd/Direkt` (rein logisch, aufrufbar auf Linux).
- [ ] **Step 2:** Tests ausfuehren -> FAIL.
- [ ] **Step 3:** paths.go: UNC-Erkennung (`\\`-Praefix) -> lauter Fehler "UNC-Pfade bis auf Weiteres abgelehnt"; isUnder mit caseInsensitive-Parameter (Windows-Aufruf: `strings.EqualFold` nach Volume-/Separator-Normalisierung). runscript.go: Exec-Bit-Check hinter `interpreterPrefix`-Paket verstecken (other-Datei behaelt bisherigen Fehlerwortlaut exakt), argv = interpreterPrefix(...) + args.
- [ ] **Step 4:** Alle betroffenen Tests PASS; linux `go test ./...` unveraendert gruuen; `GOOS=windows go build ./...` sauber. Commit: `feat: Windows-Pfade (case-insensitive, UNC laut ab), run_script-Interpreter statt Exec-Bit`.

### Task 5: self_restart + update_stage Windows-gerecht

**Files:**
- Modify: `internal/caps/selfrestart.go` (Gate + Exit-Code verlagert)
- Create: `internal/caps/selfrestart_gate_linux.go`, `internal/caps/selfrestart_gate_windows.go`
- Modify: `internal/caps/updatestage.go` (.vorher-Raeumung beim Start)
- Test: `internal/caps/selfrestart_test.go` (Windows-Gate-Faelle), `internal/caps/updatestage_test.go` (Startup-Cleanup)

**Interfaces:**
- Produces: `supervisorGate() error` plattformgetrennt — linux: bisheriger Code (/proc/1/comm + INVOCATION_ID/NOTIFY_SOCKET); windows: `os.Getenv("DIENER_SUPERVISED") == "1"` sonst Fehler "kein Supervisor-Marker (DIENER_SUPERVISED=1 aus der Aufgaben-Aktion): selbst_restart abgelehnt". Produces: Konstante `selfRestartExitCode int` — linux 0, windows 3 (Spec 2: RestartOnFailure greift nur bei Exit != 0). Produces: `sweepOldVorher(dir string) []string` (beim Daemon-Start aufrufen; loescht `*.vorher`-Reste, gibt geloeschte Namen zurueck — auf Windows ist Loeschen nach Exit des alten Prozesses erst jetzt sicher moeglich).

- [ ] **Step 1:** Failing test `TestWindowsGateOhneMarker`/`TestWindowsGateMitMarker`: Gate-Funktion mit gesetzter/ungesetzter Umgebungsvariable (bestehendes `gateGetenv`-Muster nutzen). Test `TestSweepOldVorher`: drei `.vorher`-Dateien im Temp-Verzeichnis -> alle weg, Namen sortiert zurueck.
- [ ] **Step 2:** Tests -> FAIL.
- [ ] **Step 3:** Gate-Split + `selfRestartExitCode` implementieren; selfrestart.go ruft nur noch `supervisorGate()` und exited mit `selfRestartExitCode`. `sweepOldVorher` in updatestage.go anlegen; `cmd/diener/main.go` ruft sie nach Config-Load mit dem Daemon-Verzeichnis und journalisiert die Liste.
- [ ] **Step 4:** Tests PASS; linux-Batterie gruuen; `GOOS=windows go build ./...` sauber. Commit: `feat: self_restart Windows-Gate (DIENER_SUPERVISED) + Exit 3, .vorher-Raeumung beim Start`.

### Task 6: setup --install Windows-Zweig (Task-XML)

**Files:**
- Modify: `internal/setup/setup.go` (Install/RunChecks-Verzweigung)
- Create: `internal/setup/taskxml.go` (ohne Build-Tag, testbar), `internal/setup/setup_windows.go` (Install-Zweig + Checks), `internal/setup/setup_linux_branch.go` (bisheriger Install/Check-Code mit Tag)
- Test: `internal/setup/setup_test.go` (XML-Golden)

**Interfaces:**
- Produces: `RenderTaskXML(exePath, home, tokenDir string) string` — Task-XML 1.2: Triggers LogonTrigger; Principals RunLevel=Limited; Settings: RestartOnFailure Interval=PT1M, ExecutionTimeLimit PT0S, DisallowStartIfOnBatteries false, MultipleInstances IgnoreNew; Aktion: `cmd.exe /C "set DIENER_SUPERVISED=1 && <exePath>"` — Task-XML kennt kein EnvironmentVariable-Feld, der Marker kommt per Befehlszeile; diese Zeile ist im Golden-Test festgeschrieben.
- Produces: `Install` windows: (1) Task-XML nach Temp schreiben, (2) `schtasks /Create /TN agenten-diener /XML <pfad> /F`, (3) Verzeichnisse + Config-Skelett wie Linux, (4) tmux-Pruefung entfaellt (laut übersprungen), TLS-Frage entfaellt (tls in Config -> lauter Fehler).
- Entscheidung (Builder-Check #3, Arbeitsteilung): der Task-XML-/Verzeichnisse-/Config-Kram lebt EINZIG hier in `internal/setup`. Der setup.exe (Task 7) delegiert: er ruft nach dem Binary-Kopie-Schritt `<exe> setup --install` auf und uebernimmt nur die Admin-Zusatzdinge (Firewall, ARP, Token+add-agent, Task-Start) und die Identitaets-Pruefung. `--check`-Abnahme faehrt ebenfalls der Diener selbst. Kein zweiter Task-XML-Pfad.

- [ ] **Step 1:** Failing Golden-Test `TestRenderTaskXMLInhalt`: gerenderter String enthaelt `LogonTrigger`, `RestartOnFailure`, `<Interval>PT1M</Interval>`, `RunLevel">Limited`, `DIENER_SUPERVISED=1`, exePath; XML parst mit encoding/xml (Round-Trip auf bekannte Knoten).
- [ ] **Step 2:** -> FAIL.
- [ ] **Step 3:** taskxml.go implementieren; setup.go in linux-/windows-Zweig gesplittet (bisheriger Code -> setup_linux_branch.go mit `//go:build linux`); setup_windows.go mit Install-Schritten 1-4 und RunChecks-Variante (Pruefpunkte: Aufgabe per `schtasks /Query /TN agenten-diener`, Firewall per `netsh advfirewall firewall show rule name=agenten-diener` — beide nur auf Windows ausgefuehrt, auf Windows-Tests als Interface injizierbar halten).
- [ ] **Step 4:** Tests PASS; linux-Batterie gruuen; `GOOS=windows go build ./...` sauber. Commit: `feat: setup --install Windows (Task-XML ONLOGON + RestartOnFailure PT1M)`.

### Task 7: setup.exe — der klickbare Installer

**Files:**
- Create: `cmd/diener-setup/main.go`, `cmd/diener-setup/run.go` (Logik, testbar), `cmd/diener-setup/argv.go` (Befehls-Konstrukteure), `cmd/diener-setup/manifest.xml`, `cmd/diener-setup/rsrc_windows_amd64.syso` (generiert), `cmd/diener-setup/embed/agenten-diener.exe` (Build-Artefakt, per .gitignore ausgeschlossen + im Build-Script erzeugt)
- Create: `scripts/build_windows.sh`
- Test: `cmd/diener-setup/run_test.go`, `cmd/diener-setup/argv_test.go`

**Interfaces:**
- Produces: `Run(args []string, stdout, stderr io.Writer, execCmd func(name string, argv []string) error) int` — wie internal/cli-Muster; `execCmd` injizierbar, damit die Installer-Schritte auf Linux durchgetestet werden koennen. Flags: `--uninstall`, `--purge` (nur mit --uninstall wirksam), sonst Install-Pfad.
- Produces: argv-Konstrukteure (pure Funktionen, table-getestet): `setupInstallArgs(exePath string) []string` = `[exePath, "setup", "--install"]` (Delegation gemaess Task 6), `schtasksRunArgs()` (`/Run /TN agenten-diener`), `schtasksEndArgs()`, `schtasksDeleteArgs()`, `addAgentArgs(exePath, dbPath, tokenPath, host string) []string` = `[exePath, "admin", "add-agent", "--agent-id", "hermes", "--type", "agent", "--host", host, "--token-file", tokenPath, "-db", dbPath]` (exakte Flags aus cmd/diener/main.go:382-387), `firewallAddArgs(port int) []string` (`netsh advfirewall firewall add rule name=agenten-diener dir=in action=allow protocol=TCP localport=8471`), `firewallDeleteArgs()`, `arpInstallArgs(displayName, version, uninstallCmd, installLocation string) []string` (`reg add HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\AgentenDiener /v ... /f` pro Wert: DisplayName, DisplayVersion, UninstallString, InstallLocation, NoModify=1), `arpDeleteArgs()`.
- Entscheidung (Builder-Check #2, Token-Provisionierung): die Auth vergleicht den Header-Token gegen einen SHA-256-Hash in der `agents`-Tabelle — die Zeile entsteht NUR durch `admin add-agent`. Der Installer ruft daher nach der Binary-Kopie zwingend `addAgentArgs` auf (db-Pfad = Daemon-Verzeichnis/diener.db). Token-Datei fehlt -> neuen Token erzeugen, schreiben, add-agent, Wert EINMAL in der Konsole. Token-Datei vorhanden -> KEIN neuer Token; add-agent wird trotzdem aufgerufen (selbstheilend, wenn die DB frisch geloescht wurde): meldet add-agent "Agent existiert bereits" (genaue Fehlermeldung beim Implementieren aus `internal/store/agents.go` ablesen und im Test festschreiben), gilt das als Erfolg mit Konsole-Hinweis; jeder andere Fehler laut und Abbruch. Update-Lauf aendert den Token also nie.
- Entscheidung (Builder-Check #5, Elevations-Identitaet): Annahme ist elevierter Nutzer == angemeldeter Nutzer. Der Installer prueft das VOR jedem Schreibschritt: Token-Inhaber (`whoami`) gegen Besitzer der aktiven Konsolensitzung (`query user`); Verschiedenheit -> lauter Abbruch mit Erklaerung ("mit fremden Admin-Credentials installiert der Installer ins Admin-Profil — bitte als angemeldeter Nutzer elevieren"). Fremd-Profil-Support ist Kein Ziel.
- Embed: `//go:embed embed/agenten-diener.exe` + `var embeddedVersion, embeddedSHA string` per `-ldflags "-X main.embeddedVersion=... -X main.embeddedSHA=..."`.

- [ ] **Step 1:** Failing Tests in argv_test.go: jede Funktion gegen exakte argv-Zeile (wie oben in den Kommentaren festgeschrieben). run_test.go: (a) `TestInstallReihenfolge`: fake execCmd protokolliert; erwartet in Reihenfolge: Identitaetscheck (whoami, query user), Binary-Kopie, `setup --install`, add-agent, Firewall-Delete, Firewall-Add, reg add x N, schtasks /Run; zusaetzlich `TestIdentitaetVerschieden`: fake liefert verschiedenen Konsolensitzer -> Exit != 0, KEIN einziger Schreibschritt protokolliert; (b) `TestBestehendeConfigUnangetastet`: vorhandene config.json bleibt bytegleich, Token-Datei vorhanden -> KEIN neuer Token, add-agent trotzdem aufgerufen, Konsole nennt nur den Pfad; (c) `TestNeuerTokenSichtbarEinmal`: generierter Token exakt einmal in stdout, Dateiname `.agenten-diener-token/hermes`; (d) `TestUninstallLoeschtKonfiguriertes`: Task/Firewall/reg-Weg, Config-/Token-Verzeichnis bleibt; mit `--purge` kommt eine RÜCKFRAGE (Zeile in stdout) und ohne Bestaetigung wird NICHT geloescht; (e) `TestAddAgentDuplicateToleriert`: fake execCmd meldet die (aus internal/store/agents.go abgelesene) "existiert bereits"-Meldung -> Installer macht weiter (Exit 0), jeder andere Fehler -> Exit != 0.
- [ ] **Step 2:** Tests -> FAIL.
- [ ] **Step 3:** run.go + argv.go implementieren. Install-Schritte im Detail: sha256 des eingebetteten Binars gegen `embeddedSHA` pruefen (Lautheit, BEVOR geschrieben wird); Identitaetscheck (Entscheidung #5); Binary nach `%LOCALAPPDATA%\agenten-diener\agenten-diener.exe` (Windows: erst `.new`, dann Rename; laufende Task vorher `/End`); dann `setup --install`-Delegation (Verzeichnisse/Config/Task — alles in internal/setup, Task 6), dann add-agent (Entscheidung #2), Firewall idempotent (Delete vor Add, Delete-Fehler "rule not found" tolerieren — als erwartbarer Exit, alles andere laut); ARP-Eintrag; zum Schluss `schtasks /Run` + Konsolentext: Token-Pfad + -Wert, Fleet-Config-Hinweis (`"hosts": {"win": "http://<diese-ip>:8471"}`), SmartScreen-Dokuzeile.
- [ ] **Step 4:** `manifest.xml` (assemblyIdentity, `requestedExecutionLevel level="requireAdministrator"`) + `scripts/build_windows.sh`: (1) Querbau Diener -> `cmd/diener-setup/embed/`, (2) `go run github.com/akavel/rsrc@v0.10.2 -manifest cmd/diener-setup/manifest.xml -output cmd/diener-setup/rsrc_windows_amd64.syso` (Netzwerk nur zur Generierung; .syso committen), (3) `GOOS=windows go build -ldflags "-X main.embeddedVersion=$(git describe) -X main.embeddedSHA=$(sha256sum embed/...)" -o dist/agenten-diener-setup-<version>.exe ./cmd/diener-setup`, (4) sha256 beider Artefakte ausgeben. `.gitignore` um `cmd/diener-setup/embed/` und `dist/` erweitern.
- [ ] **Step 5:** Tests PASS; `bash scripts/build_windows.sh` erzeuge beide exe; `GOOS=windows go test -c ./cmd/diener-setup -o /dev/null` kompiliert. linux `go test ./...` gruuen. Commit: `feat: setup.exe (go:embed, requireAdministrator, Task/Firewall/ARP, --uninstall)`.

### Task 8: Doku + Abnahme-Batterie (RDP)

**Files:**
- Create: `docs/windows-install.md` (Nutzer-Doku: Doppelklick, UAC, Token-Weitergabe an token_dir, Fleet-Host, SmartScreen-Realitaet, Update = exe erneut laufen, Deinstallation)
- Create: `docs/abnahme-windows.md` (Ausfuell-Protokoll, Vorlage wie `docs/abnahme-klapp-2gb-2026-12-21.md`)
- Modify: `README.md` (Windows-Abschnitt + Verweis)

**Interfaces:**
- Consumes: setup.exe aus Task 7; diener-cli Fleet-Config `/work/src/diener-cli.json` (Host `win` traegt der Nutzer bei RDP-Test ein).
- Produces: Abnahme-Checkliste (identisch zu Task-13-Batterie): /health backend=jobobject; exec /bin/echo-Pendant `cmd /C echo`; cancel -> `verified (root-pid-liste)`; Kill-Replay (Daemon abschiessen -> interrupted, genau 1 Replay); Token ohne Plaintext-Treffer in Logs; self_restart -> Task holt zurueck (Uptime klein, Job done); update_stage -> neue Version + Rueckweg.

- [ ] **Step 1:** Beide Doku-Dateien schreiben (install-Doku knapp, ~60 Zeilen; Abnahme als Tabelle mit Spalten Schritt/Kommando/Soll/Ist).
- [ ] **Step 2:** README-Windows-Abschnitt (5-8 Zeilen) + Link.
- [ ] **Step 3:** Komplette Batterie VORAB gegen den in der Sandbox-Windows (172.22.0.200) manuell per base64-Transfer + `schtasks` gestarteten Diener abfahren, soweit moeglich (Build-Smoke, kein Abnahme-Ersatz — im Protokoll als Vorab-Smoke kennzeichnen). Nur mit ausdruecklicher Freigabe im aktuellen Chat durchfuehren (Windows-Lane-Regel).
- [ ] **Step 4:** Commit: `docs: Windows-Install-Doku + Abnahme-Batterie`.
- [ ] **Step 5:** Uebergabe an den Nutzer: `dist/agenten-diener-setup-<version>.exe` per LAN-Pfad; Nutzer installiert per RDP manuell; Agent faehrt die Batterie gegen `win` in der Fleet-Config und fuellt das Protokoll aus.

---

## Selbst-Review (Ergebnis)

- Spec-Abdeckung: jobobject (T2), Task-XML/Self-Restart-Gate (T6/T5), boot_id (T3), verified-ehrlich (T2), update_stage (T5), Pfade/UNC (T4), exec/run_script (T4), Token/icacls-Grenze (T7 Doku), gpu_status unveraendert (kein Task noetig — laeuft), setup.exe inkl. ARP/--uninstall/SmartScreen (T7/T8), RDP-Testlane (T8). TLS bewusst ohne Task (Linux-only).
- Groessen-Hinweis des Nutzers ("nicht zu viel Arbeit"): 8 Tasks, kein Wizard, kein Signing, kein Dienst, GPU-Lane bleibt Roadmap.
