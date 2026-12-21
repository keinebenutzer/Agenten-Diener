// Package mcp stellt einen minimalen MCP-Server (Model Context Protocol,
// JSON-RPC 2.0 über Zeilen auf stdin/stdout) bereit, der die diener-cli
// dünn als Werkzeuge exponiert. Es gibt KEINE eigene Logik: jeder
// tools/call wird in CLI-Argumente übersetzt und durch die bestehende
// CLI geführt — identisches Verhalten, identische Fehler.
package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"agenten-diener/internal/cli"
)

// DefaultRun verdrahtet die echte CLI: identische Argumente, identische
// Fehler, identische Exit-Codes — der MCP-Server hat keine Zweitlogik.
func DefaultRun() RunFunc {
	home, err := os.UserHomeDir()
	if err != nil {
		return func(_ []string, out io.Writer) int {
			fmt.Fprintln(out, "lauter Fehler: Home-Verzeichnis nicht bestimmbar:", err)
			return 2
		}
	}
	return func(args []string, out io.Writer) int {
		return cli.Run(args, out, out, home, time.Sleep)
	}
}

// RunFunc führt einen CLI-Aufruf aus und liefert (Exit-Code,
// stdout+stderr kombiniert). Die CLI ist die einzige Ausführungsstelle.
type RunFunc func(args []string, out io.Writer) int

// Server hält die vorgegebenen Rahmenargumente (Config, Agent), die vor
// jeden Unterbefehl gesetzt werden.
type Server struct {
	pre []string
	run RunFunc
}

// NewServer baut den Server; baseArgs sind z.B. ["--config", pfad,
// "--agent", "hermes"].
func NewServer(baseArgs []string, run RunFunc) *Server {
	return &Server{pre: append([]string{}, baseArgs...), run: run}
}

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var tools = []toolDef{
	{"submit", "Auftrag an einen Diener stellen. argv fuer exec; payload_json fuer andere Faehigkeiten. wait=true pollt bis terminal.", objSchema(map[string]any{
		"host": str("Diener-Host aus der Fleet-Config"), "cap": str("Faehigkeit, z.B. exec"),
		"argv":         map[string]any{"type": "array", "items": str(""), "description": "argv fuer exec"},
		"payload_json": str("vollstaendiger Payload als JSON-String"),
		"project":      str("Projektmarkierung"), "request_id": str("Idempotenz-Referenz"),
		"job_timeout": map[string]any{"type": "integer", "description": "payload.timeout_sec"},
		"wait":        map[string]any{"type": "boolean", "description": "bis terminal pollen"},
		"timeout":     map[string]any{"type": "integer", "description": "Warte-Deckel (nur mit wait)"},
	}, "host", "cap")},
	{"wait", "An einem laufenden Auftrag andocken und bis zum terminalen Zustand pollen.", objSchema(map[string]any{
		"host": str("Diener-Host"), "job_id": str("Job-ID"),
		"timeout": map[string]any{"type": "integer", "description": "Deckel in Sekunden (600)"},
	}, "host", "job_id")},
	{"status", "Rohes Job-JSON von einem Diener holen.", objSchema(map[string]any{
		"host": str("Diener-Host"), "job_id": str("Job-ID"),
	}, "host", "job_id")},
	{"cancel", "Auftrag abbrechen.", objSchema(map[string]any{
		"host": str("Diener-Host"), "job_id": str("Job-ID"),
	}, "host", "job_id")},
	{"jobs", "Auftraege eines Dieners auflisten (filterbar).", objSchema(map[string]any{
		"host": str("Diener-Host"), "status": str("Filter: queued|running|done|..."),
		"project": str("Filter: Projektmarkierung"), "limit": map[string]any{"type": "integer"},
		"after_seq": map[string]any{"type": "integer", "description": "nur Jobs mit seq > n"},
	}, "host")},
	{"caps", "Faehigkeiten eines Dieners auflisten.", objSchema(map[string]any{
		"host": str("Diener-Host"),
	}, "host")},
	{"fleet", "Health aller Diener in der Fleet-Config.", map[string]any{"type": "object", "properties": map[string]any{}}},
}

func str(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// Serve liest Zeilen-fuer-Zeilen JSON-RPC bis stdin endet. Antworten gehen
// als Einzelzeilen auf stdout.
func (s *Server) Serve(stdin io.Reader, stdout io.Writer) {
	in := bufio.NewScanner(stdin)
	in.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	out := json.NewEncoder(stdout)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			respondError(out, nil, -32700, "kein gueltiges JSON-RPC: "+err.Error())
			continue
		}
		s.dispatch(out, msg)
	}
}

