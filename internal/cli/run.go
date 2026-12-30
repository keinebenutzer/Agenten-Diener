// run.go: Unterbefehls-Logik von diener-cli. Run ist die einzige
// Einstiegs-Funktion; cmd/diener-cli/main.go ruft nur sie auf.
package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"agenten-diener/internal/ulid"
)

// usage ist der usage-Text (laut bei Usage-Fehlern).
const usage = `diener-cli — Agenten-Werkzeug fuer die Fleet-Bedienung des Agenten-Dieners

Verbindung: Fleet-Config ~/.diener-cli.json (--config ueberschreibt):
  {"hosts":{"rechner-a":"http://rechner-a:8471"},"agent":"hermes","token_dir":"~/.agenten-diener-token/"}
Token: Datei token_dir/<agent>, gesendet als X-Diener-Token.

Unterbefehle (gemeinsam: --config P, --agent A):
  submit --host H --cap C (--argv '["make","-j4"]' | --payload-json '{...}')
         [--request-id R] [--project P] [--wait] [--timeout S (600)]
         [--job-timeout S]   — --argv landet als payload.argv (JSON-Array
         aus Strings, verbatim); --payload-json ersetzt den Payload ganz;
         --job-timeout setzt payload.timeout_sec; --project wird als
         client_ref gesendet UND als origin.project — rund-trip-faehig:
         'jobs --project' filtert darauf. Ohne --wait: rohe Antwort
         (job_id). Mit
         --wait: pollt 1s/2s/4s dann alle 4s bis terminal (done/failed/
         timeout/cancelled/interrupted) oder --timeout; gibt das komplette
         Job-JSON (inkl. result mit stdout_tail) aus.
  wait   --host H JOBID [--timeout S (600)] — auf terminalen Job-Zustand pollen
  status --host H JOBID  — rohes Job-JSON
  cancel --host H JOBID
  jobs   --host H [--status s] [--project P] [--limit n] [--after-seq n]
  caps   --host H        — GET /api/v1/capabilities
  fleet                   — GET /health je Host, eine Zeile pro Host
  get    --host H --path P [--out F ('-' = stdout)]
         — Datei holen (GET /api/v1/file, Deckel 64 MiB); sha256-
         Verifikation gegen den X-Sha256-Header des Dieners; bei
         Abweichung Exit 1 und die Temp-Datei wird verworfen.
  put    --host H --path P --in F [--mkdir]
         — Datei schreiben (POST /api/v1/file, atomar Temp+Rename);
         sha256 geht als Erwartung mit, der Diener prueft VOR dem
         Schreiben (Abweichung = 409).

Exit-Codes: done→0; failed/timeout/cancelled/interrupted→1;
Transport/Config/Usage→2. fleet bleibt bei 0, tote Hosts stehen als
FEHLER-Zeilen auf stdout.
`

// Sleep ist die Wartefunktion des Wait-Polls (Tests ersetzen sie).
type sleepFunc func(time.Duration)

// defaultSleep ist die reale Wartefunktion.
func defaultSleep(d time.Duration) { time.Sleep(d) }

