package caps

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"agenten-diener/internal/registry"
)

// updateStageRun liefert einen minimalen RunCtx (update_stage braucht
// kein Backend, kein Journal — nur die injizierbaren Hooks).
func updateStageRun() registry.RunCtx {
	return registry.RunCtx{ActorID: "test-agent"}
}

// fakeDienerBinary baut ein echtes, lauffaehiges Mini-Binary: /bin/true
// plus 1,1 MB Nullbytes-Anhang (ELF ignoriert Anhaenge, fuehrt aus,
// Exit 0) — beweist den >=1MB-Pfad UND echte Verifikation in einem.
func fakeDienerBinary(t *testing.T, dir, name string) (path string, sha string) {
	t.Helper()
	src := filepath.Join(dir, name)
	data, err := os.ReadFile("/bin/true")
	if err != nil {
		t.Fatalf("/bin/true nicht lesbar: %v", err)
	}
	buf := append(append([]byte{}, data...), make([]byte, 1100*1024)...)
	if err := os.WriteFile(src, buf, 0o755); err != nil {
		t.Fatalf("Quelle schreiben: %v", err)
	}
	_, sum, err := sha256OfFile(src)
	if err != nil {
		t.Fatalf("sha der Quelle: %v", err)
	}
	return src, sum
}

// setExecutablePath injiziert den executablePath-Hook fuer einen Test
// und raeumt danach wieder auf.
func setExecutablePath(t *testing.T, path string) {
	t.Helper()
	old := updateStageExecutablePath
	updateStageExecutablePath = func() (string, error) { return path, nil }
	t.Cleanup(func() { updateStageExecutablePath = old })
}

func payloadJSON(t *testing.T, m map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	return raw
}

func TestUpdateStagePayloadGrenzen(t *testing.T) {
	cap := UpdateStage()
	t.Run("leerer source_path", func(t *testing.T) {
		if err := cap.Validate(payloadJSON(t, map[string]any{})); err == nil {
			t.Fatal("source_path Pflicht — laute Ablehnung erwartet")
		}
	})
	t.Run("verify_timeout_sec 0", func(t *testing.T) {
		if err := cap.Validate(payloadJSON(t, map[string]any{"source_path": "/x", "verify_timeout_sec": 0})); err == nil {
			t.Fatal("verify_timeout_sec=0 muss abgelehnt werden (1..60)")
		}
	})
	t.Run("verify_timeout_sec 61", func(t *testing.T) {
		if err := cap.Validate(payloadJSON(t, map[string]any{"source_path": "/x", "verify_timeout_sec": 61})); err == nil {
			t.Fatal("verify_timeout_sec=61 muss abgelehnt werden (1..60)")
		}
	})
	t.Run("unbekanntes Feld", func(t *testing.T) {
		if err := cap.Validate(payloadJSON(t, map[string]any{"source_path": "/x", "foo": 1})); err == nil {
			t.Fatal("unbekanntes Feld muss laut abgelehnt werden")
		}
	})
	t.Run("Default gueltig", func(t *testing.T) {
		if err := cap.Validate(payloadJSON(t, map[string]any{"source_path": "/x"})); err != nil {
			t.Fatalf("Default-Payload muss gueltig sein: %v", err)
		}
	})
}

