// Package cli ist die Logik hinter cmd/diener-cli, dem Agenten-Werkzeug
// fuer die Fleet-Bedienung des Agenten-Dieners (Plan Task 16).
//
// Grundsaetze:
//   - Laute Fehler: jede Ablehnung nennt Grund und konkrete Werte (Pfade,
//     bekannte Hosts, Server-Fehlerkoerper) — stderr, nie still.
//   - Stdlib pur; Fleet-Config ~/.diener-cli.json, Token aus
//     token_dir/<agent>, Header X-Diener-Token.
//   - Exit-Codes: done→0; failed/timeout/cancelled/interrupted→1;
//     Transport/Config/Usage→2. `fleet` bleibt bei 0, auch wenn ein
//     Host tot ist (die Zeile nennt den Fehler).
package cli

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"agenten-diener/internal/paths"
)

// Config ist die Fleet-Konfiguration (~/.diener-cli.json).
type Config struct {
	Hosts    map[string]string `json:"hosts"`
	Agent    string            `json:"agent"`
	TokenDir string            `json:"token_dir"`
	// CaCert ist optional: Pfad zu einer CA-Datei (PEM), gegen die
	// https-Diener geprueft werden (Pin der eigenen tls-init-CA). Ohne
	// Feld nutzt der Client die System-Roots; ein CA-gepinnter Diener
	// scheitert dann laut am Transport — kein stilles Unsicher-Machen.
	CaCert string `json:"ca_cert,omitempty"`
}

// exampleConfig ist das Beispiel im Fehler bei fehlender Config-Datei.
const exampleConfig = `{"hosts":{"rechner-a":"http://rechner-a:8471"},"agent":"hermes","token_dir":"~/.agenten-diener-token/"}`

// defaultConfigPath ist der Fleet-Config-Pfad unter $HOME.
const defaultConfigPath = ".diener-cli.json"

// LoadConfig liest die Fleet-Konfiguration. Fehlt die Datei, ist der
// Fehler laut und zeigt das Beispiel-JSON; kaputtes JSON ebenso (Pfad
// plus Grund). Tilde im token_dir wird via paths.ExpandTilde aufgeloest.
func LoadConfig(path, home string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, fmt.Errorf("Fleet-Config %s fehlt — lege sie an, Beispiel: %s", path, exampleConfig)
		}
		return cfg, fmt.Errorf("Fleet-Config %s nicht lesbar: %v", path, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("Fleet-Config %s ist kein gueltiges Config-JSON: %v", path, err)
	}
	if cfg.TokenDir != "" {
		cfg.TokenDir = paths.ExpandTilde(cfg.TokenDir, home)
	}
	if cfg.CaCert != "" {
		cfg.CaCert = paths.ExpandTilde(cfg.CaCert, home)
	}
	if len(cfg.Hosts) == 0 {
		return cfg, fmt.Errorf("Fleet-Config %s enthaelt keine hosts — Beispiel: %s", path, exampleConfig)
	}
	return cfg, nil
}

// ResolveHost mappt einen Hostnamen auf seine Basis-URL; ein unbekannter
// Name ist ein lauter Fehler mit der Liste der bekannten Hosts.
func (c Config) ResolveHost(name string) (string, error) {
	url, ok := c.Hosts[name]
	if !ok {
		known := make([]string, 0, len(c.Hosts))
		for k := range c.Hosts {
			known = append(known, k)
		}
		return "", fmt.Errorf("Host %q ist in der Fleet-Config unbekannt — bekannt: %s",
			name, strings.Join(known, ", "))
	}
	return strings.TrimRight(url, "/"), nil
}

// TokenPath ist die Token-Datei token_dir/<agent>.
func (c Config) TokenPath(agent string) string {
	return c.TokenDir + "/" + agent
}

// ReadToken liest den Token aus token_dir/<agent> (Whitespace entfernt).
// Fehlt die Datei: lauter Fehler mit dem exakten Pfad.
func (c Config) ReadToken(agent string) (string, error) {
	path := c.TokenPath(agent)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("Token-Datei %s fehlt — Agent %q kann sich nicht ausweisen (chmod-600-Datei mit dem Token anlegen)", path, agent)
		}
		return "", fmt.Errorf("Token-Datei %s nicht lesbar: %v", path, err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("Token-Datei %s ist leer — ohne Token keine Authentifizierung", path)
	}
	return token, nil
}

// exitCodes sind die Vertrags-Exit-Codes fuer CLI-Kommandos.
const (
	exitOK      = 0
	exitJobBad  = 1  // failed/timeout/cancelled/interrupted
	exitInfra   = 2  // Transport/Config/Usage/Server-Fehler
	notTerminal = -1 // intern: Zustand ist noch nicht terminal
)

// terminalStates sind die Zustaende, bei denen --wait aufhoert zu pollen.
// "timeout" kommt aus der Spec der Job-Zustaende (Diener-Seite). done ist
// der einzige Erfolg.
var terminalStates = map[string]int{
	"done":        exitOK,
	"failed":      exitJobBad,
	"timeout":     exitJobBad,
	"cancelled":   exitJobBad,
	"interrupted": exitJobBad,
}

// ExitCodeForState mappt einen Job-Zustand auf den CLI-Exit-Code; nicht
// terminale Zustaende geben notTerminal (-1, intern).
func ExitCodeForState(state string) int {
	if code, ok := terminalStates[state]; ok {
		return code
	}
	return notTerminal
}

// request ist der Body von POST /api/v1/jobs (Felder wie api.postJobRequest).
type request struct {
	Capability string          `json:"capability"`
	RequestID  string          `json:"request_id"`
	ClientRef  string          `json:"client_ref,omitempty"`
	Origin     json.RawMessage `json:"origin,omitempty"`
	Payload    json.RawMessage `json:"payload"`
}

// httpClient baut den HTTP-Client fuer diese Fleet-Config: ohne ca_cert
// die System-Roots, mit ca_cert genau diese CA als Root. Fehlende oder
// unlesbare CA-Datei ist ein lauter Fehler — kein Rueckfall auf unsicher.
func (c Config) httpClient() (*http.Client, error) {
	if c.CaCert == "" {
		return http.DefaultClient, nil
	}
	pem, err := os.ReadFile(c.CaCert)
	if err != nil {
		return nil, fmt.Errorf("ca_cert %s nicht lesbar: %v", c.CaCert, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("ca_cert %s enthaelt kein gueltiges PEM-Zertifikat", c.CaCert)
	}
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}}, nil
}

// do fuehrt einen HTTP-Request gegen einen Diener aus (X-Diener-Token
// sofern token nicht leer) und liefert Statuscode plus Koerper.
func (c Config) do(method, url, token string, body io.Reader) (int, string, error) {
	client, err := c.httpClient()
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return 0, "", fmt.Errorf("Request %s %s unbaubar: %v", method, url, err)
	}
	if token != "" {
		req.Header.Set("X-Diener-Token", token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("Transport zu %s fehlgeschlagen: %v", url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, "", fmt.Errorf("Antwort von %s nicht lesbar: %v", url, err)
	}
	return resp.StatusCode, string(data), nil
}

// loudHTTPError formt einen Nicht-2xx-Server-Antwort-Koerper laut.
func loudHTTPError(method, url string, status int, body string) error {
	return fmt.Errorf("%s %s antwortete %d: %s", method, url, status, strings.TrimSpace(body))
}
