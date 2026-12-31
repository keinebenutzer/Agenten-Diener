package caps

import (
	"encoding/json"
	"strings"
	"testing"
)

// guiGateAn schaltet das enable_gui-Opt-In-Gate fuer die Dauer eines
// Tests an (Test-Spiegel der Package-Var, Muster gateGetenv).
func guiGateAn(t *testing.T) {
	t.Helper()
	alt := guiEnabledValue
	SetGUIEnabled(true)
	t.Cleanup(func() { SetGUIEnabled(alt) })
}

func TestGuiMousePayloadDecoder(t *testing.T) {
	// Positiver Fall: alle Felder.
	p, err := parseGuiMousePayload(json.RawMessage(`{"action":"move","x":100,"y":200,"button":"right"}`))
	if err != nil {
		t.Fatalf("gueltiger Payload abgelehnt: %v", err)
	}
	if p.Action != "move" || p.X != 100 || p.Y != 200 || p.Button != "right" {
		t.Errorf("Decode falsche Werte: %+v", p)
	}

	// STRIKT: unbekanntes Feld ist ein lauter Fehler (Hausregel).
	_, err = parseGuiMousePayload(json.RawMessage(`{"action":"move","x":0,"y":0,"monitor":1}`))
	if err == nil {
		t.Error("unbekanntes Feld 'monitor' muss der Decode ablehnen")
	}

	// Unbekanntes action: Decode passt, Validate lehnt ab.
	p, err = parseGuiMousePayload(json.RawMessage(`{"action":"wackel","x":0,"y":0}`))
	if err != nil {
		t.Fatalf("Decodelehne: %v", err)
	}
	if err := validateGuiMouse(p); err == nil {
		t.Error("action 'wackel' muss Validate ablehnen")
	}
}

func TestGuiMouseValidateTabelle(t *testing.T) {
	guiGateAn(t)
	faelle := []struct {
		name    string
		payload string
		wantErr string // Teilstring der Fehlermeldung; "" = darf durchgehen
	}{
		{"move durch", `{"action":"move","x":10,"y":20}`, ""},
		{"click links durch", `{"action":"click","x":0,"y":0,"button":"left"}`, ""},
		{"click middle durch", `{"action":"click","x":5,"y":5,"button":"middle"}`, ""},
		{"click rechts durch", `{"action":"click","x":5,"y":5,"button":"right"}`, ""},
		{"double_click durch", `{"action":"double_click","x":1,"y":1}`, ""},
		{"scroll hoch durch", `{"action":"scroll","x":1,"y":1,"scroll_delta":3}`, ""},
		{"scroll runter durch", `{"action":"scroll","x":1,"y":1,"scroll_delta":-3}`, ""},
		{"unbekanntes action", `{"action":"wackel","x":0,"y":0}`, "action"},
		{"leeres action", `{"action":"","x":0,"y":0}`, "action"},
		{"scroll ohne delta", `{"action":"scroll","x":0,"y":0}`, "scroll_delta"},
		{"move mit delta", `{"action":"move","x":0,"y":0,"scroll_delta":2}`, "scroll"},
		{"negative x", `{"action":"move","x":-1,"y":0}`, "x/y"},
		{"negative y", `{"action":"move","x":0,"y":-5}`, "x/y"},
		{"unbekannter button", `{"action":"click","x":0,"y":0,"button":"daumen"}`, "button"},
		{"unbekanntes feld", `{"action":"move","x":0,"y":0,"monitor":1}`, "payload ungueltig"},
	}
	for _, f := range faelle {
		t.Run(f.name, func(t *testing.T) {
			p, err := parseGuiMousePayload(json.RawMessage(f.payload))
			if err != nil {
				// Decode-Fehler zaehlt nur, wenn Validate nicht
				// gebraucht wird (unbekanntes Feld).
				if !strings.Contains(f.wantErr, "payload ungueltig") {
					t.Fatalf("Decode: %v", err)
				}
				if !strings.Contains(err.Error(), "payload ungueltig") {
					t.Errorf("Decode-Fehler = %v", err)
				}
				return
			}
			err = validateGuiMouse(p)
			if f.wantErr == "" {
				if err != nil {
					t.Errorf("muss durchgehen, bekam: %v", err)
				}
				return
			}
			if err == nil {
				t.Errorf("muss %q ablehnen, ging durch", f.wantErr)
				return
			}
			if !strings.Contains(err.Error(), f.wantErr) {
				t.Errorf("Fehler = %q, enthaelt %q nicht", err.Error(), f.wantErr)
			}
		})
	}
}

// TestGuiGateOptIn prueft das enable_gui-Opt-In-Gate (Task 5): ohne
// Flag lehnt JEDES gui_*-Cap beim Validate ab, mit Flag geht es durch.
func TestGuiGateOptIn(t *testing.T) {
	// Gate AUS (Default): gui_mouse lehnt laut ab.
	alt := guiEnabledValue
	SetGUIEnabled(false)
	t.Cleanup(func() { SetGUIEnabled(alt) })
	err := GuiMouse().Validate(json.RawMessage(`{"action":"move","x":0,"y":0}`))
	if err == nil {
		t.Fatal("gui_mouse mit Gate aus muss laut ablehnen")
	}
	if !strings.Contains(err.Error(), "enable_gui ist aus") {
		t.Errorf("Fehler = %q, enthaelt 'enable_gui ist aus' nicht", err.Error())
	}
	// Auch gui_keyboard und gui_screenshot lehnen ab.
	if err := GuiKeyboard().Validate(json.RawMessage(`{"action":"type","text":"x"}`)); err == nil {
		t.Error("gui_keyboard mit Gate aus muss laut ablehnen")
	}
	if err := GuiScreenshot().Validate(json.RawMessage(`{}`)); err == nil {
		t.Error("gui_screenshot mit Gate aus muss laut ablehnen")
	}
	// Gate AN: gui_mouse geht durch.
	SetGUIEnabled(true)
	if err := GuiMouse().Validate(json.RawMessage(`{"action":"move","x":0,"y":0}`)); err != nil {
		t.Errorf("gui_mouse mit Gate an muss durchgehen: %v", err)
	}
}
