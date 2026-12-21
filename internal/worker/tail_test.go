package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/registry"
)

// TestTailLast: der Tail-Helfer liest das ENDE der Datei, schneidet
// rune-sicher (kein kaputtes UTF-8 an der Vorderkante), meldet die
// Kuerzung ehrlich und bleibt bei fehlenden Dateien laut.
func TestTailLast(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name      string
		inhalt    string
		maxBytes  int
		want      string
		truncated bool
		wantErr   bool
		// roh: falls gesetzt, exakt diese Bytes schreiben (fuer
		// ungueltiges/abgeschnittenes UTF-8, das sich nicht als
		// String ausdruecken laesst).
		roh []byte
	}{
		{name: "kurz", inhalt: "hallo welt", maxBytes: 4096, want: "hallo welt"},
		{name: "leer", inhalt: "", maxBytes: 4096, want: ""},
		{
			name:      "exakt_4096",
			inhalt:    strings.Repeat("a", 4096),
			maxBytes:  4096,
			want:      strings.Repeat("a", 4096),
			truncated: false,
		},
		{
			name:      "zehn_kb",
			inhalt:    strings.Repeat("x", 9996) + "ENDE",
			maxBytes:  4096,
			want:      strings.Repeat("x", 4092) + "ENDE",
			truncated: true,
		},
		{
			// Datei selbst endet mitten in einer Rune (abgebrochener
			// Schreibvorgang): "ab" + U+2029 + rohes E2 80 — das
			// unvollstaendige letzte Zeichen wird abgeschnitten.
			name:     "datei_endet_mitten_in_rune",
			roh:      append([]byte("ab\u2029"), 0xE2, 0x80),
			maxBytes: 4096,
			want:     "ab\u2029",
		},
		{
			// Der ganze Puffer besteht aus Fortsetzungsbytes → leer.
			name:     "nur_fortsetzungsbytes",
			roh:      []byte{0x80, 0x81, 0x82},
			maxBytes: 4096,
			want:     "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pfad := filepath.Join(dir, tc.name+".log")
			inhalt := tc.roh
			if inhalt == nil {
				inhalt = []byte(tc.inhalt)
			}
			if err := os.WriteFile(pfad, inhalt, 0o644); err != nil {
				t.Fatalf("%s schreiben: %v", tc.name, err)
			}
			got, truncated, err := TailLast(pfad, tc.maxBytes)
			if tc.wantErr {
				if err == nil {
					t.Fatal("erwarteten Fehler, bekam keinen")
				}
				return
			}
			if err != nil {
				t.Fatalf("TailLast: %v", err)
			}
			if truncated != tc.truncated {
				t.Errorf("truncated = %v, wollen %v", truncated, tc.truncated)
			}
			if got != tc.want {
				t.Errorf("Tail-Laenge = %d, wollen %d; Stimme = %v", len(got), len(tc.want), got == tc.want)
			}
			if strings.ContainsRune(got, 0xFFFD) {
				t.Errorf("Tail enthaelt Ersetzungszeichen (kaputtes UTF-8)")
			}
		})
	}

	t.Run("fehlende_datei", func(t *testing.T) {
		_, _, err := TailLast(filepath.Join(dir, "gibts_nicht.log"), 4096)
		if err == nil {
			t.Fatal("fehlende Datei: erwarteten lauten Fehler, bekam keinen")
		}
	})
}

