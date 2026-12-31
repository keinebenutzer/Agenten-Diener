# Arbeitsplan: Agenten-Diener — Maus & Tastatur (Phase 2)

**Datum:** 2026-12-30
**Ast:** `agent/hermes` in `/work/hermes/home/agenten_diener`
**Basis:** `ab05cf5` (Phase 1 `gui_screenshot` live auf klapp, Diener 0.0.9)
**Vorbild:** Plan `2026-12-30-agenten-diener-gui-screenshot.md` (gleiche Contract-Sprache)

---

## Ziel

Zwei neue Capabilities, aus dem Konzept-Dok `~/Downloads/gui_ideen_diener.md`
(klapp, 540 Zeilen):

- **`gui_mouse`** — Mauszeiger bewegen, klicken (links/rechts/mitten),
  Doppelklick, scrollen. Required: `action, x, y`.
- **`gui_keyboard`** — Text tippen (`action: type`) und Tastenkombinationen
  (`action: hotkey`, z. B. `["ctrl","s"]`). Required: `action`.

Regelkreis dahinter: Diener bleibt **dumm-starr** (sehen + eingreifen),
Intelligenz sitzt beim Agenten. `gui_window` ist ein Folge-Kandidat und
**explizit nicht** Teil dieses Plans.

## Architektur

### Schichten (gleiche Contract-Sprache wie Phase 1)

1. **`internal/gui`** — Treiber-Erweiterung um Eingabe:
   - gemeinsamer Vertrag (`input.go`): Aktions-/Button-Namen, Failsafe-Ecke,
   - `x11.go` bekommt die X11-Eingabe (XTEST-FakeInput, `jezek/xgb/xtest`),
   - `windows.go` bekommt die Win32-Eingabe (`SetCursorPos` + `SendInput`).
2. **`internal/caps`** — je eine Capability mit striktem Payload-Decoder
   (`DisallowUnknownFields`, Hausregel aus `fileops`) + Validate + Handle,
   Muster `guiscreenshot.go`.
3. **`cmd/diener/main.go`** — Registrierung + `Version` hoch.

### Driver-Interface: Erweiterung statt Seitensprung

Das bestehende `Driver`-Interface (`Screenshot`, `Info`, `Close`) wird um
drei Eingabemethoden erweitert:

```go
MouseMove(x, y int) error
MouseClick(x, y int, button string, double bool) error
MouseScroll(x, y int, delta int) error
TypeText(text string) error
Hotkey(keys []string) error
```

Beide Treiber (X11, Win32) implementieren alle fünf; kein Capability-Check
zur Laufzeit — ein Treiber ohne Eingabe ist ein lauer Build-/Runtime-Fehler
pro Methode (Hausregel: laute Fehler, kein stiller Fallback).

### X11-Eingabe (bewiesener Weg: klapp, `jezek/xgb` v1.3.1)

**Echte Signatur** (aus dem ModCache `xgb@v1.3.1/xtest/xtest.go:186` — das
Dok-Prototyp hat sie falsch, es fehlt `Time` und `Deviceid`):

```go
xtest.FakeInputChecked(c *xgb.Conn, Type byte, Detail byte, Time uint32,
    Root xproto.Window, RootX int16, RootY int16, Deviceid byte) FakeInputCookie
```

- `Type`: 2=KeyPress, 3=KeyRelease, 4=ButtonPress, 5=ButtonRelease,
  6=MotionNotify.
- `Detail` bei Buttons: 1=links, 2=mitte, 3=rechts; **Scroll: Button 4/5**
  (live auf klapp zu verifizieren, Task 5).
- `xtest.Init(conn)` einmal pro Verbindung (wie `NewX11`).

**Maus:** Move = FakeInput MotionNotify mit RootX/RootY. Klick = Move, dann
je nach Doppelklick 1× oder 2× ButtonPress+ButtonRelease. Scroll = |delta|×
Button 4/5 Press/Release-Paare.

