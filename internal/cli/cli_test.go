// Package cli ist die Logik hinter cmd/diener-cli — dem Agenten-Werkzeug
// fuer die Fleet-Bedienung des Agenten-Dieners. Thin main: cmd/diener-cli
// ruft nur cli.Run auf.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// env baut eine Testumgebung: temp config + token, httptest-Server.
type env struct {
	t        *testing.T
	dir      string
	cfgPath  string
	tokenDir string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{
		t:        t,
		dir:      dir,
		cfgPath:  filepath.Join(dir, "diener-cli.json"),
		tokenDir: filepath.Join(dir, "token"),
	}
	if err := os.MkdirAll(e.tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) writeConfig(hosts map[string]string) {
	e.t.Helper()
	cfg := map[string]any{"hosts": hosts, "agent": "hermes", "token_dir": e.tokenDir}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(e.cfgPath, b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) writeToken(agent, token string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.tokenDir, agent), []byte(token+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// run fuehrt cli.Run mit schneller Sleep aus (kein Warten in Tests).
func (e *env) run(args ...string) (int, string, string) {
	e.t.Helper()
	var out, errOut strings.Builder
	code := Run(args, &out, &errOut, e.dir, func(time.Duration) {})
	return code, out.String(), errOut.String()
}

// newServer baut einen httptest-Diener mit gesetzten Handlern.
func newServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s.URL
}

func TestSubmitHappyPrintsJobID(t *testing.T) {
	e := newEnv(t)
	var gotToken, gotBody string
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/jobs" || r.Method != http.MethodPost {
			t.Errorf("unerwartet: %s %s", r.Method, r.URL.Path)
		}
		gotToken = r.Header.Get("X-Diener-Token")
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		raw, _ := json.Marshal(b)
		gotBody = string(raw)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"job_id":"JOB1"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "  geheim  ")

	code, out, errOut := e.run("submit", "--host", "h1", "--cap", "echo",
		"--argv", `["make","-j4"]`, "--config", e.cfgPath)

	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	if gotToken != "geheim" {
		t.Errorf("Token-Header = %q (Whitespace nicht entfernt)", gotToken)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(gotBody), &body); err != nil {
		t.Fatalf("Body kein JSON: %s", gotBody)
	}
	if body["capability"] != "echo" {
		t.Errorf("capability = %v", body["capability"])
	}
	argv, ok := body["payload"].(map[string]any)["argv"].([]any)
	if !ok || len(argv) != 2 || argv[0] != "make" || argv[1] != "-j4" {
		t.Errorf("payload.argv falsch: %v", body["payload"])
	}
	reqID, _ := body["request_id"].(string)
	if len(reqID) != 26 {
		t.Errorf("request_id kein ULID (26 Zeichen): %q", reqID)
	}
	if out != `{"job_id":"JOB1"}`+"\n" {
		t.Errorf("stdout = %q", out)
	}
}

func TestSubmitPayloadJSONVerbatim(t *testing.T) {
	e := newEnv(t)
	var gotBody string
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		raw, _ := json.Marshal(b)
		gotBody = string(raw)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"job_id":"JOB2"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "echo",
		"--payload-json", `{"custom":{"a":1}}`, "--job-timeout", "30",
		"--request-id", "RID1", "--project", "projX", "--config", e.cfgPath)

	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	var body map[string]any
	json.Unmarshal([]byte(gotBody), &body)
	if body["request_id"] != "RID1" || body["client_ref"] != "projX" {
		t.Errorf("request_id/client_ref: %v", body)
	}
	payload := body["payload"].(map[string]any)
	if fmt.Sprint(payload["custom"]) != "map[a:1]" {
		t.Errorf("payload verbatim: %v", payload)
	}
	if payload["timeout_sec"].(float64) != 30 {
		t.Errorf("payload.timeout_sec: %v", payload["timeout_sec"])
	}
}