// waitPollDelays sind die Poll-Intervalle: 1s, 2s, 4s, dann staendig 4s.
var waitPollDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// Run fuehrt diener-cli aus: args ohne Programmnamen, stdout/stderr wie
// vom Aufrufer gegeben, home fuer Tilde-Expansion, sleep fuer Tests.
// Rueckgabe ist der Exit-Code (0/1/2).
func Run(args []string, stdout, stderr io.Writer, home string, sleep sleepFunc) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitInfra
	}
	cfgPath := defaultConfigPath
	agentOverride := ""
	// --config und --agent schon vor dem Unterbefehl akzeptieren: sie
	// gelten global, auch wenn sie am Ende stehen, und werden aus dem
	// restlichen Argumentstrom entfernt.
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintln(stderr, "lauter Fehler: --config verlangt einen Pfad")
				return exitInfra
			}
			cfgPath = args[i+1]
			i++
		case "--agent":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintln(stderr, "lauter Fehler: --agent verlangt einen Namen")
				return exitInfra
			}
			agentOverride = args[i+1]
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	// Ohne Unterbefehl (z.B. nur --agent) ist das ein Usage-Fehler, kein
	// Panic: laut Usage auf stderr, Exit 2.
	if len(rest) == 0 {
		fmt.Fprint(stderr, usage)
		return exitInfra
	}
	cmd, cmdArgs := rest[0], rest[1:]

	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, usage)
		return exitOK
	}
	cfg, err := LoadConfig(cfgPath, home)
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	agent := cfg.Agent
	if agentOverride != "" {
		agent = agentOverride
	}

	switch cmd {
	case "submit":
		return runSubmit(cfg, agent, cmdArgs, stdout, stderr, sleep)
	case "wait":
		return runWait(cfg, agent, cmdArgs, stdout, stderr, sleep)
	case "status":
		return runSimple(cfg, agent, "status", "GET", "/api/v1/jobs/", cmdArgs, stdout, stderr, true, "")
	case "cancel":
		return runSimple(cfg, agent, "cancel", "POST", "/api/v1/jobs/", cmdArgs, stdout, stderr, true, "/cancel")
	case "jobs":
		return runJobs(cfg, agent, cmdArgs, stdout, stderr)
	case "caps":
		return runSimple(cfg, agent, "caps", "GET", "/api/v1/capabilities", cmdArgs, stdout, stderr, false, "")
	case "fleet":
		return runFleet(cfg, stdout, stderr)
	case "get":
		return runFileGet(cfg, agent, cmdArgs, stdout, stderr)
	case "put":
		return runFilePut(cfg, agent, cmdArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "lauter Fehler: unbekannter Unterbefehl %q — bekannt: submit, wait, status, cancel, jobs, caps, fleet, get, put\n%s", cmd, usage)
		return exitInfra
	}
}

// resolve liest Host-URL und Token laut oder bricht mit Exit 2 ab.
func resolve(cfg Config, agent, host string, stderr io.Writer) (base, token string, ok bool) {
	var err error
	if base, err = cfg.ResolveHost(host); err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return "", "", false
	}
	if token, err = cfg.ReadToken(agent); err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return "", "", false
	}
	return base, token, true
}

// runSubmit verarbeitet `submit`.
func runSubmit(cfg Config, agent string, args []string, stdout, stderr io.Writer, sleep sleepFunc) int {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Diener-Host aus der Fleet-Config")
	capName := fs.String("cap", "", "Faehigkeit (capability)")
	argvJSON := fs.String("argv", "", "Payload argv als JSON-Array aus Strings, z.B. '[\"make\",\"-j4\"]'")
	payloadJSON := fs.String("payload-json", "", "kompletter Payload als JSON-String (statt --argv)")
	requestID := fs.String("request-id", "", "Idempotenz-Referenz (Default: neue ULID)")
	project := fs.String("project", "", "Projektmarkierung: client_ref UND origin.project (Abfragefilter)")
	wait := fs.Bool("wait", false, "auf terminalen Zustand pollen")
	timeout := fs.Int("timeout", 600, "Warte-Deckel in Sekunden (nur mit --wait)")
	jobTimeout := fs.Int("job-timeout", 0, "payload.timeout_sec in Sekunden")
	if err := fs.Parse(args); err != nil {
		return exitInfra
	}
	if *host == "" || *capName == "" {
		fmt.Fprint(stderr, "lauter Fehler: submit verlangt --host und --cap\n"+usage)
		return exitInfra
	}
	base, token, ok := resolve(cfg, agent, *host, stderr)
	if !ok {
		return exitInfra
	}

	payload, err := buildPayload(*argvJSON, *payloadJSON, *jobTimeout)
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	reqID := *requestID
	if reqID == "" {
		reqID = ulid.New()
	}
	// --project rund-trip-faehig: client_ref alleine reicht nicht, der
	// store-Filter matcht auf origin_json ("project":"..."). Deshalb
	// zusaetzlich origin.project mitschicken.
	var origin json.RawMessage
	if *project != "" {
		o, oerr := json.Marshal(map[string]string{"project": *project})
		if oerr != nil {
			fmt.Fprintln(stderr, "lauter Fehler: origin nicht baubar:", oerr)
			return exitInfra
		}
		origin = o
	}
	body, err := json.Marshal(request{
		Capability: *capName,
		RequestID:  reqID,
		ClientRef:  *project,
		Origin:     origin,
		Payload:    payload,
	})
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler: Request-Body nicht baubar:", err)
		return exitInfra
	}

	status, respBody, err := cfg.do(http.MethodPost, base+"/api/v1/jobs", token, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	if status < 200 || status >= 300 {
		fmt.Fprintln(stderr, "lauter Fehler:", loudHTTPError(http.MethodPost, base+"/api/v1/jobs", status, respBody))
		return exitInfra
	}
	fmt.Fprintln(stdout, strings.TrimRight(respBody, "\n"))
	if !*wait {
		return exitOK
	}

	var submitResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal([]byte(respBody), &submitResp); err != nil || submitResp.JobID == "" {
		fmt.Fprintf(stderr, "lauter Fehler: Antwort ohne job_id (%q): %v\n", respBody, err)
		return exitInfra
	}
	return waitJob(cfg, base, token, submitResp.JobID, *timeout, stdout, stderr, sleep)
}