**Keyboard (Text):** pro Rune Keysym = Unicode-Codepoint (lateinischer
Block: Keysym ≙ Codepoint; deutsche Umlaute abgedeckt). Keysym→Keycode
einpmalig via `xproto.GetKeyboardMapping`-Reply-Tabelle. Kein Keycode
gefunden → **lauter Fehler mit dem Rune** (Helfer, nicht Pförtner).
Clipboard-Weg (X11-Selection-Owner) nur für exotische Skripte als späterer
Ausbau — nicht Teil dieses Plans.

**Keyboard (Hotkey):** Named-Keys-Tabelle (`ctrl, shift, alt, super, enter,
tab, esc, space, backspace, …` → Keysym-Nummern: Control_L 0xFFE3,
Shift_L 0xFFE1, …). Ablauf: alle Modifier nach unten, Zieltaste nach unten,
Zieltaste nach oben, Modifier nach oben — kein Mask-Mathematik, reine
FakeInput-Sequenz (starr).

**Failsafe-Ecke:** `xtest.Init` + Event-Pumpe auf Root via
`XInputSelectInput` — MotionNotify-Events, die den Cursor in
`x <= 2 && y <= 2` bringen, setzen ein Cancel-Flag, das laufende
Maus-/Keyboard-Aktionen mit Status `interrupted` abbrechen. (Die Dok-Variante
"Ich poll XQueryPointer" ist die Rückfall-Linie, falls die Event-Pumpe auf
klapp zickt — im Fehlerprotokoll notieren, welcher Weg lebt.)

### Win32-Eingabe (eigener Schritt, nach X11)

- **Move:** `SetCursorPos(x, y)`.
- **Klick/Scroll:** `SendInput` mit `MOUSEINPUT`; Flags
  `LEFTDOWN 0x0002 / LEFTUP 0x0004 / RIGHTDOWN 0x0008 / RIGHTUP 0x0010 /
  MIDDLEDOWN 0x0020 / MIDDLEUP 0x0040 / WHEEL 0x0800`; absolute Koordinaten
  `MOUSEEVENTF_ABSOLUTE 0x8000 | MOUSEEVENTF_VIRTUALDESK 0x4000` mit
  `SM_CXSCREEN/SM_CYSCREEN`-Normierung (DPI-Hinweis aus dem Dok-Review:
  125/150 % zuerst auf wintest messen, nicht annehmen).
- **Struct-Falle:** `INPUT`-Union ist auf 64 Bit **40 Bytes**; das Dok-Struct
  braucht explizites `padding [8]byte` — sonst schneidet `SendInput` ab.
- **Keyboard (Text):** `KEYBDINPUT` mit `KEYEVENTF_UNICODE 0x0004` —
  Windows tippt UTF-16 direkt, keine Keysym-Tabelle nötig (besser als X11).
- **Keyboard (Hotkey):** VK-Codes (`VK_CONTROL 0x11, VK_SHIFT 0x10,
  VK_MENU 0x12, VK_LWIN 0x5B` + Buchstaben = ASCIIUpper) mit
  `KEYEVENTF_KEYUP 0x0002`.

### Konfiguration

- **`enable_gui`** (config, Default **aus**): ohne Flag verweigern alle drei
  `gui_*`-Capabilities beim Start der Registry einen lauten Fehler pro Job
  ("enable_gui ist aus" — Validate-Lehnung, nicht panischer Fehler), und der
  `/capabilities`-Endpoint meldet sie nicht an. Doku-Kopplung: TLS-empfohlen.
- **`gui_failsafe_corner`** (Default **an**): Eck-Überwachung abschaltbar
  (Headless-Testrechner ohne physische Maus).
- GUI-Mutex: alle `gui_*`-Handler serialisieren über ein globales
  `sync.Mutex` im caps-Paket — auch bei `max_concurrency > 1`.

## File-Structure