func (s *Server) dispatch(out *json.Encoder, msg rpcMsg) {
	switch msg.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(msg.Params, &p)
		ver := p.ProtocolVersion
		if ver == "" {
			ver = "2024-11-05"
		}
		respondResult(out, msg.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "agenten-diener", "version": "0.1.0"},
		})
	case "notifications/initialized", "notifications/cancelled":
		// Notifications bekommen keine Antwort.
	case "ping":
		respondResult(out, msg.ID, map[string]any{})
	case "tools/list":
		respondResult(out, msg.ID, map[string]any{"tools": tools})
	case "tools/call":
		s.call(out, msg)
	default:
		if len(msg.ID) == 0 {
			return // unbekannte Notification: kommentarlos schlucken
		}
		respondError(out, msg.ID, -32601, fmt.Sprintf("unbekannte Methode %q", msg.Method))
	}
}

func (s *Server) call(out *json.Encoder, msg rpcMsg) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		respondError(out, msg.ID, -32602, "params kaputt: "+err.Error())
		return
	}
	args, err := buildArgs(p.Name, p.Arguments)
	if err != nil {
		// Aufruffehler sind ein Werkzeug-Ergebnis mit isError — der
		// Client soll die laute Meldung sehen, keinen Protokollfehler.
		respondResult(out, msg.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": "lauter Fehler: " + err.Error()}},
			"isError": true,
		})
		return
	}
	var buf strings.Builder
	code := s.run(append(append([]string{}, s.pre...), args...), &buf)
	respondResult(out, msg.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": buf.String()}},
		"isError": code != 0,
	})
}

// buildArgs uebersetzt Werkzeug-Argumente in CLI-Argumente. Pflichtfelder
// fehlen => lauter Fehler; unbekannte Felder werden nicht still ignoriert.
func buildArgs(name string, a map[string]any) ([]string, error) {
	if a == nil {
		a = map[string]any{}
	}
	s := func(k string) string {
		v, _ := a[k].(string)
		return v
	}
	i := func(k string) (int, bool) {
		v, ok := a[k].(float64)
		return int(v), ok
	}
	switch name {
	case "submit":
		if s("host") == "" || s("cap") == "" {
			return nil, fmt.Errorf("submit verlangt host und cap")
		}
		args := []string{"submit", "--host", s("host"), "--cap", s("cap")}
		if argv, ok := a["argv"].([]any); ok {
			raw, err := json.Marshal(argv)
			if err != nil {
				return nil, fmt.Errorf("argv nicht serialisierbar: %w", err)
			}
			args = append(args, "--argv", string(raw))
		}
		if pj := s("payload_json"); pj != "" {
			args = append(args, "--payload-json", pj)
		}
		if pr := s("project"); pr != "" {
			args = append(args, "--project", pr)
		}
		if rid := s("request_id"); rid != "" {
			args = append(args, "--request-id", rid)
		}
		if v, ok := i("job_timeout"); ok {
			args = append(args, "--job-timeout", fmt.Sprint(v))
		}
		if w, _ := a["wait"].(bool); w {
			args = append(args, "--wait")
			if v, ok := i("timeout"); ok {
				args = append(args, "--timeout", fmt.Sprint(v))
			}
		}
		return args, nil
	case "wait":
		if s("host") == "" || s("job_id") == "" {
			return nil, fmt.Errorf("wait verlangt host und job_id")
		}
		args := []string{"wait", "--host", s("host"), s("job_id")}
		if v, ok := i("timeout"); ok {
			args = append(args, "--timeout", fmt.Sprint(v))
		}
		return args, nil
	case "status", "cancel":
		if s("host") == "" || s("job_id") == "" {
			return nil, fmt.Errorf("%s verlangt host und job_id", name)
		}
		return []string{name, "--host", s("host"), s("job_id")}, nil
	case "jobs":
		if s("host") == "" {
			return nil, fmt.Errorf("jobs verlangt host")
		}
		args := []string{"jobs", "--host", s("host")}
		if v := s("status"); v != "" {
			args = append(args, "--status", v)
		}
		if v := s("project"); v != "" {
			args = append(args, "--project", v)
		}
		if v, ok := i("limit"); ok {
			args = append(args, "--limit", fmt.Sprint(v))
		}
		if v, ok := i("after_seq"); ok {
			args = append(args, "--after-seq", fmt.Sprint(v))
		}
		return args, nil
	case "caps":
		if s("host") == "" {
			return nil, fmt.Errorf("caps verlangt host")
		}
		return []string{"caps", "--host", s("host")}, nil
	case "fleet":
		return []string{"fleet"}, nil
	default:
		return nil, fmt.Errorf("unbekanntes Werkzeug %q", name)
	}
}

func respondResult(out *json.Encoder, id json.RawMessage, result any) {
	if len(id) == 0 {
		return
	}
	out.Encode(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result})
}

func respondError(out *json.Encoder, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	out.Encode(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id),
		"error": map[string]any{"code": code, "message": message}})
}