// buildPayload baut den Payload: --argv verbatim als payload.argv,
// --payload-json komplett, --job-timeout ergänzt payload.timeout_sec.
func buildPayload(argvJSON, payloadJSON string, jobTimeout int) (json.RawMessage, error) {
	switch {
	case argvJSON != "" && payloadJSON != "":
		return nil, fmt.Errorf("--argv und --payload-json schliessen sich aus — eines von beiden")
	case argvJSON != "":
		var argv []string
		if err := json.Unmarshal([]byte(argvJSON), &argv); err != nil {
			return nil, fmt.Errorf("--argv %q ist kein JSON-Array aus Strings: %v", argvJSON, err)
		}
		payload := map[string]any{"argv": argv}
		if jobTimeout != 0 {
			payload["timeout_sec"] = jobTimeout
		}
		return json.Marshal(payload)
	case payloadJSON != "":
		if !json.Valid([]byte(payloadJSON)) {
			return nil, fmt.Errorf("--payload-json %q ist kein gueltiges JSON", payloadJSON)
		}
		if jobTimeout != 0 {
			var payload map[string]any
			if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
				return nil, fmt.Errorf("--payload-json: %v", err)
			}
			payload["timeout_sec"] = jobTimeout
			return json.Marshal(payload)
		}
		return json.RawMessage(payloadJSON), nil
	default:
		return nil, fmt.Errorf("submit verlangt --argv oder --payload-json — ohne Payload kein Job")
	}
}

// runWait verarbeitet `wait --host H JOBID [--timeout S]`. Die Flags werden
// auch nach der JOB-ID akzeptiert; das Polling bleibt im gemeinsamen waitJob.
func runWait(cfg Config, agent string, args []string, stdout, stderr io.Writer, sleep sleepFunc) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Diener-Host aus der Fleet-Config")
	timeout := fs.Int("timeout", 600, "Warte-Deckel in Sekunden")

	// flag.Parse stoppt sonst am ersten positional Argument. Deshalb werden
	// die bekannten Flags vorher gesammelt; die JOB-ID bleibt positional.
	var flagArgs, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--host" || arg == "--timeout":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "lauter Fehler: %s verlangt einen Wert\n%s", arg, usage)
				return exitInfra
			}
			flagArgs = append(flagArgs, arg, args[i+1])
			i++
		case strings.HasPrefix(arg, "--host=") || strings.HasPrefix(arg, "--timeout="):
			flagArgs = append(flagArgs, arg)
		case strings.HasPrefix(arg, "-"):
			flagArgs = append(flagArgs, arg)
		default:
			positional = append(positional, arg)
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return exitInfra
	}
	if *host == "" || len(positional) != 1 {
		fmt.Fprintf(stderr, "lauter Fehler: wait verlangt --host und genau eine JOB-ID, got %d (%v)\n%s", len(positional), positional, usage)
		return exitInfra
	}
	base, token, ok := resolve(cfg, agent, *host, stderr)
	if !ok {
		return exitInfra
	}
	return waitJob(cfg, base, token, positional[0], *timeout, stdout, stderr, sleep)
}