```
internal/gui/input.go          NEU  Aktions-/Button-Namen, Failsafe-Kante,
                                    Named-Keys-Tabellen (plattformunabhängig)
internal/gui/x11.go            ERW. xtest.Init, Move/Click/Scroll/Type/Hotkey,
                                    Keysym→Keycode-Tabelle, Failsafe-Event-Pumpe
internal/gui/windows.go        ERW. SetCursorPos/SendInput-Eingabe,
                                    KEYBDINPUT, Windows-Failsafe (GetCursorPos-Poll)
internal/gui/input_test.go     NEU  reine Logik: Button-Mapping, Failsafe-Kante,
                                    Keysym-Tabelle, Named-Keys
internal/caps/guimouse.go      NEU  Payload-Decoder (strikter), Validate, Handle
internal/caps/guimouse_test.go NEU
internal/caps/guikeyboard.go   NEU
internal/caps/guikeyboard_test.go NEU
internal/caps/gui_lock.go      NEU  globales gui-Mutex (sync.Mutex)
cmd/diener/main.go             ERW.  caps.GuiMouse(), caps.GuiKeyboard(),
                                    Version 0.0.9 → 0.0.10, enable_gui-Verdrahtung
internal/config/config.go      ERW. enable_gui, gui_failsafe_corner (mit Defaults)
docs/superpowers/plans/…       DIESER Plan
```

## Contract (Payloads)

`gui_mouse`:

| Feld | Typ | Pflicht | Bedeutung |
|---|---|---|---|
| `action` | string | ja | `move` \| `click` \| `double_click` \| `scroll` |
| `x`, `y` | int | ja | absolute Bildschirmkoordinaten (Monitor 0) |
| `button` | string | nein | `left` (Default) \| `right` \| `middle` |
| `scroll_delta` | int | nein | != 0 nur bei `scroll`; >0 hoch, <0 runter |

Validate-Lehnungen (laut, je eigener Satz):
- unbekanntes action,
- `scroll` mit `scroll_delta == 0`,
- action != `scroll` mit `scroll_delta != 0`,
- Koordinaten < 0 oder ≥ Screen-Kanten (Bound-Check wie Phase 1, aber erst
  im Handle — Validate kennt den Screen noch nicht; Grund im Commit),
- unbekanntes Feld (strikter Decoder).

`gui_keyboard`:

| Feld | Typ | Pflicht | Bedeutung |
|---|---|---|---|
| `action` | string | ja | `type` \| `hotkey` |
| `text` | string | ja bei type | zu tippender Text |
| `keys` | []string | ja bei hotkey | z. B. `["ctrl","s"]` |

Validate-Lehnungen: action type ohne `text` (oder leer), action hotkey ohne
`keys`, beide Felder gleichzeitig, leeres keys-Element, unbekanntes action,
unbekanntes Feld.

---

## Tasks

### Task 1 — `internal/gui`: gemeinsamer Eingabe-Vertrag + Logik-Tests

Reine Logik, kein X11/Win32, CPU-Gate-tauglich.

- [ ] 1.1 `input.go` anlegen: `ButtonCode(name string) (byte, error)`
  (left=1/middle=2/right=3), `FailsafeCorner(x, y int) bool`
  (`x <= 2 && y <= 2`), Named-Keys-Tabelle
  `namedKeys map[string]uint32` (Keysym-Nummern, X11) und
  `namedVK map[string]uint32` (VK-Codes, Win32) mit
  `lookupNamedKeys(name string) (uint32, bool)` / `lookupNamedVK(...)`.
- [ ] 1.2 `input_test.go`: alle Mapping-Fälle + unbekannte Namen (laut),
  Failsafe-Kante (2,2 = true; 3,2 = false), leeres keys-Element.
- [ ] 1.3 `go test ./internal/gui/` grün, beide Zielplattformen bauen
  (`GOOS=windows go vet`).
