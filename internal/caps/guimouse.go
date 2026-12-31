package caps

import (
	"encoding/json"
	"fmt"
	"strings"

	"agenten-diener/internal/gui"
	"agenten-diener/internal/registry"
)

// guiMousePayload ist der Payload von gui_mouse. Dekodierung ist STRIKT
// (Hausregel aus fileops/guiscreenshot): unbekannte Felder sind ein
// lauter Fehler.
type guiMousePayload struct {
	Action      string `json:"action"`
	X           int    `json:"x"`
	Y           int    `json:"y"`
	Button      string `json:"button,omitempty"`
	ScrollDelta int    `json:"scroll_delta,omitempty"`
}

func parseGuiMousePayload(raw json.RawMessage) (guiMousePayload, error) {
	var p guiMousePayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// validateGuiMouse prueft alle Lehnungen, die OHNE den Screen auskommen:
// action, button, scroll_delta-Kopplung, negative Koordinaten. Der
// Bound-Check gegen die echten Screen-Kanten lebt im Handle (Validate
// kennt den Screen noch nicht — Grund steht im Commit).
func validateGuiMouse(p guiMousePayload) error {
	if err := guiGateChecked(); err != nil {
		return err
	}
	switch p.Action {
	case "move", "click", "double_click", "scroll":
	default:
		return fmt.Errorf("action = %q — move, click, double_click oder scroll erwartet", p.Action)
	}
	if p.Action == "scroll" && p.ScrollDelta == 0 {
		return fmt.Errorf("scroll_delta = 0 — bei scroll muss delta != 0 sein (>0 hoch, <0 runter)")
	}
	if p.Action != "scroll" && p.ScrollDelta != 0 {
		return fmt.Errorf("scroll_delta = %d — != 0 nur bei action scroll erlaubt", p.ScrollDelta)
	}
	if p.X < 0 || p.Y < 0 {
		return fmt.Errorf("x/y = (%d, %d) — negativ gibt es nicht (Monitor 0, absolute Bildschirmkoordinaten)", p.X, p.Y)
	}
	if p.Button != "" {
		if _, err := gui.ButtonCode(p.Button); err != nil {
			return fmt.Errorf("button = %q — %w", p.Button, err)
		}
	}
	return nil
}

// GuiMouse liefert die Faehigkeit "gui_mouse": Mauszeiger bewegen,
// klicken (links/rechts/mitten), Doppelklick, scrollen — X11 XTEST bzw.
// Win32 SendInput, Monitor 0.
func GuiMouse() *registry.Capability {
	return &registry.Capability{
		Name: "gui_mouse",
		SchemaJSON: `{"type":"object","name":"gui_mouse","description":"Mauszeiger bewegen, klicken, Doppelklick, scrollen (Monitor 0, absolute Koordinaten).","fields":{"action":"move | click | double_click | scroll","x":"absolute x-Koordinate (>= 0)","y":"absolute y-Koordinate (>= 0)","button":"optional; left (Default) | right | middle","scroll_delta":"optional; != 0 nur bei scroll; >0 hoch, <0 runter"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parseGuiMousePayload(raw)
			if err != nil {
				return err
			}
			return validateGuiMouse(p)
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseGuiMousePayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateGuiMouse(p); err != nil {
				return nil, err
			}
			if p.Button == "" {
				p.Button = "left"
			}

			drv, err := gui.New()
			if err != nil {
				return nil, fmt.Errorf("gui_mouse: Treiber nicht verbunden: %w", err)
			}
			defer drv.Close()

			// Failsafe-Ecke: wenn der Treiber sie kann (beide koennen
			// es), wird der Wächter vor der Aktion scharf geschaltet —
			// es sei denn, gui_failsafe_corner ist bewusst aus.
			if fs, ok := drv.(interface {
				EnableFailsafe() error
				SetFailsafeDisabled(bool)
			}); ok {
				fs.SetFailsafeDisabled(guiFailsafeDisabled())
				if !guiFailsafeDisabled() {
					if err := fs.EnableFailsafe(); err != nil {
						return nil, fmt.Errorf("gui_mouse: Failsafe-Ecke: %w", err)
					}
				}
			}

			lockGUI()
			defer unlockGUI()

			// Bound-Check gegen die ECHTEN Screen-Kanten (der Grund,
			// warum das nicht in Validate steht).
			info := drv.Info()
			if p.X >= info.Width || p.Y >= info.Height {
				return nil, fmt.Errorf("gui_mouse: Koordinate (%d, %d) liegt ausserhalb des Screens %dx%d", p.X, p.Y, info.Width, info.Height)
			}

			var actionErr error
			switch p.Action {
			case "move":
				actionErr = drv.MouseMove(p.X, p.Y)
			case "click":
				actionErr = drv.MouseClick(p.X, p.Y, p.Button, false)
			case "double_click":
				actionErr = drv.MouseClick(p.X, p.Y, p.Button, true)
			case "scroll":
				actionErr = drv.MouseScroll(p.X, p.Y, p.ScrollDelta)
			}
			if actionErr != nil {
				return nil, fmt.Errorf("gui_mouse: %w", actionErr)
			}

			detail, err := json.Marshal(map[string]any{
				"action": p.Action,
				"x":      p.X,
				"y":      p.Y,
				"button": p.Button,
			})
			if err != nil {
				return nil, fmt.Errorf("gui_mouse: Detail-JSON: %w", err)
			}
			return &registry.Result{
				ExitCode: 0,
				Detail:   string(detail),
			}, nil
		},
	}
}