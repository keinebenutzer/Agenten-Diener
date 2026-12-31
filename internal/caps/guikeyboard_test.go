package caps

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGuiKeyboardPayloadDecoder(t *testing.T) {
	// Positiver Fall: hotkey.
	p, err := parseGuiKeyboardPayload(json.RawMessage(`{"action":"hotkey","keys":["ctrl","s"]}`))
	if err != nil {
		t.Fatalf("gueltiger Payload abgelehnt: %v", err)
	}
	if p.Action != "hotkey" || len(p.Keys) != 2 || p.Keys[0] != "ctrl" {
		t.Errorf("Decode falsche Werte: %+v", p)
	}

	// STRIKT: unbekanntes Feld ist ein lauter Fehler (Hausregel).
	_, err = parseGuiKeyboardPayload(json.RawMessage(`{"action":"type","text":"hi","delay":50}`))
	if err == nil {
		t.Error("unbekanntes Feld 'delay' muss der Decode ablehnen")
	}
}

func TestGuiKeyboardValidateTabelle(t *testing.T) {
	guiGateAn(t)
	faelle := []struct {
		name    string
		payload string
		wantErr string // Teilstring; "" = darf durchgehen
	}{
		{"type durch", `{"action":"type","text":"echo halbe Welt"}`, ""},
		{"hotkey durch", `{"action":"hotkey","keys":["ctrl","s"]}`, ""},
		{"hotkey ohne modifier durch", `{"action":"hotkey","keys":["f5"]}`, ""},
		{"unbekanntes action", `{"action":"klick","keys":["a"]}`, "action"},
		{"leeres action", `{"action":"","text":"x"}`, "action"},
		{"type ohne text", `{"action":"type"}`, "text"},
		{"type mit leerem text", `{"action":"type","text":""}`, "text"},
		{"type mit keys", `{"action":"type","text":"x","keys":["a"]}`, "gleichzeitig"},
		{"hotkey ohne keys", `{"action":"hotkey"}`, "keys"},
		{"hotkey mit text", `{"action":"hotkey","keys":["a"],"text":"x"}`, "gleichzeitig"},
		{"leeres keys-Element", `{"action":"hotkey","keys":["ctrl",""]}`, "leer"},
		{"unbekanntes feld", `{"action":"type","text":"x","charset":"utf8"}`, "payload ungueltig"},
	}
	for _, f := range faelle {
		t.Run(f.name, func(t *testing.T) {
			p, err := parseGuiKeyboardPayload(json.RawMessage(f.payload))
			if err != nil {
				if !strings.Contains(f.wantErr, "payload ungueltig") {
					t.Fatalf("Decode: %v", err)
				}
				return
			}
			err = validateGuiKeyboard(p)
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