func TestUpdateStageHappy(t *testing.T) {
	dir := t.TempDir()
	source, sourceSha := fakeDienerBinary(t, dir, "neu-diener")
	target := filepath.Join(dir, "diener")
	// Aktuelles "Binary": gleiches Rezept, anderer Inhalt (Anhang
	// unterschiedlich lang => verschiedene sha).
	targetData, _ := os.ReadFile("/bin/true")
	oldBuf := append(append([]byte{}, targetData...), make([]byte, 1050*1024)...)
	if err := os.WriteFile(target, oldBuf, 0o755); err != nil {
		t.Fatalf("Ziel schreiben: %v", err)
	}
	_, shaAlt, err := sha256OfFile(target)
	if err != nil {
		t.Fatalf("sha alt: %v", err)
	}
	setExecutablePath(t, target)

	res, err := UpdateStage().Handle(payloadJSON(t, map[string]any{
		"source_path": source,
	}), updateStageRun())
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.ExitCode != 0 || res.Status != "done" {
		t.Fatalf("Ergebnis: %+v", res)
	}
	// Quelle ist nach dem rename weg, Ziel hat den neuen Inhalt.
	if _, err := os.Lstat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Quelle muss nach rename weg sein, Fehler: %v", err)
	}
	_, shaNeu, err := sha256OfFile(target)
	if err != nil {
		t.Fatalf("Ziel nach Austausch: %v", err)
	}
	if shaNeu != sourceSha {
		t.Fatalf("Ziel hat nicht den Inhalt der Quelle: %s != %s", shaNeu, sourceSha)
	}
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("chmod 0755 fehlt: %v %v", fi, err)
	}
	// .vorher haelt die alte Version.
	vorher := target + ".vorher"
	_, shaVorher, err := sha256OfFile(vorher)
	if err != nil {
		t.Fatalf(".vorher fehlt: %v", err)
	}
	if shaVorher != shaAlt {
		t.Fatalf(".vorher haelt nicht die alte Version: %s != %s", shaVorher, shaAlt)
	}
	if fi, err := os.Stat(vorher); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf(".vorher nicht 0755: %v %v", fi, err)
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(res.Detail), &detail); err != nil {
		t.Fatalf("Detail kein JSON: %v\n%s", err, res.Detail)
	}
	if detail["sha256_alt"] != shaAlt || detail["sha256_neu"] != shaNeu {
		t.Fatalf("sha alt/neu fehlen im Detail: %s", res.Detail)
	}
	if _, ok := detail["verify_output_tail"]; !ok {
		t.Fatalf("verify_output_tail fehlt im Detail: %s", res.Detail)
	}
	hinweis, _ := detail["hinweis"].(string)
	if !strings.Contains(hinweis, "self_restart") {
		t.Fatalf("Hinweis auf self_restart fehlt: %s", res.Detail)
	}
	if b, ok := detail["vorher_ueberschrieben"].(bool); ok && b {
		t.Fatalf("erste .vorher-Ersetzung wurde als Ueberschreiben gemeldet: %s", res.Detail)
	}

	// Rueckweg: update_stage mit source_path=<pfad>.vorher stellt die
	// alte sha wieder her.
	res2, err := UpdateStage().Handle(payloadJSON(t, map[string]any{
		"source_path": vorher,
	}), updateStageRun())
	if err != nil {
		t.Fatalf("Rueckweg Handle: %v", err)
	}
	if res2.ExitCode != 0 || res2.Status != "done" {
		t.Fatalf("Rueckweg-Ergebnis: %+v", res2)
	}
	_, shaZurueck, err := sha256OfFile(target)
	if err != nil {
		t.Fatalf("Ziel nach Rueckweg: %v", err)
	}
	if shaZurueck != shaAlt {
		t.Fatalf("Rueckweg stellte alte sha nicht her: %s != %s", shaZurueck, shaAlt)
	}
	var detail2 map[string]any
	if err := json.Unmarshal([]byte(res2.Detail), &detail2); err != nil {
		t.Fatalf("Rueckweg-Detail kein JSON: %v", err)
	}
	if b, ok := detail2["vorher_ueberschrieben"].(bool); !ok || !b {
		t.Fatalf(".vorher-Ueberschreiben wurde nicht gemeldet: %s", res2.Detail)
	}
}

func TestUpdateStageFehlerOhneNebenwirkung(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "diener")
	targetData, _ := os.ReadFile("/bin/true")
	if err := os.WriteFile(target, append(append([]byte{}, targetData...), make([]byte, 1050*1024)...), 0o755); err != nil {
		t.Fatalf("Ziel schreiben: %v", err)
	}
	_, shaAlt, err := sha256OfFile(target)
	if err != nil {
		t.Fatalf("sha alt: %v", err)
	}
	setExecutablePath(t, target)

	pruefe := func(name string, payload map[string]any) {
		t.Run(name, func(t *testing.T) {
			_, err := UpdateStage().Handle(payloadJSON(t, payload), updateStageRun())
			if err == nil {
				t.Fatalf("lauter Fehler erwartet")
			}
			// Ziel unveraendert, kein .vorher entstanden.
			_, shaJetzt, shaErr := sha256OfFile(target)
			if shaErr != nil || shaJetzt != shaAlt {
				t.Fatalf("Ziel wurde veraendert: %v (%s != %s)", shaErr, shaJetzt, shaAlt)
			}
			if _, err := os.Stat(target + ".vorher"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf(".vorher darf bei Fehler nicht entstehen: %v", err)
			}
		})
	}

	quelleFehlt := filepath.Join(dir, "fehlt")
	pruefe("Quelle fehlt", map[string]any{"source_path": quelleFehlt})

	klein := filepath.Join(dir, "klein")
	if err := os.WriteFile(klein, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pruefe("Quelle zu klein", map[string]any{"source_path": klein})

	verifExit := filepath.Join(dir, "exit3")
	if err := os.WriteFile(verifExit, []byte("#!/bin/sh\nexit 3\n"+strings.Repeat("x", 1024*1024)), 0o755); err != nil {
		t.Fatal(err)
	}
	pruefe("Verifikation Exit!=0", map[string]any{"source_path": verifExit})

	verifHang := filepath.Join(dir, "hang")
	if err := os.WriteFile(verifHang, []byte("#!/bin/sh\nsleep 5\n"+strings.Repeat("x", 1024*1024)), 0o755); err != nil {
		t.Fatal(err)
	}
	pruefe("Verifikation Timeout", map[string]any{"source_path": verifHang, "verify_timeout_sec": 1})

	pruefe("Quelle ist Verzeichnis", map[string]any{"source_path": dir})
}

