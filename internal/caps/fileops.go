package caps

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agenten-diener/internal/paths"
	"agenten-diener/internal/registry"
)

// maxFetchBytes ist die harte Deckel fuer file_fetch: darueber wird laut
// abgelehnt, statt den Daemon mit Base64-Buellen zu fueteren.
const maxFetchBytes = 10 * 1024 * 1024

// filePayload ist die Payload von file_stat und file_fetch.
type filePayload struct {
	Path string `json:"path"`
}

// parseFilePayload dekodiert strikt: unbekannte Felder sind ein lauter
// Fehler.
func parseFilePayload(raw json.RawMessage) (filePayload, error) {
	var p filePayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// resolvePath expandiert Tilde und validiert gegen die Roots — VOR
// jedem Dateizugriff. Der Fehler nennt den konkreten Pfad.
func resolvePath(p filePayload, run registry.RunCtx) (string, error) {
	if strings.TrimSpace(p.Path) == "" {
		return "", fmt.Errorf("path fehlt oder ist leer")
	}
	expanded := paths.ExpandTilde(p.Path, run.Home)
	if err := paths.ValidateAgainstRoots(expanded, run.AllowedRoots); err != nil {
		return "", fmt.Errorf("path %q abgelehnt: %w", p.Path, err)
	}
	return expanded, nil
}

// sha256OfFile hasht eine Datei und liefert Groesse + Hex-Hash.
func sha256OfFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return 0, "", fmt.Errorf("datei %q nicht lesbar: %w", path, err)
	}
	return size, fmt.Sprintf("%x", h.Sum(nil)), nil
}

