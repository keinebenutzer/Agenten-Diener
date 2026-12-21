package caps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"agenten-diener/internal/registry"
)

// updateStageRenameMu serialisiert den Drei-Rename-Tanz paketweit, damit
// zwei parallele update_stage-Jobs (max_concurrency>1) nicht dieselben
// .vorher/.vorher.neu-Namen interleaven.
var updateStageRenameMu sync.Mutex

// update_stage (Task 19): Binary-Austausch mit Verifikation und Rueckweg
// ueber <pfad>.vorher. Der Diener fuehrt die neue Quelle ZUERST als
// Verifikation aus (Exit 0 verlangt); erst dann sichert er die aktuelle
// Version nach .vorher und benennt die Quelle an deren Stelle. Jeder
// Fehler bricht laut ab, bevor der Austausch passiert — Jobs, die
// laufen, bleiben unberuehrt (der alte Inode laeuft weiter), und es gibt
// bewusst KEINEN Auto-Restart: der naechste Schritt ist self_restart.
// Der Rueckweg ist derselbe Mechanismus: update_stage mit
// source_path=<pfad>.vorher stellt die alte Version wieder her.

// updateStageExecutablePath liefert den Pfad des laufenden Binarys
// (Default: os.Executable); Package-Variable, damit Tests den Pfad auf
// einen Fake im t.TempDir() zeigen lassen koennen.
var updateStageExecutablePath = os.Executable

// updateStageMinGroesse ist die Mindestgroesse fuer die Quelle (1 MB):
// ein echtes, gelinktes Binary — keine versehentlich geschobene
// Textdatei oder ein halber Download.
const updateStageMinGroesse = 1024 * 1024

// updateStageTailLaenge ist die maximale Laenge der Verifikations-Ausgabe
// im Detail: nur der Tail, niemals die volle Ausgabe.
const updateStageTailLaenge = 200

// updateStagePayload ist die Payload von update_stage.
type updateStagePayload struct {
	SourcePath       string   `json:"source_path"`
	VerifyArgs       []string `json:"verify_args"`
	VerifyTimeoutSec *int     `json:"verify_timeout_sec"`
}

// parseUpdateStagePayload dekodiert strikt: unbekannte Felder sind ein
// lauter Fehler, damit Tippfehler nicht still ignoriert werden.
func parseUpdateStagePayload(raw json.RawMessage) (updateStagePayload, error) {
	var p updateStagePayload
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("payload ungueltig: %w", err)
	}
	return p, nil
}

// validateUpdateStagePayload prueft source_path (Pflicht) und
// verify_timeout_sec (nil = Default 10, sonst 1..60). Alles andere
// (regulaere Datei, Groesse, Verifikation) passiert erst im Handle —
// dort gehoert die Pruefung der echten Datei hin.
func validateUpdateStagePayload(p updateStagePayload) error {
	if strings.TrimSpace(p.SourcePath) == "" {
		return fmt.Errorf("source_path ist erforderlich — der Pfad zur neuen Binary")
	}
	if p.VerifyTimeoutSec != nil {
		n := *p.VerifyTimeoutSec
		if n < 1 || n > 60 {
			return fmt.Errorf("verify_timeout_sec=%d abgelehnt — erlaubt ist 1..60 (Default 10, wenn nicht gesetzt)", n)
		}
	}
	return nil
}

// updateStageTail liefert die letzten updateStageTailLaenge Bytes einer
// Ausgabe (rune-sicher — nicht mitten in einem UTF-8-Zeichen
// abschneiden), mit Prefix wenn gekuerzt.
func updateStageTail(s string) string {
	if len(s) <= updateStageTailLaenge {
		return s
	}
	tail := s[len(s)-updateStageTailLaenge:]
	// UTF-8-Startbyte nach vorne ruecken, bis die Sequenz gueltig beginnt.
	for len(tail) > 0 && tail[0] >= 0x80 && tail[0] < 0xC0 {
		tail = tail[1:]
	}
	return "…" + tail
}