func TestUpdateStageVerifyFehlerMeldetTailNichtVolleAusgabe(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "diener")
	if err := os.WriteFile(target, make([]byte, 1050*1024), 0o755); err != nil {
		t.Fatal(err)
	}
	setExecutablePath(t, target)
	src := filepath.Join(dir, "quatsch")
	body := "#!/bin/sh\necho $0 " + strings.Repeat("A", 10000) + "\nexit 1\n"
	if err := os.WriteFile(src, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := UpdateStage().Handle(payloadJSON(t, map[string]any{"source_path": src}), updateStageRun())
	if err == nil {
		t.Fatal("Fehler erwartet")
	}
	msg := err.Error()
	if len(msg) > 600 {
		t.Fatalf("Fehlermeldung enthaelt nicht nur den Tail (%d Zeichen): %s...", len(msg), msg[:120])
	}
}

// TestUpdateStageEXDEVCrossMount probiert die Cross-Filesystem-Situation
// real: Quelle in /dev/shm (tmpfs), Ziel im Test-TempDir. Gibt es keinen
// zweiten Dateisystem-Namespace, SKIP mit Grund.
func TestUpdateStageEXDEVCrossMount(t *testing.T) {
	dir := t.TempDir()
	if dev, err := os.Stat("/dev/shm"); err != nil || !dev.IsDir() {
		t.Skip("kein /dev/shm vorhanden — kein zweites Dateisystem fuer EXDEV")
	}
	probe := filepath.Join("/dev/shm", "diener-exdev-probe")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		t.Skipf("/dev/shm nicht beschreibbar: %v", err)
	}
	defer os.Remove(probe)
	if err := os.Rename(probe, filepath.Join(dir, "probe")); err == nil {
		os.Remove(filepath.Join(dir, "probe"))
		t.Skip("Rename ueber /dev/shm -> TempDir gelang — kein zweites Dateisystem fuer EXDEV")
	} else if !errors.Is(err, syscall.EXDEV) {
		t.Skipf("Rename liefert keinen EXDEV (%v) — EXDEV hier nicht testbar", err)
	}

	target := filepath.Join(dir, "diener")
	// Vorpruefung: laesst sich auf /dev/shm ueberhaupt AUSFUEHREN?
	// (tmpfs haengt haeufig mit noexec — dann ist der EXDEV-Fall hier
	// nicht beobachtbar und der Test SKIPpt mit Grund.)
	execProbe := filepath.Join("/dev/shm", "diener-exec-probe")
	if err := os.WriteFile(execProbe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Skipf("/dev/shm nicht beschreibbar: %v", err)
	}
	defer os.Remove(execProbe)
	if err := exec.Command(execProbe).Run(); err != nil {
		t.Skipf("Ausfuehren von /dev/shm nicht moeglich (%v) — kein nutzbares zweites Dateisystem fuer EXDEV", err)
	}
	if err := os.WriteFile(target, make([]byte, 1050*1024), 0o755); err != nil {
		t.Fatal(err)
	}
	_, shaAlt, err := sha256OfFile(target)
	if err != nil {
		t.Fatal(err)
	}
	setExecutablePath(t, target)
	source, _ := fakeDienerBinary(t, "/dev/shm", "diener-quelle")
	defer os.Remove(source)

	_, err = UpdateStage().Handle(payloadJSON(t, map[string]any{"source_path": source}), updateStageRun())
	if err == nil {
		t.Fatal("EXDEV muss laut abgelehnt werden")
	}
	if !strings.Contains(err.Error(), "über Dateisysteme hinweg nicht möglich") {
		t.Fatalf("EXDEV-Fehler ohne erwarteten Text: %v", err)
	}
	// Ziel unveraendert.
	_, shaJetzt, shaErr := sha256OfFile(target)
	if shaErr != nil || shaJetzt != shaAlt {
		t.Fatalf("Ziel nach EXDEV veraendert: %v", shaErr)
	}
}