func TestSubmitWaitReachesDone(t *testing.T) {
	e := newEnv(t)
	var polls int64
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/jobs":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"job_id":"JOB3"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/jobs/JOB3":
			n := atomic.AddInt64(&polls, 1)
			if n <= 2 {
				fmt.Fprint(w, `{"job_id":"JOB3","state":"running"}`)
			} else {
				fmt.Fprint(w, `{"job_id":"JOB3","state":"done","result":{"exit_code":0,"stdout_tail":"hi"}}`)
			}
		default:
			t.Errorf("unerwartet: %s %s", r.Method, r.URL.Path)
		}
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("submit", "--host", "h1", "--cap", "echo",
		"--argv", `["true"]`, "--wait", "--config", e.cfgPath)

	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, `"state":"done"`) || !strings.Contains(out, "stdout_tail") {
		t.Errorf("stdout ohne done/stdout_tail: %q", out)
	}
}

func TestSubmitWaitFailedExit1(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"job_id":"J4"}`)
			return
		}
		fmt.Fprint(w, `{"job_id":"J4","state":"failed","result_error":"boese"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, _ := e.run("submit", "--host", "h1", "--cap", "x",
		"--argv", `["false"]`, "--wait", "--config", e.cfgPath)

	if code != 1 {
		t.Errorf("exit = %d, will 1", code)
	}
	if !strings.Contains(out, `"failed"`) {
		t.Errorf("stdout: %q", out)
	}
}

func TestWaitTimeoutNotTerminalExit2(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"job_id":"J5"}`)
			return
		}
		fmt.Fprint(w, `{"job_id":"J5","state":"running"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "x",
		"--argv", `["sleep"]`, "--wait", "--timeout", "10", "--config", e.cfgPath)

	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, "nicht terminal") || !strings.Contains(errOut, "J5") {
		t.Errorf("stderr nennt nicht Job und Grund: %q", errOut)
	}
}

func TestCancel(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/jobs/J6/cancel" || r.Method != http.MethodPost {
			t.Errorf("unerwartet: %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"cleanup":"stopped"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("cancel", "--host", "h1", "J6", "--config", e.cfgPath)
	if code != 0 || errOut != "" || !strings.Contains(out, "stopped") {
		t.Fatalf("cancel: exit=%d out=%q err=%q", code, out, errOut)
	}
}

func TestJobsFiltersAsQueryParams(t *testing.T) {
	e := newEnv(t)
	var query string
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		fmt.Fprint(w, `[{"job_id":"J7","state":"queued"}]`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("jobs", "--host", "h1", "--status", "queued",
		"--limit", "5", "--after-seq", "12", "--config", e.cfgPath)
	if code != 0 || errOut != "" {
		t.Fatalf("jobs: exit=%d err=%q", code, errOut)
	}
	for _, want := range []string{"status=queued", "limit=5", "after_seq=12"} {
		if !strings.Contains(query, want) {
			t.Errorf("Query %q enthaelt %q nicht", query, want)
		}
	}
	if !strings.Contains(out, "J7") {
		t.Errorf("stdout: %q", out)
	}
}

func TestCaps(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/capabilities" {
			t.Errorf("Pfad %s", r.URL.Path)
		}
		fmt.Fprint(w, `[{"name":"echo","schema":{}}]`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("caps", "--host", "h1", "--config", e.cfgPath)
	if code != 0 || errOut != "" || !strings.Contains(out, "echo") {
		t.Fatalf("caps: exit=%d out=%q err=%q", code, out, errOut)
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"job_id":"J8","state":"queued"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("status", "--host", "h1", "J8", "--config", e.cfgPath)
	if code != 0 || errOut != "" || !strings.Contains(out, "queued") {
		t.Fatalf("status: exit=%d out=%q err=%q", code, out, errOut)
	}
}

func TestFleetTwoServersOneDead(t *testing.T) {
	e := newEnv(t)
	u1 := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok","version":"v1"}`)
	})
	u2 := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok","version":"v2"}`)
	})
	e.writeConfig(map[string]string{"a": u1, "b": u2, "tot": "http://127.0.0.1:1"})

	code, out, errOut := e.run("fleet", "--config", e.cfgPath)

	if code != 0 {
		t.Errorf("fleet exit = %d, will 0", code)
	}
	if errOut != "" {
		t.Errorf("fleet stderr soll leer sein: %q", errOut)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("3 Zeilen will, got %d: %q", len(lines), out)
	}
	if !strings.Contains(lines[2], "tot") || !strings.Contains(lines[2], "FEHLER") {
		t.Errorf("tote Zeile: %q", lines[2])
	}
}

