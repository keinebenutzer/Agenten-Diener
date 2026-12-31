# Agenten-Diener: gui_screenshot (Phase 1) — Implementierungsplan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Der Agenten-Diener bekommt die Capability `gui_screenshot` — ein Screenshot des Desktops (Monitor 0, optional Region, png/jpeg) als Base64 im Job-`detail` — mit X11-Treiber (klapp/0gb) und Win32-Treiber (wintest/sandbox), beide ohne CGo.

**Architecture:** Neues Paket `internal/gui` (Driver-Interface + reine Logik ungetaggt testbar, X11-Treiber via `github.com/jezek/xgb` mit linux-Tag, Win32-Treiber via `golang.org/x/sys/windows` Syscalls mit windows-Tag) + neue Capability `internal/caps/guiscreenshot.go`, die den Treiber über `gui.New()` (build-gepatcht) wählt. Robustheits-Gate im Daemon: uniformes/Blackframe-Bild = lauter Fehler, nie stiller Müll als Erfolg.

**Tech Stack:** Go 1.22.2 (`GOTOOLCHAIN=local`, `CGO_ENABLED=0`), `github.com/jezek/xgb` (reines Go), `golang.org/x/sys/windows` (bereits indirect-Pfad), `image/png` + `image/jpeg` (Stdlib).

**Spec:** `~/Downloads/gui_ideen_diener.md` auf klapp (Nutzerdok, 540 Zeilen) +nutzerliche Setzungen aus dem Chat 30.12.: Wayland egal (X11+Windows Pflicht), schrittweise Einführung, Phase 1 = EIN Monitor (monitor 0), Robustität vor Breite, Ziel = automatische Fernsteuerung (geschlossener Regelkreis: Diener sieht/greift, Intelligenz beim Agenten).

## Global Constraints