// updateStageVerify fuehrt die Quelle mit verify_args aus (Timeout
// verify_timeout_sec) und verlangt Exit 0. stdout/stderr landen NICHT
// im Ergebnis — nur der Tail 200 Bytes geht in die Detail-Fehlermeldung.
func updateStageVerify(sourcePath string, args []string, timeoutSec int) (string, error) {
	if len(args) == 0 {
		args = []string{"--help"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sourcePath, args...)
	// WaitDelay: haengt ein Kindprozess auf der Pipe (etwa ein mit exec
	// gestarteter Sleep, den das Kill des Shells nicht erreicht), wuerde
	// CombinedOutput sonst bis zum Pipe-EOF warten. WaitDelay schliesst
	// die Pipes nach Ablauf erzwungen — das Timeout ist wirklich ein
	// Timeout, nicht ein Haenger.
	cmd.WaitDelay = time.Duration(timeoutSec) * time.Second
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), nil
	}
	exit := ""
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		exit = fmt.Sprintf(" (Exit %d)", ee.ExitCode())
	}
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("verifikation ueberschritt das Timeout von %d s%s; Ausgabe-Tail: %q", timeoutSec, exit, updateStageTail(string(out)))
	}
	return string(out), fmt.Errorf("verifikation fehlgeschlagen%s; Ausgabe-Tail: %q", exit, updateStageTail(string(out)))
}