func TestUnknownHostLoudWithKnownList(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(map[string]string{"rechner-a": "http://x", "rechner-b": "http://y"})

	code, _, errOut := e.run("status", "--host", "rechner-i", "J9", "--config", e.cfgPath)

	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, "rechner-i") || !strings.Contains(errOut, "rechner-a") || !strings.Contains(errOut, "rechner-b") {
		t.Errorf("stderr fehlt unbekannter Host oder Liste: %q", errOut)
	}
}

func TestMissingTokenFileLoudWithPath(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {})
	e.writeConfig(map[string]string{"h1": url})

	code, _, errOut := e.run("status", "--host", "h1", "J", "--agent", "aider",
		"--config", e.cfgPath)

	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, filepath.Join(e.tokenDir, "aider")) {
		t.Errorf("stderr nennt Pfad nicht: %q", errOut)
	}
}

func TestBadConfigJSONExit2(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.cfgPath, []byte("{kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := e.run("status", "--host", "h", "J", "--config", e.cfgPath)
	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, e.cfgPath) {
		t.Errorf("stderr: %q", errOut)
	}
}

func TestMissingConfigLoudWithExample(t *testing.T) {
	e := newEnv(t)
	code, _, errOut := e.run("status", "--host", "h", "J", "--config", e.cfgPath)
	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, `"hosts"`) || !strings.Contains(errOut, `"agent"`) {
		t.Errorf("stderr zeigt kein Beispiel-JSON: %q", errOut)
	}
}

func TestArgvMustBeStringArray(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(map[string]string{"h1": "http://127.0.0.1:1"})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "x",
		"--argv", `["a",2]`, "--config", e.cfgPath)

	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, "argv") {
		t.Errorf("stderr: %q", errOut)
	}
}

func TestSubmitTransportErrorExit2(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(map[string]string{"h1": "http://127.0.0.1:1"})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "x",
		"--argv", `["a"]`, "--config", e.cfgPath)

	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if errOut == "" {
		t.Error("lauter Fehler fehlt")
	}
}

func TestHTTPErrorStatusLoud(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":"Konflikt: request_id existiert mit anderem Payload"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "x",
		"--argv", `["a"]`, "--config", e.cfgPath)

	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if !strings.Contains(errOut, "Konflikt") {
		t.Errorf("stderr enthaelt Server-Fehler nicht: %q", errOut)
	}
}

func TestNoSubcommandUsageExit2(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(map[string]string{"h1": "http://127.0.0.1:1"})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("--agent", "x")
	if code != 2 {
		t.Errorf("exit = %d, will 2 (Usage-Fehler statt Panic)", code)
	}
	if !strings.Contains(errOut, "Unterbefehle") {
		t.Errorf("stderr ohne Usage: %q", errOut)
	}
}

func TestSubmitProjectSendsOriginAndClientRef(t *testing.T) {
	e := newEnv(t)
	var gotBody string
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		raw, _ := json.Marshal(b)
		gotBody = string(raw)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"job_id":"JP"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "echo",
		"--argv", `["true"]`, "--project", "X", "--config", e.cfgPath)
	if code != 0 || errOut != "" {
		t.Fatalf("submit: exit=%d err=%q", code, errOut)
	}
	if !strings.Contains(gotBody, `"client_ref":"X"`) {
		t.Errorf("client_ref fehlt: %s", gotBody)
	}
	if !strings.Contains(gotBody, `"origin":{"project":"X"}`) {
		t.Errorf("origin.project fehlt: %s", gotBody)
	}
}

