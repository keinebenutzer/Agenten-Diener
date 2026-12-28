package caps

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sha256Abc ist der bekannte Hash von "abc" (Feste-Konstante fuer den Test).
const sha256Abc = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

// pathPayload baut {"path":"..."} ohne Backtick-Fallen.
func pathPayload(p string) json.RawMessage {
	b, err := json.Marshal(map[string]string{"path": p})
	if err != nil {
		panic(err)
	}
	return b
}

func TestFileStatValidate(t *testing.T) {
	c := FileStat()
	if err := c.Validate(pathPayload("/irgend/ein/pfad")); err != nil {
		t.Fatalf("gültiger path abgelehnt: %v", err)
	}
	for _, bad := range []string{`{}`, `{"path":""}`, `{"path":"x","pfad":"y"}`} {
		if err := c.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("Validate(%s): Ablehnung erwartet", bad)
		}
	}
}

func TestFileStatExisting(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "datei.txt")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := FileStat().Handle(pathPayload(p), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.ExitCode != 0 || res.Status != "done" {
		t.Fatalf("ExitCode/Status = %d/%q, erwartet 0/done", res.ExitCode, res.Status)
	}
	var detail struct {
		Exists bool   `json:"exists"`
		Size   int64  `json:"size"`
		Sha256 string `json:"sha256"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if !detail.Exists || detail.Size != 3 || detail.Sha256 != sha256Abc {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
}

func TestFileStatMissingInsideRootsIsNotError(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "gibts-nicht.txt")
	res, err := FileStat().Handle(pathPayload(p), run)
	if err != nil {
		t.Fatalf("fehlende Datei innerhalb der Roots darf kein Fehler sein: %v", err)
	}
	var detail struct {
		Exists bool   `json:"exists"`
		Size   int64  `json:"size"`
		Sha256 string `json:"sha256"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if detail.Exists || detail.Sha256 != "" {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
}

func TestFileStatOutsideRootsIsLoudError(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	_, err := FileStat().Handle(pathPayload("/etc/hostname"), run)
	if err == nil {
		t.Fatal("Pfad ausserhalb der Roots: Fehler erwartet")
	}
	if !strings.Contains(err.Error(), "/etc/hostname") {
		t.Errorf("Fehler nennt den Pfad nicht: %v", err)
	}
}

func TestFileStatTildeExpansion(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	// Home selbst in die Roots aufnehmen, damit ~-Expansion geprueft werden kann.
	run.AllowedRoots = append(run.AllowedRoots, run.Home)
	p := filepath.Join(run.Home, "home-datei.txt")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := FileStat().Handle(pathPayload("~/home-datei.txt"), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(res.Detail, sha256Abc) {
		t.Fatalf("Tilde-Expansion fehlgeschlagen: %s", res.Detail)
	}
}

func TestFileFetchExisting(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "inhalt.txt")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := FileFetch().Handle(pathPayload(p), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.ExitCode != 0 || res.Status != "done" {
		t.Fatalf("ExitCode/Status = %d/%q, erwartet 0/done", res.ExitCode, res.Status)
	}
	var detail struct {
		Path       string `json:"path"`
		Size       int64  `json:"size"`
		Sha256     string `json:"sha256"`
		ContentB64 string `json:"content_b64"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v (%s)", err, res.Detail)
	}
	if detail.Path != p || detail.Size != 3 || detail.Sha256 != sha256Abc || detail.ContentB64 != "YWJj" {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
}

func TestFileFetchTooLargeIsLoudErrorNamingSize(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "riesig.bin")
	if err := os.WriteFile(p, make([]byte, 10*1024*1024+1), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := FileFetch().Handle(pathPayload(p), run)
	if err == nil {
		t.Fatal("10 MB + 1 Byte: Fehler erwartet")
	}
	if !strings.Contains(err.Error(), "10485761") {
		t.Errorf("Fehler nennt die Groesse nicht: %v", err)
	}
}

func TestFileFetchMissingIsError(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "fehlt.txt")
	if _, err := FileFetch().Handle(pathPayload(p), run); err == nil {
		t.Fatal("fehlende Datei bei file_fetch: Fehler erwartet")
	}
}

func TestFileFetchOutsideRootsIsLoudError(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	_, err := FileFetch().Handle(pathPayload("/etc/shadow"), run)
	if err == nil {
		t.Fatal("Pfad ausserhalb der Roots: Fehler erwartet")
	}
}

// --- file_write Tests ---

func fileWritePayloadJSON(path, b64, mode string, mkdir bool) json.RawMessage {
	m := map[string]any{"path": path, "content_b64": b64}
	if mode != "" {
		m["mode"] = mode
	}
	if mkdir {
		m["mkdir_parents"] = true
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

func TestFileWriteValidate(t *testing.T) {
	c := FileWrite()
	// Gueltig:
	if err := c.Validate(fileWritePayloadJSON("/tmp/x", "YWJj", "", false)); err != nil {
		t.Fatalf("gueltige Payload abgelehnt: %v", err)
	}
	// Ungueltig:
	for _, bad := range []string{
		`{}`,
		`{"path":"","content_b64":"YWJj"}`,
		`{"path":"/x","content_b64":""}`,
		`{"path":"/x","content_b64":"!!!"}`,
		`{"path":"/x","content_b64":"YWJj","unbekannt":1}`,
		`{"path":"/x","content_b64":"YWJj","mode":"99999"}`,
	} {
		if err := c.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("Validate(%s): Ablehnung erwartet", bad)
		}
	}
}

func TestFileWriteBasic(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "geschrieben.txt")
	res, err := FileWrite().Handle(fileWritePayloadJSON(p, "YWJj", "", false), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.ExitCode != 0 || res.Status != "done" {
		t.Fatalf("ExitCode/Status = %d/%q", res.ExitCode, res.Status)
	}
	// Datei muss auf Platte existieren mit Inhalt "abc"
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("Datei nicht lesbar: %v", err)
	}
	if string(data) != "abc" {
		t.Fatalf("Inhalt = %q, erwartet 'abc'", string(data))
	}
	// Detail-JSON pruefen
	var detail struct {
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		Sha256 string `json:"sha256"`
		Mode   string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail nicht parsebar: %v", err)
	}
	if detail.Size != 3 || detail.Sha256 != sha256Abc || detail.Mode != "0644" {
		t.Fatalf("Detail falsch: %s", res.Detail)
	}
	// Temp-Datei darf nicht uebrig bleiben
	if _, err := os.Stat(p + ".diener-tmp"); !os.IsNotExist(err) {
		t.Error("Temp-Datei existiert noch nach erfolgreichem Rename")
	}
}

func TestFileWriteMode(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "skript.sh")
	res, err := FileWrite().Handle(fileWritePayloadJSON(p, "IyEvYmluL2Jhc2gKZWNobyBoaQo=", "0755", false), run)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("Perm = %04o, erwartet 0755", info.Mode().Perm())
	}
	var detail struct{ Mode string }
	json.Unmarshal([]byte(res.Detail), &detail)
	if detail.Mode != "0755" {
		t.Fatalf("Detail.Mode = %q", detail.Mode)
	}
}

func TestFileWriteMkdirParents(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "tier1", "tier2", "datei.txt")
	_, err := FileWrite().Handle(fileWritePayloadJSON(p, "YWJj", "", true), run)
	if err != nil {
		t.Fatalf("Handle mit mkdir_parents: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("Datei nach mkdir_parents nicht vorhanden: %v", err)
	}
}

func TestFileWriteNoMkdirFailsOnMissingDir(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "fehlend", "datei.txt")
	_, err := FileWrite().Handle(fileWritePayloadJSON(p, "YWJj", "", false), run)
	if err == nil {
		t.Fatal("fehlendes Verzeichnis ohne mkdir_parents: Fehler erwartet")
	}
}

func TestFileWriteOutsideRoots(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	_, err := FileWrite().Handle(fileWritePayloadJSON("/etc/evil", "YWJj", "", false), run)
	if err == nil {
		t.Fatal("Pfad ausserhalb der Roots: Fehler erwartet")
	}
	if !strings.Contains(err.Error(), "/etc/evil") {
		t.Errorf("Fehler nennt den Pfad nicht: %v", err)
	}
}

func TestFileWriteOverwritesExisting(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	p := filepath.Join(run.AllowedRoots[0], "ueber.txt")
	os.WriteFile(p, []byte("alt"), 0o644)
	_, err := FileWrite().Handle(fileWritePayloadJSON(p, "bmV1", "", false), run) // "neu"
	if err != nil {
		t.Fatalf("Ueberschreiben: %v", err)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "neu" {
		t.Fatalf("Inhalt = %q, erwartet 'neu'", string(data))
	}
}

func TestFileWriteTooLargeIsLoudError(t *testing.T) {
	fb := &fakeBackend{}
	run := execRunCtx(t, fb)
	// 10 MB + 1 Byte als Base64
	big := base64.StdEncoding.EncodeToString(make([]byte, 10*1024*1024+1))
	p := filepath.Join(run.AllowedRoots[0], "riesig.bin")
	_, err := FileWrite().Handle(fileWritePayloadJSON(p, big, "", false), run)
	if err == nil {
		t.Fatal("10 MB + 1: Fehler erwartet")
	}
	if !strings.Contains(err.Error(), "10485761") {
		t.Errorf("Fehler nennt die Groesse nicht: %v", err)
	}
}