- [ ] 1.4 Commit: `feat(gui): Eingabe-Vertrag — Button-Codes, Failsafe-Kante, Named-Keys-Tabellen`

### Task 2 — `internal/gui`: X11-Eingabe (XTEST)

- [ ] 2.1 `x11.go`: `NewX11()` ruft nach dem Connect `xtest.Init(conn)` auf
  (Fehler: „XTEST-Extension nicht verfügbar" — lauter als Screenshot-Fehler).
- [ ] 2.2 Keysym→Keycode-Tabelle: `xproto.GetKeyboardMapping`-Reply einmalig
  parsen, `keysymToKeycode map[uint32]byte`; bei doppeltem Keysym der
  kleinere Keycode gewinnt (Doku im Commit).
- [ ] 2.3 `MouseMove(x, y int)`: FakeInput Type 6 (MotionNotify), RootX/RootY,
  `Time = xgb.CurrentTime`, Deviceid 0, `Check()` — Fehler inkl. Root-Koordinaten.
- [ ] 2.4 `MouseClick(x, y, button, double)`: Move + 1× oder 2× (Type 4,
  Detail=ButtonCode) + (Type 5); Doppelklick = zwei Press/Release-Paare
  **ohne** Sleep (XTEST-Paare sind diskret genug; wenn klapp Doppelklick als
  zwei Einzelklicks sieht, Doppelklick-Timing als nachträglicher Task).
- [ ] 2.5 `MouseScroll(x, y, delta)`: Move + |delta| × Button 4 (delta>0) /
  5 (delta<0) Press+Release.
- [ ] 2.6 `TypeText(text)`: pro Rune Keysym→Keycode; fehlt der Keycode →
  `fmt.Errorf("type: Rune %q (U+%04X) hat keinen Keycode auf dieser Tastatur", …)`.
- [ ] 2.7 `Hotkey(keys []string)`: Lookup in namedKeys, Reihenfolge
  Modifier-down → key-down → key-up → Modifier-up.
- [ ] 2.8 Failsafe: `XInputSelectInput(root, EventMask)` (StructureNotify
  reicht nicht — PointerMotionMask am Root), Event-Pumpe in einem Goroutine
  ab `Info()`-Aufruf, Cancel-Flag pro laufender Aktion; Abbruch → Fehler
  „interrupted: Failsafe-Ecke (x<=2, y<=2) erreicht".
- [ ] 2.9 `go test ./internal/gui/` + `go vet ./...` (linux), Windows-Build
  prüft nur, dass die gemeinsame Signatur hält.
- [ ] 2.10 Commit: `feat(gui): X11-Eingabe — XTEST-FakeInput Move/Click/Scroll/Type/Hotkey + Failsafe-Ecke`

### Task 3 — `internal/caps`: `gui_mouse`

- [ ] 3.1 `guimouse.go`: `guiMousePayload` (strikter Decoder wie
  `guiscreenshot.go`), `Validate` (alle Lehnungen aus dem Contract),
  `Handle`: Screen-Bound-Check via `driver.Info()`, globale gui-Mutex,
  Driver-Auswahl, Action-Switch, `Result` mit Detail-JSON
  (`{"action":…,"x":…,"y":…,"button":…}`).
- [ ] 3.2 `gui_lock.go`: `var guiMu sync.Mutex` + `lockGUI()/unlockGUI()`.
- [ ] 3.3 `guimouse_test.go`: Decoder (strikter, unbekannte Felder),
  Validate-Tabelle (je Lehnung ein Fall, positive Fälle).
- [ ] 3.4 `main.go`: `caps.GuiMouse()` registrieren (nach GuiScreenshot).
- [ ] 3.5 `go test ./internal/caps/ ./internal/gui/` grün, beide Ziel-
  plattformen bauen.
- [ ] 3.6 Commit: `feat(caps): gui_mouse — Payload/Validate/Handle + gui-Mutex`

### Task 4 — `internal/caps`: `gui_keyboard`

- [ ] 4.1 `guikeyboard.go`: Payload + strikter Decoder + Validate (type↔text,
  hotkey↔keys, beides/gar nie), Handle mit Mutex, Action-Switch
  (`TypeText` / `Hotkey`), Detail-JSON (`{"action":…,"chars":N}` bzw.
  `{"action":"hotkey","keys":[…]}`).
- [ ] 4.2 `guikeyboard_test.go`: Decoder + Validate-Tabelle.
- [ ] 4.3 `main.go`: `caps.GuiKeyboard()` registrieren, `Version = "0.0.10"`.
- [ ] 4.4 `go test ./...` (Worker-Flake `TestSelfRestartDrainVorExit`
  bekannt — isoliert gegenprüfen, sonst wie Phase 1 dokumentieren).
- [ ] 4.5 Commit: `feat(caps): gui_keyboard — type/hotkey + Version 0.0.10`

### Task 5 — Konfiguration: `enable_gui` + `gui_failsafe_corner`

- [ ] 5.1 `internal/config/config.go`: beide Felder, Defaults
  (`enable_gui=false`, `gui_failsafe_corner=true`), Config-Reload-Test.
- [ ] 5.2 `main.go`/caps-Verdrahtung: ohne `enable_gui` melden alle
  gui_*-Capabilities beim Validate „enable_gui ist aus — Config
  enable_gui=true setzen" (Registry-Registrierung bleibt, Validate lehnt ab;
  `/capabilities` markiert sie).