func TestJobsProjectQueryParam(t *testing.T) {
	e := newEnv(t)
	var query string
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		fmt.Fprint(w, `[]`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("jobs", "--host", "h1", "--project", "X", "--config", e.cfgPath)
	if code != 0 || errOut != "" {
		t.Fatalf("jobs: exit=%d err=%q", code, errOut)
	}
	if !strings.Contains(query, "project=X") {
		t.Errorf("Query %q enthaelt project=X nicht", query)
	}
}

// TestProjectRoundTripAgainstServerFilter beweist den Rund-Trip: der
// Testserver filtert wie der Store (LIKE auf origin_json) und liefert
// fuer --project X ein nicht-leeres Ergebnis.
func TestProjectRoundTripAgainstServerFilter(t *testing.T) {
	e := newEnv(t)
	var stored []string
	var mu sync.Mutex
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			var b struct {
				Origin json.RawMessage `json:"origin"`
			}
			body, _ := io.ReadAll(r.Body)
			json.Unmarshal(body, &b)
			stored = append(stored, string(b.Origin))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"job_id":"JRT"}`)
		case http.MethodGet:
			project := r.URL.Query().Get("project")
			var hits []string
			for _, o := range stored {
				if strings.Contains(o, `"project":"`+project+`"`) {
					hits = append(hits, o)
				}
			}
			w.WriteHeader(http.StatusOK)
			if len(hits) == 0 {
				fmt.Fprint(w, `[]`)
				return
			}
			// Treffer zeigen: nicht-leeres Ergebnis ist die Behauptung.
			fmt.Fprint(w, `[{"origin_json":"`+strings.ReplaceAll(hits[0], `"`, `\"`)+`"}]`)
		}
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, _, errOut := e.run("submit", "--host", "h1", "--cap", "echo",
		"--argv", `["true"]`, "--project", "X", "--config", e.cfgPath)
	if code != 0 || errOut != "" {
		t.Fatalf("submit: exit=%d err=%q", code, errOut)
	}
	code, out, errOut := e.run("jobs", "--host", "h1", "--project", "X", "--config", e.cfgPath)
	if code != 0 || errOut != "" {
		t.Fatalf("jobs: exit=%d err=%q", code, errOut)
	}
	if strings.Contains(out, "[]") || !strings.Contains(out, `\"project\":\"X\"`) {
		t.Errorf("Rund-Trip leer oder ohne project: %q", out)
	}
}

func TestExitCodeMappingTable(t *testing.T) {
	cases := map[string]int{
		"done":        0,
		"failed":      1,
		"timeout":     1,
		"cancelled":   1,
		"interrupted": 1,
		"running":     -1, // nicht terminal
		"queued":      -1,
	}
	for state, want := range cases {
		if got := ExitCodeForState(state); got != want {
			t.Errorf("ExitCodeForState(%q) = %d, will %d", state, got, want)
		}
	}
}

func TestTildeExpansionInTokenDir(t *testing.T) {
	// Config mit ~ im token_dir: Expansion via paths (home = temp).
	home := t.TempDir()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "cfg.json")
	tokDir := filepath.Join(home, "tk")
	if err := os.MkdirAll(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokDir, "hermes"), []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"job_id":"J10"}`)
	})
	b, _ := json.Marshal(map[string]any{
		"hosts": map[string]string{"h1": url}, "agent": "hermes",
		"token_dir": "~/tk",
	})
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	code := Run([]string{"status", "--host", "h1", "J10", "--config", cfgPath},
		&out, &errOut, home, func(time.Duration) {})
	if code != 0 || !strings.Contains(out.String(), "J10") {
		t.Fatalf("exit=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}