// FileStat liefert die Faehigkeit "file_stat": Groesse und sha256 einer
// Datei. Eine fehlende Datei INNERHALB der Roots ist kein Fehler, sondern
// ein ehrlicher Report {"exists":false}.
func FileStat() *registry.Capability {
	return &registry.Capability{
		Name:       "file_stat",
		SchemaJSON: `{"type":"object","name":"file_stat","description":"Liefert size und sha256 einer Datei; fehlende Datei innerhalb der Roots ist kein Fehler.","fields":{"path":"erforderlich; ~ wird expandiert; muss unter allowed_roots liegen"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parseFilePayload(raw)
			if err != nil {
				return err
			}
			if strings.TrimSpace(p.Path) == "" {
				return fmt.Errorf("path fehlt oder ist leer")
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseFilePayload(raw)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(p.Path) == "" {
				return nil, fmt.Errorf("path fehlt oder ist leer")
			}
			path, err := resolvePath(p, run)
			if err != nil {
				return nil, err
			}
			info, err := os.Stat(path)
			if err != nil {
				if os.IsNotExist(err) {
					detail, _ := json.Marshal(map[string]any{"exists": false})
					return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
				}
				return nil, fmt.Errorf("datei %q nicht pruefbar: %w", p.Path, err)
			}
			if info.IsDir() {
				return nil, fmt.Errorf("path %q ist ein Verzeichnis, keine Datei", p.Path)
			}
			size, sum, err := sha256OfFile(path)
			if err != nil {
				return nil, err
			}
			detail, err := json.Marshal(map[string]any{
				"exists": true,
				"size":   size,
				"sha256": sum,
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
		},
	}
}

// fileWritePayload ist die Payload von file_write.
type fileWritePayload struct {
	Path         string `json:"path"`
	ContentB64   string `json:"content_b64"`
	Mode         string `json:"mode,omitempty"`
	MkdirParents bool   `json:"mkdir_parents,omitempty"`
}

// parseFileWritePayload dekodiert strikt: unbekannte Felder sind ein
// lauter Fehler.
func parseFileWritePayload(raw json.RawMessage) (fileWritePayload, error) {
	var p fileWritePayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// parseMode wandelt einen oktalen Modus-String (z.B. "0755") in
// os.FileMode um. Leer = Default 0644.
func parseMode(s string) (os.FileMode, error) {
	if strings.TrimSpace(s) == "" {
		return 0o644, nil
	}
	var m uint32
	if _, err := fmt.Sscanf(s, "%o", &m); err != nil {
		return 0, fmt.Errorf("mode %q ist keine oktale Zahl", s)
	}
	if m > 0o7777 {
		return 0, fmt.Errorf("mode %o ist grosser als 07777", m)
	}
	return os.FileMode(m), nil
}

// FileWrite liefert die Faehigkeit "file_write": schreibt eine Datei
// atomar (Temp + Rename) unterhalb der allowed_roots. Payload:
// path, content_b64 (Pflicht), mode (optional, Default 0644),
// mkdir_parents (optional, Default false). Groessendeckel wie file_fetch.
func FileWrite() *registry.Capability {
	return &registry.Capability{
		Name:       "file_write",
		SchemaJSON: fmt.Sprintf(`{"type":"object","name":"file_write","description":"Schreibt eine Datei atomar (Temp+Rename) unterhalb der allowed_roots; Deckel %d bytes.","fields":{"path":"erforderlich; ~ wird expandiert; muss unter allowed_roots liegen","content_b64":"erforderlich; Base64-kodierter Dateiinhalt","mode":"optional; oktaler Modus (z.B. 0755); Default 0644","mkdir_parents":"optional; true erzeugt fehlende Elternverzeichnisse; Default false"}}`, maxFetchBytes),
		Validate: func(raw json.RawMessage) error {
			p, err := parseFileWritePayload(raw)
			if err != nil {
				return err
			}
			if strings.TrimSpace(p.Path) == "" {
				return fmt.Errorf("path fehlt oder ist leer")
			}
			if p.ContentB64 == "" {
				return fmt.Errorf("content_b64 fehlt oder ist leer")
			}
			if _, err := base64.StdEncoding.DecodeString(p.ContentB64); err != nil {
				return fmt.Errorf("content_b64 ist kein gueltiges Base64: %w", err)
			}
			if _, err := parseMode(p.Mode); err != nil {
				return err
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseFileWritePayload(raw)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(p.Path) == "" {
				return nil, fmt.Errorf("path fehlt oder ist leer")
			}
			if p.ContentB64 == "" {
				return nil, fmt.Errorf("content_b64 fehlt oder ist leer")
			}
			data, err := base64.StdEncoding.DecodeString(p.ContentB64)
			if err != nil {
				return nil, fmt.Errorf("content_b64 ist kein gueltiges Base64: %w", err)
			}
			if len(data) > maxFetchBytes {
				return nil, fmt.Errorf("inhalt ist %d bytes und damit groesser als der %d-Byte-Deckel fuer file_write — Ablehnung", len(data), maxFetchBytes)
			}
			mode, err := parseMode(p.Mode)
			if err != nil {
				return nil, err
			}
			fp := filePayload{Path: p.Path}
			path, err := resolvePath(fp, run)
			if err != nil {
				return nil, err
			}
			if p.MkdirParents {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return nil, fmt.Errorf("Elternverzeichnisse fuer %q nicht anlegbar: %w", p.Path, err)
				}
			}
			// Atomar: erst in Temp, dann Rename.
			tmp := path + ".diener-tmp"
			if err := os.WriteFile(tmp, data, mode); err != nil {
				return nil, fmt.Errorf("Temp-Datei %q nicht schreibbar: %w", tmp, err)
			}
			if err := os.Rename(tmp, path); err != nil {
				os.Remove(tmp)
				return nil, fmt.Errorf("Rename %q -> %q fehlgeschlagen: %w", tmp, path, err)
			}
			sum := sha256.Sum256(data)
			detail, err := json.Marshal(map[string]any{
				"path":   p.Path,
				"size":   int64(len(data)),
				"sha256": fmt.Sprintf("%x", sum),
				"mode":   fmt.Sprintf("%04o", mode),
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
		},
	}
}

// FileFetch liefert die Faehigkeit "file_fetch": Dateiinhalt als
// Base64. Dateien ueber maxFetchBytes werden laut abgelehnt — mit
// Nennung der konkreten Groesse.
func FileFetch() *registry.Capability {
	return &registry.Capability{
		Name:       "file_fetch",
		SchemaJSON: fmt.Sprintf(`{"type":"object","name":"file_fetch","description":"Liefert eine Datei als Base64 zurueck; Deckel 10 MB.","fields":{"path":"erforderlich; ~ wird expandiert; muss unter allowed_roots liegen; dateien > %d bytes werden abgelehnt"}}`, maxFetchBytes),
		Validate: func(raw json.RawMessage) error {
			p, err := parseFilePayload(raw)
			if err != nil {
				return err
			}
			if strings.TrimSpace(p.Path) == "" {
				return fmt.Errorf("path fehlt oder ist leer")
			}
			return nil
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseFilePayload(raw)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(p.Path) == "" {
				return nil, fmt.Errorf("path fehlt oder ist leer")
			}
			path, err := resolvePath(p, run)
			if err != nil {
				return nil, err
			}
			info, err := os.Stat(path)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, fmt.Errorf("datei %q existiert nicht", p.Path)
				}
				return nil, fmt.Errorf("datei %q nicht pruefbar: %w", p.Path, err)
			}
			if info.IsDir() {
				return nil, fmt.Errorf("path %q ist ein Verzeichnis, keine Datei", p.Path)
			}
			if info.Size() > maxFetchBytes {
				return nil, fmt.Errorf("datei %q ist %d bytes und damit groesser als der %d-Byte-Deckel fuer file_fetch — Ablehnung", p.Path, info.Size(), maxFetchBytes)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("datei %q nicht lesbar: %w", p.Path, err)
			}
			sum := sha256.Sum256(data)
			detail, err := json.Marshal(map[string]any{
				"path":        p.Path,
				"size":        int64(len(data)),
				"sha256":      fmt.Sprintf("%x", sum),
				"content_b64": base64.StdEncoding.EncodeToString(data),
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{ExitCode: 0, Status: "done", Detail: string(detail)}, nil
		},
	}
}
