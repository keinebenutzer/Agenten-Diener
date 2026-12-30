package api

// Tests fuer die Dateilane (GET/POST /api/v1/file): Root-Validierung,
// sha256-Header, Deckel, Erwartungs-Pruefung, atomarer Write, Auth.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// doFile schickt eine Dateilanen-Anfrage (nackter Body, wie der
// CLI-Client sie schickt) und liefert Recorder zurueck.
func doFile(t *testing.T, env *testEnv, method, url string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body == nil {
		rdr = bytes.NewReader(nil)
	} else {
		rdr = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, url, rdr)
	req.Header.Set("X-Diener-Token", "token-1")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func sha256hexFile(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestFileGetLiefertBytesMitShaHeader(t *testing.T) {
	env := newTestEnv(t)
	inhalt := []byte("hallo dateilane\n")
	zieldatei := filepath.Join(env.base, "dok.txt")
	if err := os.WriteFile(zieldatei, inhalt, 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doFile(t, env, "GET", "/api/v1/file?path="+zieldatei, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Status %d, Antwort: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), inhalt) {
		t.Fatalf("Body %q != %q", rec.Body.String(), inhalt)
	}
	if got := rec.Header().Get("X-Sha256"); got != sha256hexFile(inhalt) {
		t.Fatalf("X-Sha256 %q != %q", got, sha256hexFile(inhalt))
	}
}

func TestFileGetFehlerPfade(t *testing.T) {
	env := newTestEnv(t)

	// Kein path-Parameter.
	rec := doFile(t, env, "GET", "/api/v1/file", nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "path=") {
		t.Fatalf("ohne path: Status %d, %s", rec.Code, rec.Body.String())
	}

	// Unbekannter Underbefehl-Pfad -> 404.
	rec = doFile(t, env, "GET", "/api/v1/file?path="+filepath.Join(env.base, "fehlend.txt"), nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("fehlende Datei: Status %d, %s", rec.Code, rec.Body.String())
	}

	// Verzeichnis -> 400.
	rec = doFile(t, env, "GET", "/api/v1/file?path="+env.base, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Verzeichnis") {
		t.Fatalf("Verzeichnis: Status %d, %s", rec.Code, rec.Body.String())
	}

	// Ausserhalb der Roots -> 400 mit Grund.
	rec = doFile(t, env, "GET", "/api/v1/file?path=/etc/hostname", nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "abgelehnt") {
		t.Fatalf("ausserhalb Roots: Status %d, %s", rec.Code, rec.Body.String())
	}
}

func TestFileGetDeckel(t *testing.T) {
	env := newTestEnv(t)
	env.a.maxFile = 16 // Test verkleinert den Deckel.
	gross := filepath.Join(env.base, "gross.bin")
	if err := os.WriteFile(gross, bytes.Repeat([]byte("x"), 17), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := doFile(t, env, "GET", "/api/v1/file?path="+gross, nil)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "Deckel") {
		t.Fatalf("ueber Deckel: Status %d, %s", rec.Code, rec.Body.String())
	}
}

func TestFilePostRoundtripAtomicUndJournal(t *testing.T) {
	env := newTestEnv(t)
	inhalt := []byte("zeile 1\nzeile 2\n")
	url := "/api/v1/file?path=" + filepath.Join(env.base, "neu", "tiefer", "ziel.txt") + "&mkdir=1"

	rec := doFile(t, env, "POST", url, inhalt)
	if rec.Code != http.StatusOK {
		t.Fatalf("Status %d, Antwort: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["sha256"] != sha256hexFile(inhalt) || resp["size"] != float64(len(inhalt)) {
		t.Fatalf("Antwort-Felder falsch: %v", resp)
	}
	got, err := os.ReadFile(filepath.Join(env.base, "neu", "tiefer", "ziel.txt"))
	if err != nil || !bytes.Equal(got, inhalt) {
		t.Fatalf("Datei auf Platte: %q, %v", got, err)
	}
	// Keine Temp-Rueste.
	if _, err := os.Lstat(filepath.Join(env.base, "neu", "tiefer", "ziel.txt") + ".diener-tmp"); !os.IsNotExist(err) {
		t.Fatalf("Temp-Datei uebrig: %v", err)
	}
	// Journal-Eintrag.
	if !strings.Contains(mustReadFile(t, filepath.Join(env.base, "journal.jsonl")), `"kind":"file"`) {
		t.Fatal("Journal-Event fehlt")
	}
}

func TestFilePostShaErwartung(t *testing.T) {
	env := newTestEnv(t)
	ziel := filepath.Join(env.base, "pruef.txt")
	inhalt := []byte("echter inhalt")

	// Richtiges sha256 -> 200.
	rec := doFile(t, env, "POST", "/api/v1/file?path="+ziel+"&sha256="+sha256hexFile(inhalt), inhalt)
	if rec.Code != http.StatusOK {
		t.Fatalf("gutes sha: Status %d, %s", rec.Code, rec.Body.String())
	}

	// Falsches sha256 -> 409, nichts geschrieben.
	falsch := sha256hexFile([]byte("anders"))
	rec = doFile(t, env, "POST", "/api/v1/file?path="+ziel+"&sha256="+falsch, []byte("neuer inhalt"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Abweichung") {
		t.Fatalf("falsches sha: Status %d, %s", rec.Code, rec.Body.String())
	}
	got, _ := os.ReadFile(ziel)
	if !bytes.Equal(got, inhalt) {
		t.Fatalf("Datei wurde bei 409 ueberschrieben: %q", got)
	}

	// Kaputte sha256-Laenge -> 400.
	rec = doFile(t, env, "POST", "/api/v1/file?path="+ziel+"&sha256=abcd", []byte("x"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("kurzes sha: Status %d, %s", rec.Code, rec.Body.String())
	}
}

func TestFilePostDeckelUndMode(t *testing.T) {
	env := newTestEnv(t)
	env.a.maxFile = 8

	// Ueber Deckel -> 413.
	rec := doFile(t, env, "POST", "/api/v1/file?path="+filepath.Join(env.base, "gross.txt"),
		bytes.Repeat([]byte("y"), 9))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("ueber Deckel: Status %d, %s", rec.Code, rec.Body.String())
	}

	// Mode-Flag (Deckel zuruecksetzen — der 413-Test oben hat ihn
	// auf 8 Bytes verstellt).
	env.a.maxFile = 1 << 20
	rec = doFile(t, env, "POST", "/api/v1/file?path="+filepath.Join(env.base, "exe.sh")+"&mode=0755",
		[]byte("#!/bin/sh\n"))
	if rec.Code != http.StatusOK {
		t.Fatalf("mode: Status %d, %s", rec.Code, rec.Body.String())
	}
	info, err := os.Stat(filepath.Join(env.base, "exe.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("Mode %o != 0755", info.Mode().Perm())
	}
}

func TestFileLaneAuthUndRoots(t *testing.T) {
	env := newTestEnv(t)
	zieldatei := filepath.Join(env.base, "geheim.txt")
	if err := os.WriteFile(zieldatei, []byte("bits"), 0o644); err != nil {
		t.Fatal(err)
	}

	// GET ohne Token -> 401.
	req := httptest.NewRequest("GET", "/api/v1/file?path="+zieldatei, nil)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET ohne Token: Status %d", rec.Code)
	}

	// POST ohne Token -> 401.
	req = httptest.NewRequest("POST", "/api/v1/file?path="+filepath.Join(env.base, "x.txt"),
		bytes.NewReader([]byte("x")))
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST ohne Token: Status %d", rec.Code)
	}

	// POST ausserhalb der Roots -> 400.
	rec = doFile(t, env, "POST", "/api/v1/file?path=/tmp/diener-aussen.txt", []byte("x"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "abgelehnt") {
		t.Fatalf("POST ausserhalb Roots: Status %d, %s", rec.Code, rec.Body.String())
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Journal-Datei %s: %v", path, err)
	}
	return string(data)
}
