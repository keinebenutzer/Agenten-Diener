# Design: Agenten-Diener für Windows (windows/amd64)

Status: **Ausgebaut und abgenommen** (Brainstorming Nutzer 22.12.2026; die
Setzungen des Nutzers stehen unter „Gelöst").

> **Entscheidungsänderung 22.12. abends (Nutzer, nach Realbetrieb):**
> ONLOGON-Aufgabe verworfen — „das ist doch alles pfusch. machen wir es do
> als dienst". Der Windows-Supervisor ist jetzt ein **NSSM-Dienst**
> (NSSM 2.24.1 Win64, gepflegter Fork `fawno/nssm.cc`, sha256-Pin im
> Installer, GPL-Lizenz beigelegt, ins setup.exe eingebettet — kein winget
> nötig). Boot-Autostart ohne Anmeldung, NSSM-Restart bei jedem Exit (15 s),
> Konsolenausgabe -> logs\\service.log, `DIENER_SUPERVISED=1` per
> AppEnvironmentExtra. Die alte Aufgabe wird bei Install/Uninstall
> migriert/gelöscht, taskxml.go entfernt. Fallgrube: `--home` muss auch
> USERPROFILE setzen (os.UserHomeDir liest auf Windows nicht HOME —
> LocalSystem-Dienst fand die Config sonst in systemprofile).
> ABNAHME 22.12.: Sandbox (192.168.23.171, flüchtig — nach Reset neu
> installieren): Dienst RUNNING, exec exit_code=3+stdout, NSSM-Crash-Restart
> in 25 s, nssm-Hash=Pin. Echter Rechner .51/wintest: BOOT 17:36:13 ->
> DAEMON-START 17:36:25 (12 s, Vater nssm.exe, vor jeder Anmeldung),
> sc query RUNNING, Aufträge inkl. Cancel bewiesen.

## Warum

Agenten im LAN wollen Aufträge auch auf Windows-Rechnern asynchron ausführen —
mit demselben Versprechen wie auf Linux: der Auftrag überlebt abbrechende
Verbindungen, und beim Abbruch sterben ALLE Kindprozesse (kein Waisen-Problem).
Der Nutzer steuert Windows heute über OpenSSH; genau dort zeigt sich dieselbe
Lücke wie damals auf Linux: bricht die SSH-Session ab, hängen Kindprozesse in der
Luft. Der Diener muss VOR ORT sitzen und die Prozessbaum-Sorge übernehmen.

Zweite Triebkraft (Nutzer 22.12.): Windows-Nutzer sind „eher faul" und erwarten
eine klickbare Datei. Auslieferung ist deshalb **ein einziges setup.exe**, kein
Kommando-Zoo.

## Ziele

- Natives `windows/amd64`-Binary, kreuzkompiliert aus demselben Codebestand.
- Identische Außenwelt: REST-API, Token-Auth, Queue, Inbox, `stdout_tail`,
  diener-cli / diener-mcp (portabel — Fleet-Config bekommt nur einen Host).
- **Beweisbare Prozess-Hygiene** auf Windows (kein Behelf-Backend).
- Autostart per ONLOGON-Aufgabe (Nutzersetzung: reicht) + Rückholung;
  **einmalige Admin-Abfrage per UAC ist erwartet und gewollt** (Nutzer:
  „klar admin rechte müssen sein"; heute üblich: Rechtsklick „Als Administrator
  ausführen").
- `self_restart` und `update_stage` funktionieren Windows-gerecht.

## Nicht-Ziele

- **GPU-Aufträge auf Windows.** Bewusst zurückgestellt (Nutzer 22.12.: für ihn
  undenkbar, andere Agentennutzer könnten es anders sehen; massiver Mehraufwand).
  Roadmap-Eintrag: *GPU-Lane Windows — nur bei gemeldetem Bedarf.*
- Kein Windows-Dienst (SCM), keine GUI. **Kein MSI und kein Installer-Framework**
  — Nutzer 22.12.: „wer mehr will, kann das auf basis unserer Arbeit gerne
  machen". Wir bauen die exe, nicht die Alternativen.
- Kein WSL-Diener (bedient keine Windows-Prozesse, doppelte Dateisicht).
- Kein Autologon-Gefrickel (Nutzer 22.12.: über SSH nicht zum Laufen gebracht;
  ONLOGON + angemeldete/RDP-Sitzung ist die Betriebsvoraussetzung).

## Anti-Ziele

- Ein Windows-Fork, der vom Linux-Bestand abweicht.
- Versteckte Fallback-Ketten (auch hier: laute Fehler, unverwischter Exit).

## Constraints

- Go-1.22-Pin, CGO aus; Abhängigkeiten bleiben modernc.org/sqlite + fsnotify
  (beide Windows-fähig). **Neue Abhängigkeiten vermeiden:** Win32-Aufrufe über
  `syscall.NewLazyDLL("kernel32.dll")` — kein `golang.org/x/sys` nötig.
  Für den Installer gilt dasselbe: Registry/Task/Firewall über advapi32- und
  netsh/schtasks-Wege, kein Framework.
- Testlane: **der Nutzer testet die Installation manuell per RDP** auf einem
  echten Windows-Rechner (Nutzer 22.12.). ONLOGON greift bei (RDP-)Anmeldung —
  Autologon wird nicht benötigt. Die Sandbox-Windows (`172.22.0.200`, OpenSSH +
  pwsh) dient nur für Build-Smokes, nicht für die Abnahme. Datei-Transfer wie
  gehabt: base64 über stdin, kein scp.

## Ansätze (gewählt: A)

- **A — Ein Codebestand, drittes Supervisor-Backend `jobobject`** (Build-Tags).
  Die Registry hat Backend-Abstraktion bereits (cgroup2/setpgid/auto); Windows
  bringt sein echtes Gegenstück mit: **Job Objects**. Trade-off: einige
  plattformspezifische Dateien (`//go:build windows|!windows`) — dafür geteilte
  Tests, geteilte Fehlerkultur, ein Release.
- B — Separater Windows-Port: schnell startbar, aber zwei Fehlerkulturen; verworfen.
- C — WSL-Diener: bedient die falsche Prozesswelt; verworfen.

## Design (die Teile, die Windows betreffen)

1. **Supervisor `jobobject`:** `CreateJobObjectW` +
   `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`; Prozess wird `CREATE_SUSPENDED`
   gestartet, `AssignProcessToJobObject`, dann resume. Kill = Handle schließen →
   ganzer Baum inkl. Enkel tot. `verified`-Semantik wie cgroup2 (alle tot +
   Handle zu); Abbruch-Timeout analog `grace_sec` (TerminateJobObject).
   Backend `auto`: windows → jobobject.
2. **Supervisor-Pendant zu systemd:** Aufgabenplanung per **Task-XML**
   (`schtasks /Create /XML` mit `<RestartOnFailure><Interval>PT1M</Interval>` —
   der reine schtasks-CLI-Switch existiert NICHT) + ONLOGON, RunLevel Limited.
   Selbst-Exit für `self_restart` liefert Exit-Code != 0 (geplant: 3), damit die
   Rückholung greift; Rückhol-Verzögerung bis ~1 min (Intervall kalibrierbar —
   Builder-Entscheidung). Gate vor Annahme von `self_restart`: Aufgaben-Aktion
   setzt explizit `DIENER_SUPERVISED=1` (kein Raten über Elternprozesse); ohne
   Marker lauter Abbruch wie auf Linux.
   **Shutdown-Realität Windows:** `signal.NotifyContext` liefert im
   Task-Scheduler-Kontext nie ein Signal (keine Konsole, kein SIGTERM).
   Geordnete Pfade sind nur `self_restart` und HTTP-Shutdown; Logoff/Crash =
   Handle zu = Kinder tot (kill-on-close) — dokumentiertes Verhalten, keine
   Drain-Ordnung.
2b. **Boot-Identitaet (kritisch, vom Builder-Check gefunden):** Der Worker
   haengt an `boot_id` (`/proc/sys/kernel/random/boot_id`) und wuerde auf
   Windows beim Start paniken. Windows-Pendant: persistierte UUID in
   `~/.agenten-diener/boot_id` (neu geschrieben bei Daemon-Generierung nach
   Neustart, erkennbar an Prozessstartzeit-Luecke) — Recovery-Meldung
   `interrupted` gilt pro Daemon-Generierung, nicht pro echtem Boot.
2c. **verified-Semantik ehrlich definieren:** Windows hat keine API, die
   Job-Mitglieder listet. `verified` auf Windows = alle bekannten Root-PIDs und
   abgeleiteten Kinder per `OpenProcess`-Poll tot ODER Handle-Close vollzogen
   (Close killt per Definition). Status hegt `verified (root-pid-liste)` —
   staerker als setpgid (Enkel brechen nicht aus), aber nicht die
   cgroup2-Vollzaehligkeit behaupten.
3. **update_stage:** Windows erlaubt **Umbenennen** einer laufenden exe (nicht
   Löschen/Überschreiben) → der Drei-Rename-Tanz funktioniert unverändert;
   die `.vorher`-Löschung wird auf den nächsten Start wartengeschoben.
4. **Pfade:** `~` = `%USERPROFILE%`; `allowed_roots` mit Laufwerksbuchstaben;
   Vergleich groß-/kleinschreibungs­unsensitiv; UNC zulassen oder laut ablehnen
   (Entscheidung Builder: laut ablehnen bis Bedarf).
5. **exec:** argv direkt wie auf Linux (kein Shell-Parser); argv[0]-Auflösung
   über PATHEXT. `run_script`: `.ps1` via `powershell -ExecutionPolicy Bypass
   -File` (nur Scripts unter eigener Kontrolle) — im Detail protokolliert.
6. **Token-Dateien:** `%USERPROFILE%\.agenten-diener-token\<agent>`; chmod 600
   gibt es nicht — best effort `icacls`, Doku nennt die Grenze.
7. **gpu_status:** funktioniert unverändert (nvidia-smi-Auskunft, sonst
   available:false) — Auskunft ja, GPU-Aufträge bleiben Nicht-Ziel.
8. **setup:** kein systemd-Zweig; `--install` schreibt Aufgaben (Task-XML) +
   Verzeichnisse + Config-Skelett; `--check`-Prüfpunkte entsprechend (Aufgabe
   vorhanden? Logon-Typ? **Firewall-Freigabe TCP 8471** — ohne Regel blockt
   Defender inbound; `--check` meldet das laut). Der CLI-`setup`-Pfad bleibt
   für SSH-Fernwartung erhalten; die klickbare Auslieferung ist Abschnitt 11.
9. **Builder-Entscheidungen (vom Check abgenommen, nicht verhandelbar-noetig):**
   CreateProcessW via LazyDLL mit CREATE_SUSPENDED (kein os/exec-Shim, cgroup-
   Shim-Modell entfällt); run_script: Exec-Bit-Check übersprungen, `.ps1`/
   `.cmd`/`.bat` per Interpreter-Präfix, pwsh-5.1-garantiert / pwsh-7 wenn
   gefunden; Exit-Code-Mapping: 137-Konvention nur Linux, Windows-DWORD aus
   TerminateJobObject durchreichen; `validBackends` um `jobobject` erweitern,
   cgroup2/setpgid auf Windows laut blocken; UNC laut ablehnen; chmod/icacls
   best effort.
10. **Bau & Auslieferung:** `GOOS=windows GOARCH=amd64 go build`; Fleet-Config
    `{"hosts":{"win-test":"http://<win>:8471"}}`; Abnahme-Batterie wie Task 13
    (health, exec, cancel→verified, Kill-Replay, Token, self_restart,
    update_stage) — gefahren vom Agenten gegen den per RDP installierten
    Diener, plus **manueller Install-Test des Nutzers per RDP**.
11. **Auslieferung als setup.exe (Nutzersetzung 22.12.):**
    - Ein einziges Go-Programm `agenten-diener-setup-<version>.exe`
      (windows/amd64), das den Diener-Binary per `go:embed` enthält; Version
      und sha256 des Eingebetteten sind einkompiliert und werden laut
      verglichen, bevor irgendetwas geschrieben wird.
    - **Konsolen-Subsystem** (Doppelklick öffnet ein Fenster; Schritte und
      Token sind sichtbar) + Manifest `requireAdministrator`: normaler
      Doppelklick löst die UAC-Abfrage aus; „Als Administrator ausführen"
      funktioniert ebenfalls. Das Manifest liegt als `.syso` im Paket, erzeugt
      mit einem reinen Go-Werkzeug (rsrc) — keine C-Toolchain.
    - Was der Installer tut (in dieser Reihenfolge, jeder Schritt laut):
      a) Diener nach `%LOCALAPPDATA%\agenten-diener\` kopieren (der Daemon
         läuft später als normaler Anmelder, nicht als Admin).
      b) Verzeichnisse + Config-Skelett anlegen — bestehende Config wird
         NIE überschrieben (gleiches Gesetz wie auf Linux).
      c) Agent-Token erzeugen, nach
         `%USERPROFILE%\.agenten-diener-token\hermes` schreiben und den Wert
         EINMAL in der Konsole ausgeben (Pfad + Wert) — der Nutzer gibt ihn
         an die Agenten weiter (token_dir).
      d) Aufgabenplanung registrieren (Task-XML: ONLOGON, RunLevel Limited,
         RestartOnFailure PT1M) für den aktuell angemeldeten Benutzer.
      e) Firewall-Inbound-Regel TCP 8471 (`netsh advfirewall firewall add
         rule name=agenten-diener …`), idempotent: erst löschen, dann anlegen.
      f) Registry-Eintrag `HKCU\…\Uninstall\AgentenDiener` — die Installation
         erscheint unter „Apps & Features" mit Deinstallieren-Knopf
         (Kommando = `setup.exe --uninstall`).
    - `--uninstall`: Aufgabe + Firewall-Regel + Registry-Eintrag + Binary
      entfernen; Config-/Token-Verzeichnisse bleiben erhalten, `--purge`
      löscht sie nach lauter Rückfrage.
    - Update = setup.exe erneut ausführen (Binary-Austausch atomar per
      Rename; den laufenden Diener vorher stoppen — Detail
      Builder-Entscheidung).
    - **Kein Signatur-Zertifikat.** Doku nennt die Realität: aus dem
      LAN-Ordner gezogen gibt es kein Mark-of-the-Web und keinen Alarm; aus
      dem Browser-Download zeigt SmartScreen „Windows hat Ihren PC geschützt"
      — dann „Weitere Informationen → Trotzdem ausführen". Ein selbst
      ausgestelltes Zertifikat ändert daran nichts; nicht weiter verfolgen.

## Roadmap

- GPU-Lane Windows (CUDA-Env, Engine-Sidecar): **nur bei Bedarf**.
- Evtl. Windows-Dienst-Variante mit Admin, falls ein Rechner ohne Anmeldung dienen soll.

## Gelöst (Nutzerentscheide 22.12., zuvor offene Rückfragen)

1. **Testlane:** Der Nutzer testet die Installation manuell per RDP auf seinem
   Windows-Rechner; die Agenten-Abnahme-Batterie läuft danach gegen diesen
   Diener. ONLOGON greift bei (RDP-)Anmeldung — Autologon wird nicht benötigt
   und nicht eingerichtet (über SSH nicht erreichbar gemacht; kein Ziel).
2. **Firewall/Admin:** Einmalige Admin-Abfrage ist akzeptiert und Teil des
   Installer-Designs (requireAdministrator-Manifest). Ohne Admin läuft der
   Installer laut nicht los.