- [ ] 5.3 Test: Config ohne Felder = Defaults; `enable_gui=false` →
  Validate-Fehler; `true` → durch.
- [ ] 5.4 Commit: `feat(config): enable_gui + gui_failsafe_corner (Opt-In, Defaults)`

### Task 6 — X11-Livetest auf klapp (Auslieferung Phase 2a)

Voraussetzung: Freigabe-Turn des Nutzers (GPU-Regel gilt nicht — Diener-
Prozess, aber Rollout-Regel: `update_stage` ohne `verify_args`).

- [ ] 6.1 Linux-Build `CGO_ENABLED=0 GOOS=linux go build ./cmd/diener`,
  sha256, `diener-cli submit --host klapp --cap update_stage` (Binary per
  SSH-Pipe, chmod 0755, Staging `diener-gui-0.0.10`), `self_restart`,
  health → 0.0.10.
- [ ] 6.2 `enable_gui=true` in der klapp-Config (systemd --user Unit-Env
  oder config.json — wo die übrigen Felder liegen, dort).
- [ ] 6.3 Live-Test 1 — Move+Screenshot-Kontrolle: `gui_mouse
  {"action":"move","x":960,"y":540}` → `gui_screenshot` → Cursor mittig im
  Bild (vision).
- [ ] 6.4 Live-Test 2 — Klick: Move auf eine bekannte Ziel-Position
  (z. B. Dock-Icon) + `click` links → Screenshot zeigt Wirkung.
- [ ] 6.5 Live-Test 3 — Scroll: `{"action":"scroll","x":960,"y":540,"scroll_delta":-3}`
  → Screenshot vorher/nachher (Button 4/5-Bestätigung aus 2.5).
- [ ] 6.6 Live-Test 4 — Typen: Terminal öffnen (per gui_mouse), `type "echo halbe Welt"`
  → Screenshot.
- [ ] 6.7 Live-Test 5 — Hotkey: `["ctrl","s"]` in einem Editor → Screenshot.
- [ ] 6.8 Live-Test 6 — Failsafe: physische/`xdotool`-Maus in die Ecke
  (2,2) während eines Klicks → Job-Status `interrupted`.
- [ ] 6.9 Negativtests: `action` unbekannt → 400; `scroll` ohne delta →
  Validate; Bound (x=1920) → failed.