- Go 1.22.2, `GOTOOLCHAIN=local`, `CGO_ENABLED=0` — statische Binaries für linux/amd64 und windows/amd64.
- Toolchain-Pin: Dependencies nur, was mit Go 1.22 baut (`jezek/xgb` ist pure Go; `golang.org/x/sys` bleibt auf dem indirect-Stand, kein Upgrade).
- Payload-Dekodierung STRIKT (`DisallowUnknownFields`) — Hausregel aus fileops/caps.
- Result-Vertrag: Bilder kommen ins `detail`-JSON (wie `file_fetch`: `{"content_b64": …}`), NICHT in stdout_tail.
- Blackframe-Gate: nach dem Capture, falls alle ge sampleten Pixel identisch → `failed` mit Grund „uniformes Bild — vermutlich Compositing/Session-0-Problem", nie als Erfolg.
- monitor-Parameter: nur `0` erlaubt (Default), `monitor > 0` = LAUTE Ablehnung („kommt mit Phase 2") — kein stiller Clamp.
- region: optional, muss innerhalb der Screen-Grenzen liegen, sonst laute Ablehnung.
- format: `png` (Default) oder `jpeg`.
- DISPLAY/XAUTHORITY: Daemon-Env zuerst, dann Defaults (`DISPLAY=:0`, `XAUTHORITY=~/.Xauthority` falls vorhanden); welcher Weg gripperl war steht im Detail-JSON. Klapp-Sonde 30.12.: Daemon hat BEIDES schon in der Env (DISPLAY=:0, XAUTHORITY=/home/pott/.Xauthority).
- Version-const in `cmd/diener/main.go`: 0.0.8 → **0.0.9** (Release-Disziplin: Label ÄNDERT SICH vor dem Rollout).
- Commit-Disziplin im geteilten Arbeitsbaum: NUR eigene Dateien stagen (`internal/gui/`, `internal/caps/guiscreenshot*.go`, `cmd/diener/main.go`, `go.mod`, `go.sum`, Plan-Dok) — die filelane-Änderungen (internal/api/filelane*.go, internal/cli/filelane*.go, api.go, api_test.go, run.go, worker.go) gehören zur平行en Lane und bleiben uncommitted/unberührt. **Niemals `git add -A`, niemals checkout/stash.**
- Diener-Restarts auf systemd-Hosts sind dauerfreigegeben (Nutzer 21.12.).

## Review Focus

- **Uniformer Desktop / Blackframe:** Compositing oder Session-0 liefert ein einfarbiges Bild — Erwartung: lauter Fehler statt „done" mit Schwarz. → Test in Task 1 (`isUniformFrame`), Live-Beweis Task 5.
- **Compose-/Stale-Root bei GPU-Compositing (X11):** GetImage auf dem Root kann altes/compositing-überspieltes Bild liefern — Erwartung: Dimensionen und Inhalt stimmen mit dem echten Desktop überein. → Live-Vergleich Task 5 (Dekodieren + Sichtung + Größen-Match gegen `xdpyinfo`/Root-Geometrie).
- **Region außerhalb des Screens:** Agent schickt region mit x+width > Breite — Erwartung: laute Ablehnung mit Zahlen, kein Wrap/Crash. → Test Task 1/3.
- **monitor=2 auf einstigem Desktop:** Erwartung: laute Ablehnung „Phase 2", nicht root-Window-0 doppelt. → Test Task 3.
- **Windows Session 0 (wintest/sandbox, NSSM LocalSystem):** Screenshot aus Session 0 trifft keinen sichtbaren Desktop — Erwartung: entweder echtes Bild (wenn Desktop-Sitzung existiert) ODER lautes Blackframe-/Fehler-Resultat. Kein beides still. → Live-Sonde Task 6 (Beweis, kein Muss-Erfolg).
- **Binary-Größe vs. file_write-Deckel (10 MB):** xgb macht das Binary größer — Erwartung: Transportweg заранее wählen (file_write nur ≤10 MB, sonst systemd-run http.server + curl). → Task 5 Schritt 1 misst erst.

---

### Task 1: Paket `internal/gui` — reine Logik (Treiber-Interface, Blackframe, Kodierung)

**Files:**
- Create: `internal/gui/gui.go` — `Rect`, `Driver`-Interface, `DriverInfo`, `New() (Driver, error)` (build-gepatcht, in Task 2/4 definiert), `isUniformFrame(img *image.RGBA, samples int) bool`, `SampledPixelCount`-Konstante.
- Create: `internal/gui/encode.go` — `Encode(img *image.RGBA, format string) (data []byte, mime string, err error)` (png/jpeg, jpeg-Qualität 90), `DetailJSON(img *image.RGBA, data []byte, format, via string) (string, error)` — liefert das `{"content_b64","format","mime","width","height","bytes","sha256","via"}`-JSON.
- Create: `internal/gui/gui_test.go`, `internal/gui/encode_test.go` — Tests OHNE X/Windows (reine Logik, läuft in der Container-Batterie).
- Create: `internal/gui/driver_linux.go` (`//go:build linux` — vorerst nur `func newPlatformDriver() (Driver, error)`-Deklaration, Body kommt in Task 2) und `internal/gui/driver_windows.go` (`//go:build windows`, Body in Task 4). Damit `go build ./...` auf beiden Zielen ab Task 1 grün ist.

**Interfaces:**
- Consumes: `image.RGBA` (Stdlib), `crypto/sha256`, `encoding/base64`.
- Produces:
  - `type Rect struct{ X, Y, Width, Height int }`
  - `type DriverInfo struct{ Display, Auth string; Width, Height int; Via string }` — `Via` = „env" oder „default"
  - `type Driver interface { Screenshot(region *Rect) (*image.RGBA, error); Info() DriverInfo; Close() error }`
  - `func New() (Driver, error)` — build-gepatcht via `newPlatformDriver()`
  - `func isUniformFrame(img *image.RGBA, samples int) bool` — samplet gleichmäßig über das Bild (zeilen- UND spaltenweise, mind. 64x64 Abtastgitter), true wenn ALLE Samples identisch (RGBA-Vergleich). Leeres Bild (0 Fläche) = true.
  - `func Encode(img *image.RGBA, format string) ([]byte, string, error)` — format „png"|"jpeg"; unbekannt = lauter Fehler.
  - `func DetailJSON(img *image.RGBA, data []byte, format, via string) (string, error)`

- [ ] **Step 1: Failing Tests schreiben** (`gui_test.go`: `isUniformFrame` — einfarbig 4x4 true, 2-Farben-Bild false, leeres Bild true, Rauschen-Bild false; `encode_test.go`: PNG-Roundtrip dekodiert wieder 1920x1080 mit erwartetem Eckpixel, JPEG-Roundtrip Dimension+Modus, unbkanntes Format → Fehler, DetailJSON enthält alle Felder + sha256 stimmt + content_b64 dekodiert == data)
- [ ] **Step 2: Testlauf — muss rot sein:** `go test ./internal/gui/ -run 'Uniform|Encode|Detail' -v` → „no required module provides" bzw. Compile-Fehler (Package leer)
- [ ] **Step 3: Implementieren** — Signatures + Bodies wie oben; `isUniformFrame` samplet `min(Breite,64)` x `min(Hoehe,64)` Gitterpunkte.
- [ ] **Step 4: Testlauf grün:** `go test ./internal/gui/ -v` → PASS
- [ ] **Step 5: Commit** (nur diese Dateien + driver-Stubs): `git add internal/gui/ && git commit -m "feat(gui): Paket-Skelett — Driver-Interface, Blackframe-Gate, PNG/JPEG-Kodierung"`

### Task 2: X11-Treiber (`internal/gui/x11.go`)

**Files:**
- Create: `internal/gui/x11.go` (`//go:build linux`) — `NewX11() (Driver, error)`, `newPlatformDriver()`-Body ruft `NewX11()` auf.
- Modify: `go.mod`/`go.sum` — `go get github.com/jezek/xgb@latest` (Pin aus dem Build heraus; xproto-Unterpaket inklusive).

**Interfaces:**
- Consumes: Task-1-Interface (`Driver`, `Rect`, `DriverInfo`).
- Produces: `NewX11() (Driver, error)` — verbindet via xgb (`xgb.NewConn()` mit `DISPLAY`/`XAUTHORITY` aus Env bzw. Defaults, Reihenfolge: Env → Default, `Via` im DriverInfo meldet welchen), `xproto.GetGeometry` auf dem Root für Width/Height; `Screenshot(region)`: `xproto.GetImage` (Format ZPixmap, 0xffffffff) auf Root, BGRX→RGBA (Byte 0/2 tauschen, A=255), bei region != nil: Cropping client-seits (GetImage volles Root, dann Subimage — einfacher als server-seitige x/y/w/h-Grenzen); Fehlerpfade laut („X11-Verbindung fehlgeschlagen (DISPLAY/XAUTHORITY?): %w", „GetImage fehlgeschlagen: %w").
- **Bekannter Stolperstein (im Live-Test Task 5 zu beweisen, nicht zu raten):** bei GPU-Compositing kann der Root stale/schwarz sein. Erste Diagnose bei Müll: `xprop root window` + Vergleich der Root-Geometrie gegen `xdpyinfo`; falls stale → Nachtrag XComposite im Fehlerprotokoll (NICHT jetzt bauen).

- [ ] **Step 1: `go get github.com/jezek/xgb`** — go.mod Eintrag prüfen (`github.com/jezek/xgb v…`)
- [ ] **Step 2: Treiber schreiben** — Connect (xgb), Geometry, GetImage+BGRX-Swap, Region-Crop, Close. Build-Gate: `go vet ./internal/gui/` (linux).
- [ ] **Step 3: Cross-Compile-Gate:** `CGO_ENABLED=0 GOOS=linux go build ./... && CGO_ENABLED=0 GOOS=windows go build ./...` → beide grün (windows nutzt noch den Stub-Treiber aus Task 1/4)
- [ ] **Step 4: Commit:** `git add internal/gui/x11.go go.mod go.sum && git commit -m "feat(gui): X11-Treiber via jezek/xgb (GetImage auf Root, BGRX->RGBA, Region-Crop)"`

### Task 3: Capability `gui_screenshot` (`internal/caps/guiscreenshot.go`)

**Files:**
- Create: `internal/caps/guiscreenshot.go` — Payload-Typ `guiScreenshotPayload{Monitor int; Region *rectPayload; Format string}` + `parseGuiPayload` (strikt), `Validate` (monitor<0 → Fehler; monitor>0 → „kommt mit Phase 2"; format leer → „png"; format nur png/jpeg; region: Width/Height>0, X/Y>=0, X+Width<=ScreenWidth — Screen-Breite kommt aus `Info()` des Treibers, also Validierung IM Handler nach Treiber-Connect; Validate prüft nur Form), `Handle` (gui.New() → Info() → Region-Grenzen-Check → Screenshot → isUniformFrame-Gate → Encode → DetailJSON → Result{ExitCode:0, Detail: json}).
- Modify: `cmd/diener/main.go` — `caps.GuiScreenshot(),` in die Registry-Liste (nach UpdateStage) + `Version = "0.0.9"`.
- Test: `internal/caps/guiscreenshot_test.go` — Payload-Validierung: leer → Default-Verhalten (monitor 0, png); `{"monitor":2}` → Fehler „Phase 2"; `{"monitor":-1}` → Fehler; `{"format":"tiff"}` → Fehler; `{"format":"jpeg"}` + `{"region":{...}}` → ok; Unbekanntes Feld → Fehler (strikt).

**Interfaces:**
- Consumes: `gui.New()`, `gui.Rect`, Task-1-Encode/DetailJSON/isUniformFrame; `registry.Capability`, `registry.RunCtx` (Home für XAUTHORITY-Default).
- Produces: Capability `gui_screenshot` mit SchemaJSON (Felder monitor/region/format), Validate, Handle. Detail-JSON wie Task 1 `DetailJSON` + `"via"`-Feld.

- [ ] **Step 1: Failing Tests** (Validierungsfälle oben; Handle-Test mit Stub-Treiber nicht nötig — der echte Beweis ist Task 5)
- [ ] **Step 2: Rot:** `go test ./internal/caps/ -run Gui -v`
- [ ] **Step 3: Implementieren** + Registry-Eintrag + Version 0.0.9
- [ ] **Step 4: Grün + Vollbatterie:** `go test ./internal/gui/ ./internal/caps/ -v` und dann `go test ./... 2>&1 | tail -20` (Reggression über alle Pakete; filelane-Tests der平行en Lane können rot sein — nur FESTHALTEN, nicht reparieren, nicht committen)
- [ ] **Step 5: Commit:** `git add internal/caps/guiscreenshot.go internal/caps/guiscreenshot_test.go cmd/diener/main.go && git commit -m "feat(caps): Capability gui_screenshot — Screenshot Monitor 0 als Base64 im Detail; Version 0.0.9"`

### Task 4: Win32-Treiber (`internal/gui/windows.go`)

**Files:**
- Create: `internal/gui/windows.go` (`//go:build windows`) — `NewWin32()`, `newPlatformDriver()`-Body; Syscalls via `golang.org/x/sys/windows`: `GetSystemMetrics` (Breite/Höhe Monitor 0 = Primär), `GetDC(0)`+`CreateCompatibleDC`+`CreateCompatibleBitmap`+`BitBlt(SRCCOPY)`+`GetDIBits` (32-bit, Top-Down biHeight negativ) + BGRA→RGBA-Swap; `Close` = ReleaseDC. **Phase 1 hat KEIN `KeyType`/Maus** — nur `Screenshot`/`Info`/`Close` (Interface ist schon kleiner).

**Interfaces:**
- Consumes: Task-1-Interface; `golang.org/x/sys/windows` (LazyProc via `windows.NewLazySystemDLL`).
- Produces: `NewWin32() (Driver, error)`; `newPlatformDriver()` (windows-Tag) ruft es.

- [ ] **Step 1: Treiber schreiben** (Doku im Kopf: Input-Structs/Union-Größen wie im Nutzerdok, aber NUR Screenshot-Pfad — kein SendInput)
- [ ] **Step 2: Cross-Compile-Gate:** `CGO_ENABLED=0 GOOS=windows go build ./... && CGO_ENABLED=0 GOOS=windows go vet ./internal/gui/`
- [ ] **Step 3: Commit:** `git add internal/gui/windows.go && git commit -m "feat(gui): Win32-Treiber (BitBlt/GetDIBits) — Phase 1 nur Screenshot"`

### Task 5: Live-Beweis klapp (X11)

**Files:** keine Repo-Änderungen (außer Fehlerprotokoll-Notizen bei Befunden).

**Interfaces:** Consumes: Task-3-Binary auf klapp. Produces: Beweiskette.

- [ ] **Step 1: Bauen + Transportieren:** `CGO_ENABLED=0 GOOS=linux go build -o dist/agenten-diener-gui009 ./cmd/diener` → `ls -la dist/` (Größe gegen 10-MB-file_write-Deckel!). Transport: ≤10 MB → `file_write` nach `/home/pott/.agenten-diener/gui009` (mkdir_parents, mode 0755); >10 MB → systemd-run http.server aus dem Container + curl auf klapp (Muster im Skill).
- [ ] **Step 2: Deploy:** `update_stage` (source_path=/home/pott/.agenten-diener/gui009, sha alt/neu) → `self_restart` (`{"drain_sec":5,"reason":"gui 0.0.9"}`) → ~15 s → `/health` muss `version 0.0.9` + kleiner uptime_sec zeigen; `caps` muss `gui_screenshot` listen.
- [ ] **Step 3: Erstsonde (read-only):** exec `xprop -display :0 root window | head -3` + `xdpyinfo | grep dimensions` — Referenz-Geometrie aufzeichnen.
- [ ] **Step 4: Hauptbeweis:** `submit --host klapp --cap gui_screenshot --payload-json '{"format":"png"}'` → Result-JSON → `detail.content_b64` dekodieren → PNG-Datei → **Größen-Match gegen Referenz-Geometrie** + `vision_analyze` (Ist das der echte Desktop? nicht schwarz/einfarbig?) + sha256 notieren.
- [ ] **Step 5: Region-Beweis:** Payload mit `{"region":{"x":100,"y":100,"width":400,"height":300}}` → Bild muss 400x300 sein; außerdem Negativtest region außerhalb → laute Ablehnung.
- [ ] **Step 6: jpeg-Beweis:** `{"format":"jpeg"}` → mime jpeg, kleiner als PNG.
- [ ] **Step 7: Rückweg-Sonde:** Binary auf klapp heißt weiter `agenten-diener`; `.vorher` liegt im Exec-Pfad-Verzeichnis (update_stage) — notieren. Fehler/Befunde → `handoff/agenten-diener-fehler.md`.

### Task 6: Windows-Lautsonde (wintest .51 / sandbox .171) — nur wenn Task 1–5 bewiesen

**Ziel-Erwartung (ehrlich):** NSSM-Dienst = LocalSystem = Session 0 → **Blackframe-Gate feuert laut ODER echtes Bild**, wenn eine interaktive Sitzung existiert. Beides ist ein korrektes Ergebnis; stilles Schwarz wäre der Bug.

- [ ] **Step 1:** `CGO_ENABLED=0 GOOS=windows go build -o dist/agenten-diener-gui009.exe ./cmd/diener` (+ sha256)
- [ ] **Step 2:** Transport per bewährter Windows-Lane (curl.exe von GitHub-raw ODER file_write-Detail-Route, Diener hat file_write) → `update_stage` (Slash-Pfade!) → `self_restart` (DIENER_SUPERVISED=1 passt) → /health 0.0.9
- [ ] **Step 3:** gui_screenshot-Sonde auf sandbox (TLS, https + ca_cert + `--ssl-no-revoke`-Regel für curl-Client-Tools gilt nur für curl — diener-cli prüft nicht) und/oder wintest; Resultat (Bild ODER lautes Gate-Fehler) dokumentieren.
- [ ] **Step 4: Abschluss:** Skill `agenten-diener` aktualisieren (GUI-Abschnitt), IDEEN_INDEX/Handoff-Notiz, Nutzerbericht.

## Out of Scope (Phase 2+, explizit)

Maus/Tastatur/Fenster, monitor>0, Multi-Monitor, Wayland, Failsafe-Ecke, `enable_gui`-Config-Flag (Phase 1: Diener-Prinzip „Helfer, nicht Pförtner" — Screenshot ist read-only, kein Gate nötig; das Flag kommt mit der Maus), MCP-Tool-Übersetzung für gui_screenshot (diener-mcp) — folgt, wenn der Klapp-Beweis steht (Rebuild diener-cli UND diener-mcp).