// waitJob pollt GET /jobs/{id}: 1s/2s/4s, dann staendig 4s, bis terminal
// oder der Deckel faellt. Nicht terminal nach Deckel: laut, Exit 2 — der
// Job laeuft auf dem Diener weiter.
func waitJob(cfg Config, base, token, jobID string, timeoutS int, stdout, stderr io.Writer, sleep sleepFunc) int {
	url := base + "/api/v1/jobs/" + url.PathEscape(jobID)
	// Logische Zeit statt Wanduhr: die Summe der Warte-Intervalle zaehlt
	// gegen den Deckel (mit injizierter Sleep ist das deterministisch).
	var elapsed time.Duration
	delays := append([]time.Duration{}, waitPollDelays...)
	for {
		status, body, err := cfg.do(http.MethodGet, url, token, nil)
		if err != nil {
			fmt.Fprintf(stderr, "lauter Fehler: Poll Host %s Job %s: %v\n", base, jobID, err)
			return exitInfra
		}
		if status < 200 || status >= 300 {
			fmt.Fprintf(stderr, "lauter Fehler: Poll Host %s Job %s: %v\n", base, jobID, loudHTTPError(http.MethodGet, url, status, body))
			return exitInfra
		}
		var job struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(body), &job); err != nil {
			fmt.Fprintf(stderr, "lauter Fehler: Poll Host %s Job %s (HTTP %d): Job-Antwort kein JSON: %v; Antwort %q\n", base, jobID, status, err, body)
			return exitInfra
		}
		if code := ExitCodeForState(job.State); code != notTerminal {
			fmt.Fprintln(stdout, strings.TrimRight(body, "\n"))
			return code
		}
		delay := 4 * time.Second
		if len(delays) > 0 {
			delay, delays = delays[0], delays[1:]
		}
		if elapsed+delay > time.Duration(timeoutS)*time.Second {
			fmt.Fprintf(stderr, "lauter Fehler: Host %s Job %s (HTTP %d, Zustand %q): nicht terminal nach %d s — Job laeuft weiter\n", base, jobID, status, job.State, timeoutS)
			return exitInfra
		}
		sleep(delay)
		elapsed += delay
	}
}

// runSimple verarbeitet status/cancel/caps: Positional-JobID wo noetig,
// rohe JSON-Antwort auf stdout.
func runSimple(cfg Config, agent, name, method, path string, args []string, stdout, stderr io.Writer, needsJobID bool, suffix string) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Diener-Host aus der Fleet-Config")
	if err := fs.Parse(args); err != nil {
		return exitInfra
	}
	jobID := ""
	if needsJobID {
		if fs.NArg() != 1 {
			fmt.Fprintf(stderr, "lauter Fehler: %s verlangt genau eine JOB-ID, got %d (%v)\n%s", name, fs.NArg(), fs.Args(), usage)
			return exitInfra
		}
		jobID = fs.Arg(0)
	}
	if *host == "" {
		fmt.Fprintf(stderr, "lauter Fehler: %s verlangt --host\n%s", name, usage)
		return exitInfra
	}
	base, token, ok := resolve(cfg, agent, *host, stderr)
	if !ok {
		return exitInfra
	}
	url := base + path
	if jobID != "" {
		url += url2Escape(jobID) + suffix
	}
	status, body, err := cfg.do(method, url, token, nil)
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	if status < 200 || status >= 300 {
		fmt.Fprintln(stderr, "lauter Fehler:", loudHTTPError(method, url, status, body))
		return exitInfra
	}
	fmt.Fprintln(stdout, strings.TrimRight(body, "\n"))
	return exitOK
}

