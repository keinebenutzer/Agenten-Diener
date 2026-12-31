package caps

import (
	"encoding/json"
	"fmt"
	"strings"

	"agenten-diener/internal/gui"
	"agenten-diener/internal/registry"
)

// guiKeyboardPayload ist der Payload von gui_keyboard. Dekodierung ist
// STRIKT (Hausregel aus fileops/guiscreenshot): unbekannte Felder sind
// ein lauter Fehler.
type guiKeyboardPayload struct {
	Action string   `json:"action"`
	Text   string   `json:"text,omitempty"`
	Keys   []string `json:"keys,omitempty"`
}

func parseGuiKeyboardPayload(raw json.RawMessage) (guiKeyboardPayload, error) {
	var p guiKeyboardPayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// validateGuiKeyboard prueft alle Contract-Lehnungen: type braucht text,
// hotkey braucht keys, nie beides gleichzeitig, leere keys-Elemente und
// unbekannte actions sind laut.
func validateGuiKeyboard(p guiKeyboardPayload) error {
	if err := guiGateChecked(); err != nil {
		return err
	}
	switch p.Action {
	case "type", "hotkey":
	default:
		return fmt.Errorf("action = %q — type oder hotkey erwartet", p.Action)
	}
	switch p.Action {
	case "type":
		if p.Text == "" {
			return fmt.Errorf("action type ohne text — was soll getippt werden?")
		}
		if len(p.Keys) > 0 {
			return fmt.Errorf("text und keys gleichzeitig — type braucht text, hotkey braucht keys, nie beides")
		}
	case "hotkey":
		if len(p.Keys) == 0 {
			return fmt.Errorf("action hotkey ohne keys — z. B. [\"ctrl\",\"s\"]")
		}
		if p.Text != "" {
			return fmt.Errorf("text und keys gleichzeitig — type braucht text, hotkey braucht keys, nie beides")
		}
		for i, k := range p.Keys {
			if k == "" {
				return fmt.Errorf("keys[%d] ist leer — leeres keys-Element", i)
			}
		}
	}
	return nil
}

// GuiKeyboard liefert die Faehigkeit "gui_keyboard": Text tippen
// (action type) und Tastenkombinationen (action hotkey, z. B.
// ["ctrl","s"]).
func GuiKeyboard() *registry.Capability {
	return &registry.Capability{
		Name: "gui_keyboard",
		SchemaJSON: `{"type":"object","name":"gui_keyboard","description":"Text tippen (action type) oder Tastenkombination druecken (action hotkey).","fields":{"action":"type | hotkey","text":"bei type Pflicht; zu tippender Text","keys":"bei hotkey Pflicht; z. B. [\"ctrl\",\"s\"]"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parseGuiKeyboardPayload(raw)
			if err != nil {
				return err
			}
			return validateGuiKeyboard(p)
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseGuiKeyboardPayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateGuiKeyboard(p); err != nil {
				return nil, err
			}

			drv, err := gui.New()
			if err != nil {
				return nil, fmt.Errorf("gui_keyboard: Treiber nicht verbunden: %w", err)
			}
			defer drv.Close()

			// Failsafe-Ecke: wenn der Treiber sie kann, scharf
			// schalten (Typen in die Ecke ist der Klassiker) —
			// es sei denn, gui_failsafe_corner ist bewusst aus.
			if fs, ok := drv.(interface {
				EnableFailsafe() error
				SetFailsafeDisabled(bool)
			}); ok {
				fs.SetFailsafeDisabled(guiFailsafeDisabled())
				if !guiFailsafeDisabled() {
					if err := fs.EnableFailsafe(); err != nil {
						return nil, fmt.Errorf("gui_keyboard: Failsafe-Ecke: %w", err)
					}
				}
			}

			lockGUI()
			defer unlockGUI()

			var actionErr error
			switch p.Action {
			case "type":
				actionErr = drv.TypeText(p.Text)
			case "hotkey":
				actionErr = drv.Hotkey(p.Keys)
			}
			if actionErr != nil {
				return nil, fmt.Errorf("gui_keyboard: %w", actionErr)
			}

			var detail map[string]any
			if p.Action == "type" {
				detail = map[string]any{"action": "type", "chars": len([]rune(p.Text))}
			} else {
				detail = map[string]any{"action": "hotkey", "keys": p.Keys}
			}
			detailJSON, err := json.Marshal(detail)
			if err != nil {
				return nil, fmt.Errorf("gui_keyboard: Detail-JSON: %w", err)
			}
			return &registry.Result{
				ExitCode: 0,
				Detail:   string(detailJSON),
			}, nil
		},
	}
}