// TestTailLastUTF8Kante: das Fenster (letzte N Bytes) landet mitten in
// einer U+2029-Folge (E2 80 A9). TailLast wirft die unvollstaendigen
// Vorderbytes weg — nie ein kaputtes Zeichen oder Ersetzungszeichen.
func TestTailLastUTF8Kante(t *testing.T) {
	dir := t.TempDir()
	// "ab" + 100 x U+2029: Fenster ab Byte 3 (maxBytes=299) trifft das
	// zweite Byte der ersten Folge (E2 80 A9 ab Byte 2) → 2 Vorderbytes
	// wegwerfen, 99 volle Zeichen bleiben.
	pfad := filepath.Join(dir, "kante1.log")
	inhalt := "ab" + strings.Repeat("\u2029", 100)
	if err := os.WriteFile(pfad, []byte(inhalt), 0o644); err != nil {
		t.Fatal(err)
	}
	got, truncated, err := TailLast(pfad, 299)
	if err != nil {
		t.Fatalf("TailLast: %v", err)
	}
	if !truncated {
		t.Error("truncated = false, wollen true")
	}
	if got != strings.Repeat("\u2029", 99) {
		t.Errorf("Tail = %d Zeichen, wollen 99 volle U+2029", len([]rune(got)))
	}

	// "abc" + 100 x U+2029: Fenster ab Byte 5 (maxBytes=299) trifft das
	// dritte Byte der zweiten Folge (erste liegt ab Byte 3) → 2
	// Vorderbytes wegwerfen, 99 volle Zeichen bleiben.
	pfad = filepath.Join(dir, "kante2.log")
	inhalt = "abc" + strings.Repeat("\u2029", 100)
	if err := os.WriteFile(pfad, []byte(inhalt), 0o644); err != nil {
		t.Fatal(err)
	}
	got, truncated, err = TailLast(pfad, 299)
	if err != nil {
		t.Fatalf("TailLast: %v", err)
	}
	if !truncated {
		t.Error("truncated = false, wollen true")
	}
	if got != strings.Repeat("\u2029", 99) {
		t.Errorf("Tail = %d Zeichen, wollen 99 volle U+2029", len([]rune(got)))
	}
	if strings.ContainsRune(got, 0xFFFD) {
		t.Errorf("Tail enthaelt Ersetzungszeichen (kaputtes UTF-8)")
	}
}

// TestOutboxStdoutTail: ein Job mit bekannter Log-Ausgabe landet mit
// stdout_tail + stdout_truncated in der Outbox-Datei — das Feld ist
// IMMER da, auch wenn die Logdatei fehlt.
func TestOutboxStdoutTail(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "j-1.log")
	if err := os.WriteFile(logPath, []byte(strings.Repeat("x", 5000)+"AUSGABE-ENDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := newWorkerEnv(t)
	env.reg.Register(&registry.Capability{
		Name:     "logwriter",
		Validate: func(json.RawMessage) error { return nil },
		Handle: func(json.RawMessage, registry.RunCtx) (*registry.Result, error) {
			return &registry.Result{ExitCode: 0, Status: "done", Detail: "ok", LogPath: logPath}, nil
		},
	})
	seed(t, env.st, "j-1", "agent-1", "logwriter", `{}`, "queued", "")
	w := New(env.st, env.reg, stubBackend{}, env.j, env.run, 1)
	w.pump()
	waitForState(t, env.st, "j-1", "done")

	// Rohes JSON pruefen: die Felder existieren mit den richtigen Werten.
	data, err := os.ReadFile(filepath.Join(env.outbox, "j-1.json"))
	if err != nil {
		t.Fatalf("outbox lesen: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	tail, ok := raw["stdout_tail"].(string)
	if !ok {
		t.Fatalf("stdout_tail fehlt oder kein String: %v", raw["stdout_tail"])
	}
	if !strings.HasSuffix(tail, "AUSGABE-ENDE") {
		t.Errorf("stdout_tail endet nicht mit AUSGABE-ENDE: %q", tail)
	}
	if len(tail) != 4096 {
		t.Errorf("stdout_tail = %d Bytes, wollen 4096", len(tail))
	}
	if trunc, _ := raw["stdout_truncated"].(bool); !trunc {
		t.Error("stdout_truncated = false, wollen true")
	}

	// Fehlende Logdatei: Feld bleibt da (leer), Detail bleibt unangetastet.
	env2 := newWorkerEnv(t)
	env2.reg.Register(&registry.Capability{
		Name:     "logwriter",
		Validate: func(json.RawMessage) error { return nil },
		Handle: func(json.RawMessage, registry.RunCtx) (*registry.Result, error) {
			return &registry.Result{ExitCode: 0, Status: "done", Detail: "ohne log", LogPath: filepath.Join(dir, "fehlt.log")}, nil
		},
	})
	seed(t, env2.st, "j-2", "agent-1", "logwriter", `{}`, "queued", "")
	w2 := New(env2.st, env2.reg, stubBackend{}, env2.j, env2.run, 1)
	w2.pump()
	waitForState(t, env2.st, "j-2", "done")
	data, err = os.ReadFile(filepath.Join(env2.outbox, "j-2.json"))
	if err != nil {
		t.Fatalf("outbox 2 lesen: %v", err)
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if got, ok := raw["stdout_tail"]; !ok || got != "" {
		t.Errorf("stdout_tail bei fehlender Datei = %v, wollen Feld mit leerem String", got)
	}
	if detail, _ := raw["detail"].(string); detail != "ohne log" {
		t.Errorf("detail = %q, wollen unangetastet %q", detail, "ohne log")
	}
}
