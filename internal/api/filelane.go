package api

// Dateilane (v0.0.8): GET/POST /api/v1/file?path=... uebertraegt rohe
// Bytes mit sha256-Beweis — der grosse Bruder der Datei-Caps
// file_write/file_fetch.
//
// Warum es sie gibt: file_write/file_fetch schleifen Base64 durch den
// Job-Weg (Deckel 10 MB, Journal, Outbox). Die Dateilane streamt nackte
// HTTP-Bodies (Deckel 64 MiB) in BEIDE Richtungen (GET = holen,
// POST = schreiben) und authentifiziert sich mit derselben
// Token-Middleware wie alles unter /api/v1/.
//
// Vertrag:
//   - path wird wie bei den Datei-Caps validiert: paths.ExpandTilde +
//     paths.ValidateAgainstRoots gegen allowed_roots; draussen = lauter
//     Fehler (400/404 mit Grund), nie still.
//   - GET: erst Stat (Fehler sind lautes JSON VOR den Bytes), dann
//     Content-Length + X-Sha256 als Header, dann der Body.
//   - POST: MaxBytesReader am Deckel; optionaler sha256-Query-Parameter
//     = Erwartung (Abweichung = 409, es wird NICHTS geschrieben);
//     optional mkdir=1; atomarer Temp+Rename.
//   - POST journallt (Art "file"); GET ist Leseweg und journallt nicht.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agenten-diener/internal/auth"
	"agenten-diener/internal/paths"
)

// maxFileBytes ist der Byte-Deckel der Dateilane in beide Richtungen.
// 64 MiB: Dokumente, Skripte, Logs, kleine Artefakte — GGUFs und der
// Rest gehen ueber die GB-Skala (http.server zwischen Maschinen),
// nicht durch hier.
const maxFileBytes int64 = 64 * 1024 * 1024

// resolveFilePath expandiert Tilde und validiert gegen allowed_roots —
// derselbe Vertrag wie die Datei-Caps (fileops.go).
func (a *API) resolveFilePath(raw string) (string, error) {
	home, roots := a.w.RunCtxView()
	expanded := paths.ExpandTilde(raw, home)
	if err := paths.ValidateAgainstRoots(expanded, roots); err != nil {
		return "", fmt.Errorf("path %q abgelehnt: %w", raw, err)
	}
	return expanded, nil
}

// handleFileGet dient GET /api/v1/file?path=... — rohe Bytes mit
// X-Sha256-Header. Fehler vor dem Streaming sind lautes JSON; ab dem
// ersten Body-Byte ist ein Transportfehler zaehlt der Client als kurze
// Antwort.
func (a *API) handleFileGet(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		denyStatus(w, http.StatusBadRequest, "file GET: ?path= fehlt")
		return
	}
	abs, err := a.resolveFilePath(raw)
	if err != nil {
		denyStatus(w, http.StatusBadRequest, "file GET: %v", err)
		return
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			denyStatus(w, http.StatusNotFound, "file GET: %s existiert nicht", abs)
		} else {
			denyStatus(w, http.StatusInternalServerError, "file GET: %s nicht stat-bar: %v", abs, err)
		}
		return
	}
	if info.IsDir() {
		denyStatus(w, http.StatusBadRequest, "file GET: %s ist ein Verzeichnis", abs)
		return
	}
	if info.Size() > a.maxFile {
		denyStatus(w, http.StatusRequestEntityTooLarge,
			"file GET: %s hat %d Bytes, Deckel ist %d Bytes", abs, info.Size(), a.maxFile)
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		denyStatus(w, http.StatusInternalServerError, "file GET: %s nicht lesbar: %v", abs, err)
		return
	}
	sum := sha256.Sum256(data)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Sha256", hex.EncodeToString(sum[:]))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// handleFilePost nimmt POST /api/v1/file?path=...[&sha256=<erwartung>]
// [&mkdir=1][&mode=0755] entgegen — nackter Body, atomarer Schreib-
// vorgang ueber Temp-Datei + Rename. Die sha256-Erwartung wird VOR dem
// ersten Byte auf die Platte geprueft: Abweichung = 409, nichts zu
// raeumen.
func (a *API) handleFilePost(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	raw := strings.TrimSpace(q.Get("path"))
	if raw == "" {
		denyStatus(w, http.StatusBadRequest, "file POST: ?path= fehlt")
		return
	}
	abs, err := a.resolveFilePath(raw)
	if err != nil {
		denyStatus(w, http.StatusBadRequest, "file POST: %v", err)
		return
	}

	mode := os.FileMode(0o644)
	if m := q.Get("mode"); m != "" {
		parsed, perr := strconv.ParseUint(m, 8, 31)
		if perr != nil {
			denyStatus(w, http.StatusBadRequest, "file POST: mode %q ist keine Oktalzahl", m)
			return
		}
		mode = os.FileMode(parsed)
	}

	mkdirParam := q.Get("mkdir")
	mkdir := false
	if mkdirParam != "" {
		if mkdirParam != "1" && mkdirParam != "true" {
			denyStatus(w, http.StatusBadRequest, "file POST: mkdir=%q ist weder 1 noch true", mkdirParam)
			return
		}
		mkdir = true
	}

	expected := strings.ToLower(strings.TrimSpace(q.Get("sha256")))
	if expected != "" && len(expected) != 64 {
		denyStatus(w, http.StatusBadRequest,
			"file POST: sha256-Erwartung %q ist keine 64-Zeichen-Hex-Zeichenkette", expected)
		return
	}

	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, a.maxFile+1))
	if readErr != nil {
		// MaxBytesReader meldet den Ueberlauf als Read-Fehler; ob es
		// wirklich der Deckel war, entscheidet die Laenge.
		if int64(len(body)) > a.maxFile {
			denyStatus(w, http.StatusRequestEntityTooLarge, "file POST: Body ist groesser als %d Bytes", a.maxFile)
		} else {
			denyStatus(w, http.StatusInternalServerError, "file POST: Body nicht lesbar: %v", readErr)
		}
		return
	}
	if int64(len(body)) > a.maxFile {
		denyStatus(w, http.StatusRequestEntityTooLarge,
			"file POST: Body ist groesser als %d Bytes", a.maxFile)
		return
	}

	sum := sha256.Sum256(body)
	got := hex.EncodeToString(sum[:])
	if expected != "" && expected != got {
		denyStatus(w, http.StatusConflict,
			"file POST: sha256-Abweichung fuer %s — erwartet %s, empfangen %s (%d Bytes, nichts geschrieben)",
			abs, expected, got, len(body))
		return
	}

	if mkdir {
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			denyStatus(w, http.StatusInternalServerError, "file POST: Verzeichnis fuer %s nicht anlegbar: %v", abs, err)
			return
		}
	}

	tmp := abs + ".diener-tmp"
	if err := os.WriteFile(tmp, body, mode); err != nil {
		denyStatus(w, http.StatusInternalServerError, "file POST: Temp-Datei %s nicht schreibbar: %v", tmp, err)
		return
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		denyStatus(w, http.StatusInternalServerError, "file POST: Rename %s -> %s fehlgeschlagen: %v", tmp, abs, err)
		return
	}

	a.logEvent("file", auth.AgentIDFrom(r), "",
		fmt.Sprintf("Datei geschrieben: %s (%d Bytes, sha256 %s, mode %04o)", abs, len(body), got, mode))

	writeJSON(w, http.StatusOK, map[string]any{
		"path":   abs,
		"size":   len(body),
		"sha256": got,
		"mode":   fmt.Sprintf("%04o", mode),
	})
}
