package cli

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWaitCommandHappyAfterTwoRunningPolls(t *testing.T) {
	e := newEnv(t)
	var polls int64
	const done = `{"job_id":"JW1","state":"done","result":{"exit_code":0,"stdout_tail":"fertig"}}`
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/jobs/JW1" {
			t.Errorf("unerwartet: %s %s", r.Method, r.URL.Path)
		}
		if atomic.AddInt64(&polls, 1) <= 2 {
			fmt.Fprint(w, `{"job_id":"JW1","state":"running"}`)
			return
		}
		fmt.Fprint(w, done)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("wait", "--host", "h1", "JW1", "--config", e.cfgPath)
	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	if got := atomic.LoadInt64(&polls); got != 3 {
		t.Errorf("Polls = %d, will 3", got)
	}
	if out != done+"\n" {
		t.Errorf("stdout = %q, will komplettes done-JSON", out)
	}
}

func TestWaitCommandFailedExit1(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"job_id":"JW2","state":"failed","result_error":"boese"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("wait", "--host", "h1", "JW2", "--config", e.cfgPath)
	if code != 1 {
		t.Errorf("exit = %d, will 1", code)
	}
	if !strings.Contains(out, `"state":"failed"`) || !strings.Contains(out, "boese") {
		t.Errorf("stdout enthaelt nicht das failed-JSON: %q", out)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, will leer", errOut)
	}
}

func TestWaitCommandTimeoutExit2(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"job_id":"JW3","state":"running"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("wait", "--host", "h1", "JW3", "--timeout", "1", "--config", e.cfgPath)
	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if out != "" {
		t.Errorf("stdout = %q, will leer", out)
	}
	for _, want := range []string{"nicht terminal nach 1 s — Job laeuft weiter", "JW3", "running", url} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr fehlt %q: %q", want, errOut)
		}
	}
}

func TestWaitCommandUnknownJob404Exit2(t *testing.T) {
	e := newEnv(t)
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"unbekannte Job-ID"}`)
	})
	e.writeConfig(map[string]string{"h1": url})
	e.writeToken("hermes", "t")

	code, out, errOut := e.run("wait", "--host", "h1", "JW4", "--config", e.cfgPath)
	if code != 2 {
		t.Errorf("exit = %d, will 2", code)
	}
	if out != "" {
		t.Errorf("stdout = %q, will leer", out)
	}
	for _, want := range []string{"404", "JW4", "unbekannte Job-ID", url} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr fehlt %q: %q", want, errOut)
		}
	}
}

func TestSubmitWaitOutputContractUnchanged(t *testing.T) {
	e := newEnv(t)
	var polls int64
	url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/jobs":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"job_id":"JREG"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/jobs/JREG":
			if atomic.AddInt64(&polls, 1) == 1 {
				fmt.Fprint(w, `{"job_id":"JREG","state":"running"}`)
				return
			}
			fmt.Fprint(w, `{"job_id":"JREG","state":"done","result":{"stdout_tail":"ok"}}`)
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
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 || lines[0] != `{"job_id":"JREG"}` || !strings.Contains(lines[1], `"state":"done"`) {
		t.Errorf("submit --wait Ausgabe veraendert: %q", out)
	}
}