// UpdateStage liefert die Faehigkeit "update_stage".
func UpdateStage() *registry.Capability {
	return &registry.Capability{
		Name:       "update_stage",
		SchemaJSON: `{"type":"object","name":"update_stage","description":"Tauscht das laufende Diener-Binary aus: verifiziert die Quelle zuerst (Ausfuehrung mit Exit 0), sichert die aktuelle Version nach <pfad>.vorher und benennt die Quelle an deren Stelle. Laufende Jobs laufen auf dem alten Inode weiter; kein Auto-Restart — naechster Schritt ist self_restart. Rueckweg: update_stage mit source_path=<pfad>.vorher.","fields":{"source_path":"erforderlich; Pfad zur neuen Binary (regulaere Datei, mindestens 1 MB, liegt auf demselben Dateisystem wie das Ziel)","verify_args":"optional; Argumente fuer die Verifikations-Ausfuehrung, Default [\"--help\"]","verify_timeout_sec":"optional; 1..60, Default 10; Timeout der Verifikation"}}`,
		Validate: func(raw json.RawMessage) error {
			p, err := parseUpdateStagePayload(raw)
			if err != nil {
				return err
			}
			return validateUpdateStagePayload(p)
		},
		Handle: func(raw json.RawMessage, run registry.RunCtx) (*registry.Result, error) {
			p, err := parseUpdateStagePayload(raw)
			if err != nil {
				return nil, err
			}
			if err := validateUpdateStagePayload(p); err != nil {
				return nil, err
			}

			// Schritt 1: Quelle ist eine regulaere Datei (lstat — kein
			// Symlink-Trick), mindestens 1 MB.
			fi, err := os.Lstat(p.SourcePath)
			if err != nil {
				return nil, fmt.Errorf("quelle %q nicht auffindbar: %w", p.SourcePath, err)
			}
			if !fi.Mode().IsRegular() {
				return nil, fmt.Errorf("quelle %q ist keine regulaere Datei (Modus %v)", p.SourcePath, fi.Mode())
			}
			if fi.Size() < updateStageMinGroesse {
				return nil, fmt.Errorf("quelle %q ist mit %d Byte zu klein — mindestens %d Byte (1 MB) verlangt", p.SourcePath, fi.Size(), updateStageMinGroesse)
			}

			// Schritt 2: Verifikation — die Quelle wird ausgefuehrt, Exit 0
			// verlangt. Schlaegt sie fehl, bricht alles ab, BEVOR irgendwelche
			// Dateien angefasst werden.
			timeoutSec := 10
			if p.VerifyTimeoutSec != nil {
				timeoutSec = *p.VerifyTimeoutSec
			}
			verifyArgs := p.VerifyArgs
			if len(verifyArgs) == 0 {
				verifyArgs = []string{"--help"}
			}
			verifyOut, verr := updateStageVerify(p.SourcePath, verifyArgs, timeoutSec)
			if verr != nil {
				return nil, fmt.Errorf("quelle %q hat die Verifikation nicht bestanden: %w", p.SourcePath, verr)
			}

			// Schritt 3+4: Austausch ueber DREI atomare renames auf
			// demselben Dateisystem — so ist auch der Rueckweg (Quelle ==
			// .vorher) korrekt, ohne das Rueckweg-Quellfile vorher
			// zu ueberschreiben:
			//   1. rename(source, pfad+".vorher.neu")  Quelle beiseite
			//   2. rename(pfad, pfad+".vorher")        alte Version sichern
			//   3. rename(tmp, pfad)                   neue Version aktiv
			// Der Ziel-Name wird atomar ersetzt — Jobs, die gerade laufen,
			// halten den alten Inode offen und bleiben unberuehrt. EXDEV
			// ist laute Fehlermeldung mit Handlungsanweisung; bis dahin
			// ist nichts angefasst worden.
			pfad, err := updateStageExecutablePath()
			if err != nil {
				return nil, fmt.Errorf("aktueller Binary-Pfad nicht ermittelbar: %w", err)
			}
			pfad, err = filepath.Abs(pfad)
			if err != nil {
				return nil, fmt.Errorf("aktueller Binary-Pfad nicht absoluierbar: %w", err)
			}
			_, shaAlt, err := sha256OfFile(pfad)
			if err != nil {
				return nil, fmt.Errorf("sha256 der aktuellen Version: %w", err)
			}
			vorher := pfad + ".vorher"
			if fi, ferr := os.Lstat(vorher); ferr == nil && fi.IsDir() {
				return nil, fmt.Errorf("%q ist ein Verzeichnis — als .vorher nicht ueberschreibbar", vorher)
			}
			ueberschrieben := false
			if _, ferr := os.Lstat(vorher); ferr == nil {
				ueberschrieben = true
			}
			tmp := vorher + ".neu"
			// Der Rename-Tanz ist NICHT atomar ueber alle drei Schritte; ein
			// zweiter paralleler update_stage wuerde dieselben Namen
			// interleaven. Ein paketweiter Mutex macht die Capability
			// konfig-fest (unabhaengig von max_concurrency).
			updateStageRenameMu.Lock()
			defer updateStageRenameMu.Unlock()
			if err := os.Rename(p.SourcePath, tmp); err != nil {
				if errors.Is(err, syscall.EXDEV) {
					return nil, fmt.Errorf("rename von %q nach %q: über Dateisysteme hinweg nicht möglich — Quelldatei auf dasselbe Dateisystem legen (%w)", p.SourcePath, pfad, err)
				}
				return nil, fmt.Errorf("rename von %q nach %q fehlgeschlagen: %w", p.SourcePath, pfad, err)
			}
			if err := os.Rename(pfad, vorher); err != nil {
				// Rueck primaer: Quelle zuruecklegen. Sein Fehler wird NICHT
				// verschluckt — dann ist die neue Quelle verloren und das
				// muss in die Meldung.
				if rbErr := os.Rename(tmp, p.SourcePath); rbErr != nil {
					return nil, fmt.Errorf("sichern der alten Version nach %q fehlgeschlagen: %w — RUECKFEHLER %v: Quelle %q konnte nicht zurueckgelegt werden, sie liegt noch unter %q", vorher, err, rbErr, p.SourcePath, tmp)
				}
				return nil, fmt.Errorf("sichern der alten Version nach %q fehlgeschlagen: %w (Quelle %q zurueckgelegt)", vorher, err, p.SourcePath)
			}
			if err := os.Rename(tmp, pfad); err != nil {
				// Rueck: alte Version wieder aktiv. Dessen Fehler ist der
				// kritischste Fall — Binary-Pfad sonst geloescht.
				if rbErr := os.Rename(vorher, pfad); rbErr != nil {
					return nil, fmt.Errorf("austausch auf %q fehlgeschlagen: %w — RUECKFEHLER: alte Version konnte nicht wieder aktiviert werden (%v); sie liegt unter %q, der Binary-Pfad %q existiert NICHT — sofort wiederherstellen", pfad, err, rbErr, vorher, pfad)
				}
				return nil, fmt.Errorf("austausch auf %q fehlgeschlagen: %w (alte Version ueber %q wieder aktiv)", pfad, err, vorher)
			}

			// Schritt 5: chmod 0755 und sha256 alt/neu ins Detail.
			if err := os.Chmod(pfad, 0o755); err != nil {
				return nil, fmt.Errorf("chmod 0755 auf %q fehlgeschlagen: %w", pfad, err)
			}
			_, shaNeu, err := sha256OfFile(pfad)
			if err != nil {
				return nil, fmt.Errorf("sha256 der neuen Version: %w", err)
			}

			detail, err := json.Marshal(map[string]any{
				"source_path":           p.SourcePath,
				"binary_path":           pfad,
				"vorher_path":           pfad + ".vorher",
				"vorher_ueberschrieben": ueberschrieben,
				"sha256_alt":            shaAlt,
				"sha256_neu":            shaNeu,
				"verify_args":           verifyArgs,
				"verify_timeout_sec":    timeoutSec,
				"verify_output_tail":    updateStageTail(verifyOut),
				"laufende_jobs":         "unberuehrt — der alte Inode laeuft weiter",
				"hinweis":               "kein Auto-Restart — der naechste Schritt ist self_restart; Rueckweg: update_stage mit source_path=" + pfad + ".vorher",
			})
			if err != nil {
				return nil, fmt.Errorf("detail nicht serialisierbar: %w", err)
			}
			return &registry.Result{
				ExitCode: 0,
				Status:   "done",
				Detail:   string(detail),
			}, nil
		},
	}
}