// TestUpdateStageTimeoutReal ist einechter exec-Timeout gegen die echte
// exec.Command-Pipeline (nicht nur die Grenzpruefung).
func TestUpdateStageTimeoutReal(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "diener")
	if err := os.WriteFile(target, make([]byte, 1050*1024), 0o755); err != nil {
		t.Fatal(err)
	}
	setExecutablePath(t, target)
	src := filepath.Join(dir, "slow")
	if err := os.WriteFile(src, []byte("#!/bin/sh\nsleep 30\n"+strings.Repeat("x", 1024*1024)), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := UpdateStage().Handle(payloadJSON(t, map[string]any{
		"source_path":        src,
		"verify_timeout_sec": 1,
	}), updateStageRun())
	if err == nil {
		t.Fatal("Timeout muss laut fehlschlagen")
	}
	if _, _, shaErr := sha256OfFile(target + ".vorher"); !errors.Is(shaErr, os.ErrNotExist) {
		t.Fatalf(".vorher darf bei Verifikationsfehler nicht entstehen: %v", shaErr)
	}
}

// TestUpdateStageVorherVerzeichnisLaut: ist .vorher ein Verzeichnis,
// lehnt die Cap laut ab, BEVOR der Rename-Tanz beginnt — Quelle und
// Binary-Pfad bleiben unangetastet.
func TestUpdateStageVorherVerzeichnisLaut(t *testing.T) {
	dir := t.TempDir()
	quelle, _ := fakeDienerBinary(t, dir, "neu")
	pfad := filepath.Join(dir, "diener")
	if _, err := os.Create(pfad); err != nil {
		t.Fatalf("Fake-Binary: %v", err)
	}
	// .vorher als NICHT-leeres Verzeichnis: laute Ablehnung erwartet.
	vorher := pfad + ".vorher"
	if err := os.MkdirAll(filepath.Join(vorher, "hindernis"), 0o755); err != nil {
		t.Fatalf("Hindernis: %v", err)
	}
	setExecutablePath(t, pfad)
	_, err := UpdateStage().Handle(payloadJSON(t, map[string]any{
		"source_path": quelle,
	}), updateStageRun())
	if err == nil {
		t.Fatalf("Fehler erwartet (.vorher ist Verzeichnis)")
	}
	if !strings.Contains(err.Error(), "Verzeichnis") {
		t.Errorf("Meldung nennt das Hindernis nicht: %v", err)
	}
	if _, err := os.Stat(quelle); err != nil {
		t.Errorf("Quelle nach Fehler verloren: %v", err)
	}
	if _, err := os.Stat(pfad); err != nil {
		t.Errorf("Binary-Pfad unangetastet erwartet: %v", err)
	}
}

// TestSweepOldVorher: .vorher-Reste (die gesicherte ALTE Version)
// werden beim Daemon-Start geraeumt — auf Windows ist ein Loeschen des
// gerade beendeten Binary erst jetzt sicher moeglich. Die
// Zwischenstufe .vorher.neu ist die Quelle des Auftraggebers und bleibt
// unangetastet.
func TestSweepOldVorher(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"diener.vorher", "diener-alt.exe.vorher", "x.vorher", "quelle.vorher.neu", "diener.exe"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := SweepOldVorher(dir)
	want := []string{"diener-alt.exe.vorher", "diener.vorher", "x.vorher"}
	if len(got) != len(want) {
		t.Fatalf("SweepOldVorher = %v, wollen %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SweepOldVorher = %v, wollen sortiert %v", got, want)
		}
	}
	for _, n := range want {
		if _, err := os.Lstat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s musste geloescht sein", n)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "quelle.vorher.neu")); err != nil {
		t.Error(".vorher.neu (Quelle des Auftraggebers) darf nicht geloescht werden")
	}
	if _, err := os.Lstat(filepath.Join(dir, "diener.exe")); err != nil {
		t.Error("das laufende Binary darf nicht angefasst werden")
	}
}
