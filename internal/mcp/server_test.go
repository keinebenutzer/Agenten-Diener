package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRun zeichnet die Argumente auf und liefert festen Text.
func fakeRun(t *testing.T, got *[]string, text string, code int) RunFunc {
	return func(args []string, out io.Writer) int {
		*got = append(*got, strings.Join(args, " "))
		fmt.Fprint(out, text)
		return code
	}
}

// roundtrip schickt Zeilen durch den Server und liefert die Antworten.
func roundtrip(s *Server, lines ...string) []map[string]any {
	var in bytes.Buffer
	for _, l := range lines {
		in.WriteString(l + "\n")
	}
	var out bytes.Buffer
	s.Serve(&in, &out)
	var msgs []map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	for {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			break
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func TestInitializeEcho(t *testing.T) {
	var got []string
	s := NewServer([]string{"--config", "/c.json", "--agent", "hermes"}, fakeRun(t, &got, "", 0))
	msgs := roundtrip(s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(msgs) != 2 {
		t.Fatalf("2 Antworten erwartet (Notification keine), got %d: %v", len(msgs), msgs)
	}
	res := msgs[0]["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion nicht zurueckgegeben: %v", res["protocolVersion"])
	}
	if info := res["serverInfo"].(map[string]any); info["name"] != "agenten-diener" {
		t.Errorf("serverInfo: %v", info)
	}
	if msgs[1]["result"] == nil {
		t.Errorf("ping ohne result: %v", msgs[1])
	}
}

func TestToolsList(t *testing.T) {
	var got []string
	s := NewServer(nil, fakeRun(t, &got, "", 0))
	msgs := roundtrip(s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := msgs[0]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 7 {
		t.Fatalf("7 Werkzeuge erwartet, got %d", len(tools))
	}
	names := map[string]bool{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		names[tool["name"].(string)] = true
		if tool["inputSchema"] == nil {
			t.Errorf("Werkzeug %v ohne inputSchema", tool["name"])
		}
	}
	for _, want := range []string{"submit", "wait", "status", "cancel", "jobs", "caps", "fleet"} {
		if !names[want] {
			t.Errorf("Werkzeug %s fehlt", want)
		}
	}
}

func TestCallUebersetztUndRaehmt(t *testing.T) {
	var got []string
	s := NewServer([]string{"--config", "/c.json", "--agent", "hermes"},
		fakeRun(t, &got, `{"state":"done"}`, 0))
	msgs := roundtrip(s, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"submit","arguments":{"host":"rechner-b","cap":"exec","argv":["/bin/echo","hi"],"wait":true,"timeout":30,"project":"p1"}}}`)
	if len(got) != 1 {
		t.Fatalf("1 CLI-Aufruf erwartet: %v", got)
	}
	want := "--config /c.json --agent hermes submit --host rechner-b --cap exec --argv [\"/bin/echo\",\"hi\"] --project p1 --wait --timeout 30"
	if got[0] != want {
		t.Errorf("Argumentuebersetzung:\n got %q\nwant %q", got[0], want)
	}
	res := msgs[0]["result"].(map[string]any)
	if res["isError"] == true {
		t.Errorf("Exit 0 => isError nicht gesetzt erwartet: %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if text != `{"state":"done"}` {
		t.Errorf("text: %q", text)
	}
}

func TestCallExitNichtNullIstIsError(t *testing.T) {
	var got []string
	s := NewServer(nil, fakeRun(t, &got, "lauter Fehler: Timeout", 2))
	msgs := roundtrip(s, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"fleet"}}`)
	res := msgs[0]["result"].(map[string]any)
	if res["isError"] != true {
		t.Errorf("Exit 2 => isError=true erwartet: %v", res)
	}
}

func TestCallFehlendesPflichtfeldLaut(t *testing.T) {
	var got []string
	s := NewServer(nil, fakeRun(t, &got, "", 0))
	msgs := roundtrip(s, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"submit","arguments":{"host":"rechner-b"}}}`)
	if len(got) != 0 {
		t.Fatalf("bei Pflichtfeld-Fehler darf NICHTS ausgefuehrt werden: %v", got)
	}
	res := msgs[0]["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("isError erwartet: %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "host und cap") {
		t.Errorf("Meldung unklar: %q", text)
	}
}

func TestUnbekanntesWerkzeugUndMethode(t *testing.T) {
	var got []string
	s := NewServer(nil, fakeRun(t, &got, "", 0))
	msgs := roundtrip(s,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"zerstoer","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"diener/durchfuehren"}`,
		`kein json`)
	if len(msgs) != 3 {
		t.Fatalf("3 Antworten erwartet: %v", msgs)
	}
	res := msgs[0]["result"].(map[string]any)
	if res["isError"] != true {
		t.Errorf("unbekanntes Werkzeug => isError: %v", res)
	}
	if e := msgs[1]["error"].(map[string]any); e["code"].(float64) != -32601 {
		t.Errorf("Methode-Fehlercode: %v", e)
	}
	if e := msgs[2]["error"].(map[string]any); e["code"].(float64) != -32700 {
		t.Errorf("Parse-Fehlercode: %v", e)
	}
}

// End-to-End: echtes httptest-Gegenteil + echte CLI (kein Fake).
func TestEndToEndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/jobs/01JOB" || r.Method != http.MethodGet {
			http.Error(w, "unerwartet: "+r.URL.Path, 404)
			return
		}
		io.WriteString(w, `{"job_id":"01JOB","state":"done"}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`{"hosts":{"test":%q},"token_dir":%q}`, srv.URL, dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hermes"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer([]string{"--config", cfg, "--agent", "hermes"}, func(args []string, out io.Writer) int {
		return runCLI(args, out)
	})
	msgs := roundtrip(s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"status","arguments":{"host":"test","job_id":"01JOB"}}}`)
	res := msgs[0]["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("E2E fehlgeschlagen: %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"state":"done"`) {
		t.Errorf("Job-JSON fehlt: %q", text)
	}
}

// runCLI ist der echte Draht zur CLI (DefaultRun) — der End-to-End-Test
// fuehrt dieselbe Code-Strecke wie der Main.
func runCLI(args []string, out io.Writer) int {
	return DefaultRun()(args, out)
}
