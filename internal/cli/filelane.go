package cli

// Dateilane-Client (v0.0.8): `get` und `put` sprechen GET/POST
// /api/v1/file — rohe Bytes mit sha256-Beweis, Deckel 64 MiB. Der
// grosse Bruder von file_write/file_fetch (Base64, 10-MB-Deckel,
// Job-Weg): hier gibt es keinen Job, keine Queue, kein Journal —
// direkten Antwortweg in beide Richtungen.

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// runFileGet holt eine Datei: diener-cli get --host H --path P [--out F].
// --out '-' (Default) streamt nach stdout (Zusammenfassung auf stderr);
// sonst erst .diener-tmp, dann sha256-Verifikation gegen den
// X-Sha256-Header, dann Rename.
// Exit: 0 ok, 1 sha256-Abweichung, 2 Transport/Usage.
func runFileGet(cfg Config, agent string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Diener-Host aus der Fleet-Config")
	pathFlag := fs.String("path", "", "Dateipfad auf dem Diener (Tilde und allowed_roots wie bei file_write)")
	out := fs.String("out", "-", "Zieldatei, oder '-' fuer stdout")
	if err := fs.Parse(args); err != nil {
		return exitInfra
	}
	if *host == "" {
		fmt.Fprint(stderr, "lauter Fehler: get verlangt --host\n"+usage)
		return exitInfra
	}
	if *pathFlag == "" {
		fmt.Fprint(stderr, "lauter Fehler: get verlangt --path\n"+usage)
		return exitInfra
	}
	base, token, ok := resolve(cfg, agent, *host, stderr)
	if !ok {
		return exitInfra
	}

	client, err := cfg.httpClient()
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	u := base + "/api/v1/file?" + url.Values{"path": []string{*pathFlag}}.Encode()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler: Request unbaubar:", err)
		return exitInfra
	}
	req.Header.Set("X-Diener-Token", token)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "lauter Fehler: Transport zu %s fehlgeschlagen: %v\n", u, err)
		return exitInfra
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		peek, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		fmt.Fprintln(stderr, "lauter Fehler:",
			loudHTTPError(http.MethodGet, u, resp.StatusCode, string(peek)))
		return exitInfra
	}

	expected := strings.ToLower(resp.Header.Get("X-Sha256"))
	hasher := sha256.New()

	// Ziel vorbereiten: stdout-Stream oder Temp-Datei fuer atomares Rename.
	var (
		tmp    string
		f      *os.File
		writes io.Writer = io.MultiWriter(stdout, hasher)
	)
	if *out != "-" {
		tmp = *out + ".diener-tmp"
		f, err = os.Create(tmp)
		if err != nil {
			fmt.Fprintf(stderr, "lauter Fehler: Zieldatei %s nicht anlegbar: %v\n", tmp, err)
			return exitInfra
		}
		writes = io.MultiWriter(f, hasher)
	}

	n, copyErr := io.Copy(writes, resp.Body)
	if f != nil {
		_ = f.Close()
	}
	if copyErr != nil {
		fmt.Fprintf(stderr, "lauter Fehler: Body-Transfer unterbrochen nach %d Bytes: %v\n", n, copyErr)
		if tmp != "" {
			_ = os.Remove(tmp)
		}
		return exitInfra
	}
	got := hex.EncodeToString(hasher.Sum(nil))

	if expected != "" && expected != got {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
		fmt.Fprintf(stderr, "lauter Fehler: sha256-Abweichung bei %s — Diener meldete %s, empfangen %s (%d Bytes; Temp-Datei verworfen)\n",
			*pathFlag, expected, got, n)
		return 1
	}

	if tmp != "" {
		if err := os.Rename(tmp, *out); err != nil {
			_ = os.Remove(tmp)
			fmt.Fprintf(stderr, "lauter Fehler: Rename %s -> %s fehlgeschlagen: %v\n", tmp, *out, err)
			return exitInfra
		}
		fmt.Fprintf(stdout, "sha256 %s  %d Bytes  %s -> %s\n", got, n, *pathFlag, *out)
	} else {
		// stdout-Modus: stdout bleibt reiner Datenstrom, die Quittung
		// geht nach stderr.
		fmt.Fprintf(stderr, "sha256 %s  %d Bytes  %s\n", got, n, *pathFlag)
	}
	return exitOK
}

// runFilePut schreibt eine Datei: diener-cli put --host H --path P
// --in F [--mkdir]. sha256 wird als Erwartung mitgesendet — der Diener
// prueft sie VOR dem ersten Byte auf der Platte (Abweichung = 409).
// Exit: 0 ok, 2 Transport/Usage (409 zaehlt als Transportfehler).
func runFilePut(cfg Config, agent string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("put", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Diener-Host aus der Fleet-Config")
	pathFlag := fs.String("path", "", "Zielpfad auf dem Diener (Tilde und allowed_roots wie bei file_write)")
	in := fs.String("in", "", "Quelldatei im Agenten-Container")
	mkdir := fs.Bool("mkdir", false, "fehlende Elternverzeichnisse anlegen")
	if err := fs.Parse(args); err != nil {
		return exitInfra
	}
	if *host == "" {
		fmt.Fprint(stderr, "lauter Fehler: put verlangt --host\n"+usage)
		return exitInfra
	}
	if *pathFlag == "" {
		fmt.Fprint(stderr, "lauter Fehler: put verlangt --path\n"+usage)
		return exitInfra
	}
	if *in == "" {
		fmt.Fprint(stderr, "lauter Fehler: put verlangt --in\n"+usage)
		return exitInfra
	}
	base, token, ok := resolve(cfg, agent, *host, stderr)
	if !ok {
		return exitInfra
	}
	data, err := os.ReadFile(*in)
	if err != nil {
		fmt.Fprintf(stderr, "lauter Fehler: Quelldatei %s nicht lesbar: %v\n", *in, err)
		return exitInfra
	}
	sum := sha256.Sum256(data)

	q := url.Values{"path": []string{*pathFlag}, "sha256": []string{hex.EncodeToString(sum[:])}}
	if *mkdir {
		q.Set("mkdir", "1")
	}
	u := base + "/api/v1/file?" + q.Encode()

	status, body, err := cfg.do(http.MethodPost, u, token, strings.NewReader(string(data)))
	if err != nil {
		fmt.Fprintln(stderr, "lauter Fehler:", err)
		return exitInfra
	}
	if status < 200 || status >= 300 {
		fmt.Fprintln(stderr, "lauter Fehler:", loudHTTPError(http.MethodPost, u, status, body))
		return exitInfra
	}
	fmt.Fprintln(stdout, strings.TrimRight(body, "\n"))
	return exitOK
}