// url2Escape maskiert eine Job-ID fuer den Pfad.
func url2Escape(s string) string { return url.PathEscape(s) }

// runJobs verarbeitet `jobs` mit Filtern als Query-Parameter.
func runJobs(cfg Config, agent string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("jobs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Diener-Host aus der Fleet-Config")
	statusFilter := fs.String("status", "", "nur Jobs in diesem Zustand")
	project := fs.String("project", "", "nur Jobs dieses Projekts (Filter auf origin.project)")
	limit := fs.Int("limit", 0, "maximale Anzahl Jobs")
	afterSeq := fs.Int64("after-seq", -1, "nur Jobs mit queue_seq groesser als diesem Wert")
	if err := fs.Parse(args); err != nil {
		return exitInfra
	}
	if *host == "" {
		fmt.Fprint(stderr, "lauter Fehler: jobs verlangt --host\n"+usage)
		return exitInfra
	}
	base, token, ok := resolve(cfg, agent, *host, stderr)
	if !ok {
		return exitInfra
	}
	q := url.Values{}
	if *statusFilter != "" {
		q.Set("status", *statusFilter)
	}
	if *project != "" {
		q.Set("project", *project)
	}
	if *limit > 0 {
		q.Set("limit", fmt.Sprint(*limit))
	}
	if *afterSeq >= 0 {
		q.Set("after_seq", fmt.Sprint(*afterSeq))
	}
	u := base + "/api/v1/jobs"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	status, body, err := cfg.do(http.MethodGet, u, token, nil)
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	if status < 200 || status >= 300 {
		fmt.Fprintln(stderr, "lauter Fehler:", loudHTTPError(http.MethodGet, u, status, body))
		return exitInfra
	}
	fmt.Fprintln(stdout, strings.TrimRight(body, "\n"))
	return exitOK
}

// runFleet fragt GET /health je Host ab, eine Zeile pro Host; tote Hosts
// erscheinen als FEHLER-Zeile, der Exit-Code bleibt 0.
func runFleet(cfg Config, stdout, stderr io.Writer) int {
	for _, name := range sortedHosts(cfg) {
		u := strings.TrimRight(cfg.Hosts[name], "/") + "/health"
		status, body, err := cfg.do(http.MethodGet, u, "", nil)
		switch {
		case err != nil:
			fmt.Fprintf(stdout, "%s: FEHLER — %v\n", name, err)
		case status < 200 || status >= 300:
			fmt.Fprintf(stdout, "%s: FEHLER — %s\n", name, loudHTTPError(http.MethodGet, u, status, body))
		default:
			var health struct {
				Status  string `json:"status"`
				Version string `json:"version"`
			}
			if err := json.Unmarshal([]byte(body), &health); err != nil {
				fmt.Fprintf(stdout, "%s: FEHLER — /health kein JSON: %v\n", name, err)
				continue
			}
			fmt.Fprintf(stdout, "%s: %s version=%s\n", name, health.Status, health.Version)
		}
	}
	_ = stderr
	return exitOK
}

// sortedHosts liefert die Hostnamen sortiert (deterministische Ausgabe).
func sortedHosts(cfg Config) []string {
	names := make([]string, 0, len(cfg.Hosts))
	for k := range cfg.Hosts {
		names = append(names, k)
	}
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

// Main ist der dünne Einstieg fuer cmd/diener-cli: Exit-Code direkt.
func Main() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "lauter Fehler: Home-Verzeichnis nicht bestimmbar:", err)
		return exitInfra
	}
	return Run(os.Args[1:], os.Stdout, os.Stderr, home, defaultSleep)
}