- [ ] 6.10 Belege in `handoff/agenten-diener-fehler.md` (Neuer Abschnitt
  „GUI-Maus/Tastatur-Rollout 30.12. (v0.0.10, klapp)") + Skill-Reference.
- [ ] 6.11 Commit: Doku + ggf. Fixups aus dem Livetest.

### Task 7 — Win32-Eingabe (Phase 2b, eigener Schritt)

- [ ] 7.1 `windows.go`: `SetCursorPos`-Proc + `MouseMove`.
- [ ] 7.2 `SendInput`-Eingabe: `INPUT`-Struct **mit** `padding [8]byte`
  (40 Bytes), Flags left/right/middle down/up + `WHEEL` für Scroll,
  absolute Normierung über `SM_CXSCREEN/SM_CYSCREEN`.
- [ ] 7.3 `TypeText`: `KEYBDINPUT` + `KEYEVENTF_UNICODE` pro UTF-16-Einheit.
- [ ] 7.4 `Hotkey`: VK-Tabelle + KEYEVENTF_KEYUP-Reihenfolge wie Task 2.7.
- [ ] 7.5 Failsafe Windows: `GetCursorPos`-Poll im Handler (kein Event-Pumpe
  wie X11 — Dok-Kritikpunkt 7 gilt nur für X11; auf Windows läuft der Poll
  vor und während der Aktion).
- [ ] 7.6 `go vet`/Build GOOS=windows grün; Cross-Build nach
  `/work/bin/diener.exe`-Konvention (scripts/build_windows.sh, falls vorhanden).
- [ ] 7.7 Rollout wintest (`192.168.22.51`) + Livetest: Move/Klick/Scroll/
  Type/Hotkey; **Session-0-Lage zuerst klären** (`sc qc`/`query session` —
  wenn LocalSystem: Screenshot UND Eingabe laufen auf dem Session-0-Desktop;
  Eingabe dann auf den sichtbaren Desktop via `WTSQueryUserToken`-Lane oder
  Diener-Neustart in der User-Sitzung — Befund ins Fehlerprotokoll).
- [ ] 7.8 DPI-Stichprobe: 125/150 % Skala auf wintest — absolute
  Koordinaten normiert, kein Skalierungs-Drift.
- [ ] 7.9 Commit: `feat(gui): Win32-Eingabe — SendInput Move/Click/Scroll + KEYBDINPUT Type/Hotkey`

---

## Reihenfolge & Gates

1. Tasks 1–5 = CPU-only im Container (Plan-Vertrag: Gate A bei jeder
   Änderung).
2. Task 6 = klapp-Livetest nach Auslieferung — **Nutzer fährt die GPU-/
   Realtests** (Regel 9/9b, Strata-Update-Rolle 29.12.: Hermes liefert aus:
   Gates, Marker-Scan, Push, Tag; klapp-Abnahme beim Nutzer). Ausnahme
   möglich: Diener-Rollout ist kein GPU-Test — wenn der Nutzer im
   Freigabe-Turn „du testest auf klapp" sagt, fährt Hermes Task 6.
3. Task 7 = Windows, sobald X11 auf klapp steht.

## Out of Scope (bewusst, YAGNI)

- `gui_window` (list/focus/close) — Folge-Kandidat, eigener Plan.
- Multi-Monitor (`monitor` > 0) — wie Phase 1: Monitor 0.
- Clipboard-Weg für exotische Schriftzeichen (X11-Selection-Owner).
- Doppelklick-Timing-Tuning (erst wenn klapp es verlangt).
- `enable_gui`-TLS-Kopplung als Code-Zwang (nur Doku-Empfehlung).

## Offene Fragen (BeAntworten in Tasks, nicht hier)

1. Scroll-Button 4/5 auf klapp bestätigen (Task 6.5).
2. Failsafe via Event-Pumpe vs. Poll auf klapp (Task 2.8 / Rückfall-Linie).
3. Windows-Session-0-Lage (Task 7.7).