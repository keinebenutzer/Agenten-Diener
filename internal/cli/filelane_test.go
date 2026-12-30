package cli

// Tests fuer die Dateilane-Subbefehle get/put: Flag-Verdrahtung,
// sha256-Verifikation, Exit-Codes, Temp-Rueckraum.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// fileServer baut einen Mini-Diener, der GET/POST /api/v1/file bedient.
func fileServer(t *testing.T, token string, content []byte, expectedSha string) string {
	t.Helper()
	return newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/file" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Diener-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"token"}`)
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("X-Sha256", shaHex(content))
			if expectedSha != "" {
				w.Header().Set("X-Sha256", expectedSha) // Muetze fuer Mismatch-Test
			}
			_, _ = w.Write(content)
		case http.MethodPost:
			body := make([]byte, r.ContentLength)
			_, _ = r.Body.Read(body)
			fmt.Fprintf(w, `{"path":%q,"size":%d,"sha256":%q}`, r.URL.Query().Get("path"), len(body), shaHex(body))
		}
	})
}

func setupFileEnv(t *testing.T, token string, content []byte, expectedSha string) (*env, string) {
	t.Helper()
	e := newEnv(t)
	srv := fileServer(t, token, content, expectedSha)
	e.writeConfig(map[string]string{"h": srv})
	e.writeToken("hermes", token)
	return e, srv
}

func TestFileGetSchreibtDateiUndVerifiziert(t *testing.T) {
	inhalt := []byte("diener dateilane\n")
	e, _ := setupFileEnv(t, "tok-1", inhalt, "")
	zuel := filepath.Join(e.dir, "geholt.txt")

	code, out, errOut := e.run("get", "--config", e.cfgPath, "--host", "h", "--path", "/home/benutzer/dok.txt", "--out", zuel)
	if code != 0 {
		t.Fatalf("Exit %d, stderr: %s", code, errOut)
	}
	got, err := os.ReadFile(zuel)
	if err != nil || string(got) != string(inhalt) {
		t.Fatalf("Datei %q, Fehler %v", got, err)
	}
	if !strings.Contains(out, shaHex(inhalt)) {
		t.Fatalf("Quittung ohne sha256: %q", out)
	}
	// Keine Temp-Rueste.
	if _, err := os.Lstat(zuel + ".diener-tmp"); !os.IsNotExist(err) {
		t.Fatal("Temp-Datei geblieben")
	}
}

func TestFileGetShaAbweichungExit1(t *testing.T) {
	inhalt := []byte("echter inhalt\n")
	falsch := shaHex([]byte("anders"))
	e, _ := setupFileEnv(t, "tok-1", inhalt, falsch)
	zuel := filepath.Join(e.dir, "kaputt.txt")

	code, _, errOut := e.run("get", "--config", e.cfgPath, "--host", "h", "--path", "/x", "--out", zuel)
	if code != 1 {
		t.Fatalf("Exit %d, wollte 1; stderr: %s", code, errOut)
	}
	if !strings.Contains(errOut, "Abweichung") || !strings.Contains(errOut, falsch) {
		t.Fatalf("Fehlermeldung ohne Belege: %q", errOut)
	}
	if _, err := os.ReadFile(zuel); err == nil {
		t.Fatal("Zieldatei wurde bei Abweichung trotzdem angelegt")
	}
}

func TestFileGetStdoutModus(t *testing.T) {
	inhalt := []byte("nackte bytes")
	e, _ := setupFileEnv(t, "tok-1", inhalt, "")

	code, out, errOut := e.run("get", "--config", e.cfgPath, "--host", "h", "--path", "/x")
	if code != 0 {
		t.Fatalf("Exit %d, stderr: %s", code, errOut)
	}
	if out != string(inhalt) {
		t.Fatalf("stdout nicht reiner Datenstrom: %q", out)
	}
	if !strings.Contains(errOut, shaHex(inhalt)) {
		t.Fatalf("Quittung fehlt auf stderr: %q", errOut)
	}
}

func TestFilePutMitsendetShaUndMkdir(t *testing.T) {
	inhalt := []byte("rauf auf die karte\n")
	src := filepath.Join(e0(t), "quelle.txt")
	if err := os.WriteFile(src, inhalt, 0o644); err != nil {
		t.Fatal(err)
	}
	var gotQuery, gotToken string
	e := newEnv(t)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotToken = r.Header.Get("X-Diener-Token")
		fmt.Fprintf(w, `{"path":"/ziel","size":%d,"sha256":%q}`, len(inhalt), shaHex(inhalt))
	})
	e.writeConfig(map[string]string{"h": srv})
	e.writeToken("hermes", "tok-9")

	code, out, errOut := e.run("put", "--config", e.cfgPath, "--host", "h", "--path", "/ziel.txt", "--in", src, "--mkdir")
	if code != 0 {
		t.Fatalf("Exit %d, stderr: %s", code, errOut)
	}
	if gotToken != "tok-9" {
		t.Fatalf("Token %q", gotToken)
	}
	if !strings.Contains(gotQuery, "sha256="+shaHex(inhalt)) || !strings.Contains(gotQuery, "mkdir=1") {
		t.Fatalf("Query falsch: %q", gotQuery)
	}
	if !strings.Contains(out, shaHex(inhalt)) {
		t.Fatalf("Antwort-JSON nicht durchgereicht: %q", out)
	}
}

func TestFilePutFehlendeFlags(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(map[string]string{"h": "http://127.0.0.1:1"})
	e.writeToken("hermes", "tok")

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"ohne host", []string{"put", "--config", e.cfgPath, "--path", "/x", "--in", "/y"}},
		{"ohne path", []string{"put", "--config", e.cfgPath, "--host", "h", "--in", "/y"}},
		{"ohne in", []string{"put", "--config", e.cfgPath, "--host", "h", "--path", "/x"}},
	} {
		code, _, errOut := e.run(tc.args...)
		if code != 2 {
			t.Fatalf("%s: Exit %d, stderr: %s", tc.name, code, errOut)
		}
	}

	code, _, errOut := e.run("get", "--config", e.cfgPath, "--host", "h")
	if code != 2 || !strings.Contains(errOut, "--path") {
		t.Fatalf("get ohne path: Exit %d, stderr: %s", code, errOut)
	}
}

// e0 liefert ein leeres Verzeichnis fuer Testdateien.
func e0(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}
