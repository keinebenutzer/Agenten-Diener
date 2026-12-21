// Package inbox ist der signierte Drop-Eingang des Agenten-Dieners.
//
// Jede Datei in <base>/inbox/ ist ein signierter Umschlag (drop.Envelope).
// IngestOnce verarbeitet alle regulären Dateien (nach Name sortiert):
// Lesen mit hartem Deckel -> Umschlag parsen -> drop.Verify (Signatur,
// Zeitfenster, Ziel-Diener) -> Job-Spec parsen -> Capability-Registrierung
// und Payload-Validate -> CreateJobIdempotent -> Datei atomar nach
// <base>/queue/ingested/ verschieben (<job_id>.json bzw.
// dupe-<job_id>-<name>.json). Jede Ablehnung verschiebt die Originaldatei
// nach <base>/inbox/rejected/ und schreibt eine Schwesterdatei
// <name>.grund.txt mit dem konkreten Grund.
//
// Grundsätze:
//   - Laute Fehler: jede Ablehnung nennt den konkreten Grund.
//   - Atomic Moves: Verschieben läuft per os.Rename (gleiches Dateisystem).
//   - Keine Datei geht verloren: jede Datei endet in rejected/ oder
//     ingested/; ein Move-Fehler ist ein lauter Fehler.
//   - Crashfenster: eine Datei in queue/ingested/ IST der Annahmebeleg.
//     Reconcile prüft ingested/ gegen den Store und reiht fehlende Jobs
//     neu ein — mit übergroßem Zeitfenster, damit ein korrekter, aber
//     alter Umschlag nicht mehr am Zeitfenster scheitert.
package inbox

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"agenten-diener/internal/canonical"
	"agenten-diener/internal/drop"
	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/store"
	"agenten-diener/internal/ulid"
)

const (
	// debounceDelay buendelt mehrere fsnotify-Ereignisse (z. B. Anlegen
	// + Schreiben) zu einem einzigen IngestOnce-Lauf.
	debounceDelay = 100 * time.Millisecond

	// rescanInterval ist der periodische Nachlauf-Scan als Fallback,
	// falls fsnotify ein Ereignis verliert.
	rescanInterval = 5 * time.Second

	// reconcileWindow ist das Zeitfenster fuer Reconcile. Wahl (wie im
	// Task gefordert dokumentiert): drop.Verify hat kein Flag, um das
	// Zeitfenster zu ueberspringen; deshalb laeuft Reconcile mit 100
	// Jahren — ein korrekter, aber alter Umschlag aus queue/ingested/
	// (Annahmebeleg) scheitert damit nie mehr am Zeitfenster. Signatur,
	// Schluessel und Ziel-Diener bleiben voll geprueft.
	reconcileWindow = 100 * 365 * 24 * time.Hour

	// reconcileInterval ist der periodische Crashfenster-Abgleich:
	// Reconcile laeuft nicht nur einmal beim Start, sondern dauerhaft
	// im Run-Loop mit, damit ein spaeter discovered Annahmebeleg (z. B.
	// nach erneutem Crash) nicht bis zum Prozess-Ende wartet.
	reconcileInterval = 30 * time.Second

	// envelopeSlack ist der Slack ueber der Base64-Expansion: der
	// Umschlag bettet den Payload als Base64 ein (Faktor 4/3) plus
	// JSON-Rahmen, key_id und Signatur.
	envelopeSlack = 64 << 10
)

// Inbox verarbeitet signierte Umschlaege aus inbox/ und gleicht
// queue/ingested/ gegen den Store ab (Crashfenster).
type Inbox struct {
	mu          sync.Mutex
	base        string
	inboxDir    string
	rejectedDir string
	ingestedDir string
	st          *store.Store
	reg         *registry.Registry
	j           *journal.Journal
	lookupKey   func(string) (ed25519.PublicKey, error)
	dienerID    string
	window      time.Duration
	maxBytes    int
}

// New legt die Verzeichnis-Layout an (<base>/inbox/, <base>/inbox/rejected/,
// <base>/queue/ingested/) und liefert die Inbox. Ein nicht anlegbares
// Verzeichnis ist ein lauter Abbruch (Panic) — die Inbox ohne Layout waere
// ein stiller Verlierer.
func New(base string, st *store.Store, reg *registry.Registry, j *journal.Journal, lookupKey func(string) (ed25519.PublicKey, error), dienerID string, windowSec, maxBytes int) *Inbox {
	if st == nil || reg == nil || j == nil || lookupKey == nil {
		panic("inbox.New: store, registry, journal und lookupKey duerfen nicht nil sein")
	}
	if windowSec <= 0 || maxBytes <= 0 {
		panic(fmt.Sprintf("inbox.New: window_sec=%d und max_bytes=%d muessen > 0 sein", windowSec, maxBytes))
	}
	ib := &Inbox{
		base:        base,
		inboxDir:    filepath.Join(base, "inbox"),
		rejectedDir: filepath.Join(base, "inbox", "rejected"),
		ingestedDir: filepath.Join(base, "queue", "ingested"),
		st:          st,
		reg:         reg,
		j:           j,
		lookupKey:   lookupKey,
		dienerID:    dienerID,
		window:      time.Duration(windowSec) * time.Second,
		maxBytes:    maxBytes,
	}
	for _, dir := range []string{ib.inboxDir, ib.rejectedDir, ib.ingestedDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			panic(fmt.Sprintf("inbox: Verzeichnis %q nicht anlegbar: %v", dir, err))
		}
	}
	return ib
}

// IngestOnce verarbeitet alle regulären Dateien in inbox/ (nach Name
// sortiert). Pro Datei-Problem wird die Datei nach inbox/rejected/
// verschoben (inkl. .grund.txt); Only strukturelle Fehler (Verzeichnis,
// Store, Move, Journal) werden als Fehler zurueckgegeben.
func (ib *Inbox) IngestOnce() error {
	ib.mu.Lock()
	defer ib.mu.Unlock()
	return ib.scanDir(ib.inboxDir, ib.window, false)
}

// Reconcile gleicht queue/ingested/ gegen den Store ab: Fehlt der Job zu
// einem Annahmebeleg, wird er neu eingereiht (mit reconcileWindow statt
// dem normalen Zeitfenster — die Datei selbst ist der Beleg). Eine
// unbrauchbare Beleg-Datei wird NICHT nach rejected/ verschoben (der Beleg
// bleibt liegen), sondern ist ein lauter Fehler.
func (ib *Inbox) Reconcile() error {
	ib.mu.Lock()
	defer ib.mu.Unlock()
	return ib.scanDir(ib.ingestedDir, reconcileWindow, true)
}

// scanDir verarbeitet alle regulären Dateien eines Verzeichnisses, nach
// Name sortiert. srcIngested=true bedeutet: die Dateien stammen aus
// queue/ingested/ (Reconcile-Modus) und bleiben dort liegen.
//
// Robustheit (Fix-Runde 1): Ein einzelner unbrauchbarer Umschlag bricht
// den Lauf NICHT ab — pro Datei wird der Fehler gesammelt und der Lauf
// geht weiter. Sonst blockierte eine einzige kaputte Beleg-Datei im
// Reconcile alle alphabetischspaeter folgenden Annahmebelege fuer die
// gesamte Prozesslebensdauer. Am Ende wird ein lauter Sammel-Fehler mit
// der Anzahl und den Dateinamen zurueckgegeben.
func (ib *Inbox) scanDir(dir string, window time.Duration, srcIngested bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("inbox: Verzeichnis %q nicht lesbar: %w", dir, err)
	}
	names := []string{}
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	failures := []string{}
	for _, name := range names {
		if err := ib.processEnvelope(filepath.Join(dir, name), name, window, srcIngested); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", name, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("inbox: %d von %d Dateien in %q fehlgeschlagen: %s",
			len(failures), len(names), dir, strings.Join(failures, "; "))
	}
	return nil
}

// jobSpec ist das Job-Spec innerhalb des signierten Payloads. Die drei
// drop-Claims (request_id, target_diener_id, issued_at) stehen imselben
// JSON wie das Job-Spec.
type jobSpec struct {
	RequestID      string          `json:"request_id"`
	TargetDienerID string          `json:"target_diener_id"`
	IssuedAt       string          `json:"issued_at"`
	Capability     string          `json:"capability"`
	ClientRef      string          `json:"client_ref"`
	Origin         *jobOrigin      `json:"origin"`
	Payload        json.RawMessage `json:"payload"`
}

type jobOrigin struct {
	InstanceID string `json:"instance_id"`
	Project    string `json:"project"`
}

// processEnvelope ist die komplette Entscheidungsprozedur fuer einen
// Umschlag. Ablehnungen werden innerhalb behandelt (Datei -> rejected/),
// zurueckgegeben werden nur strukturelle Fehler. actorID bleibt "unknown",
// bis die Identitaet (Agent zum key_id) gesichert ist.
func (ib *Inbox) processEnvelope(srcPath, name string, window time.Duration, srcIngested bool) error {
	actorID := "unknown"
	// rejectFile verschiebt die Originaldatei nach rejected/ und
	// protokolliert die Ablehnung laut; im Reconcile-Modus bleibt der
	// Beleg stattdessen liegen (nur lauter Fehler).
	rejectFile := func(jobID string, reason error) error {
		if srcIngested {
			return fmt.Errorf("inbox: Beleg-Datei queue/ingested/%s unbrauchbar — Datei bleibt liegen, Grund: %w", name, reason)
		}
		// Fix-Runde 1 (M-1): Namens-Kollision in rejected/ darf keinen
		// frueheren Beweis ueberschreiben. Existiert das Ziel schon
		// (Datei ODER grund.txt), haengt ein Zaehlsuffix (-2, -3, ...)
		// an sowohl die Datei als auch ihre grund-Schwesterdatei.
		dst := ib.uniqueRejectPath(name)
		if err := os.Rename(srcPath, dst); err != nil {
			return fmt.Errorf("inbox: abgelehnte Datei %q kann nicht nach %q verschoben werden: %w", srcPath, dst, err)
		}
		grundPath := dst + ".grund.txt"
		grund := fmt.Sprintf("Abgelehnt: %s\nGrund: %v\n", time.Now().Format(time.RFC3339), reason)
		if err := os.WriteFile(grundPath, []byte(grund), 0o644); err != nil {
			return fmt.Errorf("inbox: Grund-Datei %q nicht schreibbar: %w", grundPath, err)
		}
		return ib.journalAppend(journal.Event{
			Kind:    "ingest",
			ActorID: actorID,
			JobID:   jobID,
			Detail:  fmt.Sprintf("Umschlag %s abgelehnt: %v", filepath.Base(dst), reason),
		})
	}

	// (1) Lesen mit hartem Deckel (Base64-Expansion + Slack).
	raw, err := readCapped(srcPath, ib.maxBytes*4/3+envelopeSlack)
	if err != nil {
		return rejectFile("", err)
	}

	// (2) Als Umschlag parsen.
	env, err := parseEnvelope(raw)
	if err != nil {
		return rejectFile("", err)
	}

	// (3) Signatur, Zeitfenster, Ziel-Diener pruefen.
	payload, err := drop.Verify(env, ib.lookupKey, ib.dienerID, time.Now(), window, ib.maxBytes)
	if err != nil {
		return rejectFile("", err)
	}

	// (4) Job-Spec parsen.
	spec, err := parseJobSpec(payload)
	if err != nil {
		return rejectFile("", err)
	}

	// (5) Faehigkeit muss registriert sein und den Payload bestätigen.
	capability, ok := ib.reg.Lookup(spec.Capability)
	if !ok {
		return rejectFile("", fmt.Errorf("capability %q ist nicht registriert", spec.Capability))
	}
	if err := capability.Validate(spec.Payload); err != nil {
		return rejectFile("", fmt.Errorf("capability %q lehnt den Payload ab: %w", spec.Capability, err))
	}

	// (6) Identitaet: Agent zum key_id des Umschlags.
	agent, err := ib.st.AgentByKeyID(env.KeyID)
	if err != nil {
		return rejectFile("", fmt.Errorf("key_id %q: %w", env.KeyID, err))
	}
	actorID = agent.AgentID

	// (7) Payload und Origin kanonisch machen.
	payloadJSON, err := canonicalJSON(spec.Payload)
	if err != nil {
		return rejectFile("", fmt.Errorf("Payload ist nicht kanonisierbar: %w", err))
	}
	originJSON := ""
	if spec.Origin != nil {
		ob, err := json.Marshal(spec.Origin)
		if err != nil {
			return rejectFile("", fmt.Errorf("origin ist nicht serialisierbar: %w", err))
		}
		originJSONb, err := canonicalJSON(ob)
		if err != nil {
			return rejectFile("", fmt.Errorf("origin ist nicht kanonisierbar: %w", err))
		}
		originJSON = string(originJSONb)
	}

	// (8) Idempotent einreihen.
	jobID := ulid.New()
	rec := &store.JobRecord{
		JobID:       jobID,
		AgentID:     agent.AgentID,
		RequestID:   spec.RequestID,
		ClientRef:   spec.ClientRef,
		Capability:  spec.Capability,
		OriginJSON:  originJSON,
		PayloadJSON: string(payloadJSON),
		State:       "queued",
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	gotID, existed, conflict, err := ib.st.CreateJobIdempotent(rec, string(payloadJSON))
	if err != nil {
		return fmt.Errorf("inbox: Job %s/%s kann nicht angelegt werden: %w", agent.AgentID, spec.RequestID, err)
	}
	if conflict {
		return rejectFile(gotID, fmt.Errorf("Konflikt: (agent_id=%q, request_id=%q) existiert bereits mit anderem Payload — die erste Zeile bleibt unangetastet", agent.AgentID, spec.RequestID))
	}

	// (9) Datei-Ablage: im Reconcile-Modus bleibt der Beleg liegen.
	if srcIngested {
		if existed {
			return nil // Job ist schon im Store: nichts zu tun.
		}
		return ib.journalAppend(journal.Event{
			Kind:    "ingest",
			ActorID: actorID,
			JobID:   gotID,
			Detail:  fmt.Sprintf("Crashfenster: Job %s aus queue/ingested/%s nachgetragen (capability=%s, anfrage=%s)", gotID, name, spec.Capability, spec.RequestID),
		})
	}
	if existed {
		if err := ib.moveToIngested(srcPath, "dupe-"+gotID+"-"+name); err != nil {
			return err
		}
		return ib.journalAppend(journal.Event{
			Kind:    "ingest",
			ActorID: actorID,
			JobID:   gotID,
			Detail:  fmt.Sprintf("Duplikat von %s erkannt: Job %s existiert bereits — Datei als dupe abgelegt", name, gotID),
		})
	}
	if err := ib.moveToIngested(srcPath, gotID+".json"); err != nil {
		return err
	}
	return ib.journalAppend(journal.Event{
		Kind:    "ingest",
		ActorID: actorID,
		JobID:   gotID,
		Detail:  fmt.Sprintf("Job %s eingereiht: capability=%s anfrage=%s agent=%s", gotID, spec.Capability, spec.RequestID, agent.AgentID),
	})
}

// readCapped liest eine Datei mit hartem Deckel; darueber liegt ein
// lauter Fehler (kein Teillesen, keine Ueberraschung).
func readCapped(path string, cap int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("Datei %q ist nicht oeffnetbar: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(cap)+1))
	if err != nil {
		return nil, fmt.Errorf("Datei %q ist nicht lesbar: %w", path, err)
	}
	if len(data) > cap {
		return nil, fmt.Errorf("Datei ist %d Bytes gross, erlaubte Lesegrenze ist %d Bytes — Datei zu gross", len(data), cap)
	}
	return data, nil
}

// parseEnvelope dekodiert den Umschlag; Plain-JSON ohne die drei
// Umschlag-Felder ist "kein gueltiger Umschlag" und wird laut abgelehnt.
func parseEnvelope(raw []byte) (drop.Envelope, error) {
	var env drop.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return env, fmt.Errorf("kein gueltiger Umschlag (Datei ist kein gueltiges JSON): %w", err)
	}
	if env.KeyID == "" || env.PayloadB64 == "" || env.SignatureB64 == "" {
		return env, errors.New("kein gueltiger Umschlag: felder key_id, payload_b64 und signature_b64 muessen gefuellt sein")
	}
	return env, nil
}

// parseJobSpec dekodiert das Job-Spec strikt: unbekannte Felder sind ein
// lauter Fehler, damit Tippfehler nicht still ignoriert werden.
func parseJobSpec(payload []byte) (jobSpec, error) {
	var spec jobSpec
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return spec, fmt.Errorf("Umschlag-Payload ist kein gueltiges Job-Spec: %w", err)
	}
	if spec.RequestID == "" {
		return spec, errors.New("Job-Spec-Feld request_id fehlt oder ist leer")
	}
	if spec.Capability == "" {
		return spec, errors.New("Job-Spec-Feld capability fehlt oder ist leer")
	}
	if len(spec.Payload) == 0 {
		return spec, errors.New("Job-Spec-Feld payload fehlt")
	}
	return spec, nil
}

// canonicalJSON macht ein JSON-Dokument kanonisch: Schluessel sortiert,
// Zahlen exakt erhalten (UseNumber). Zwei logisch gleiche Payloads mit
// anderer Schluesselreihenfolge ergeben so denselben Canonical-String.
// Die Implementierung liegt in internal/canonical, damit API und Inbox
// guaranteed dieselbe Form verwenden (Idempotenz-Schlussel).
func canonicalJSON(raw []byte) ([]byte, error) {
	return canonical.JSON(raw)
}

// moveToIngested verschiebt eine Datei atomar nach queue/ingested/.
func (ib *Inbox) moveToIngested(srcPath, dstName string) error {
	dst := filepath.Join(ib.ingestedDir, dstName)
	if err := os.Rename(srcPath, dst); err != nil {
		return fmt.Errorf("inbox: %q kann nicht nach %q verschoben werden: %w", srcPath, dst, err)
	}
	return nil
}

// uniqueRejectPath liefert einen Zielpfad in rejected/, der weder die
// Datei selbst noch ihre grund.txt-Schwesterdatei ueberschreibt. Existiert
// schon <name> (oder <name>.grund.txt), wird ein Zaehlsuffix angehaengt:
// <stem>-2<ext> bzw. <stem>-3<ext>, bis beide Pfade frei sind. So bleibt
// bei Namens-Kollisionen jeder fruehere Beweis (Datei + Grund)
// unangetastet erhalten.
func (ib *Inbox) uniqueRejectPath(name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	cand := filepath.Join(ib.rejectedDir, name)
	for i := 2; ib.pathTaken(cand) || ib.pathTaken(cand+".grund.txt"); i++ {
		cand = filepath.Join(ib.rejectedDir, fmt.Sprintf("%s-%d%s", stem, i, ext))
	}
	return cand
}

// pathTaken meldet true, wenn der Pfad als Datei existiert.
func (ib *Inbox) pathTaken(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// journalAppend haengt ein Event an, meldet Fehler laut.
func (ib *Inbox) journalAppend(e journal.Event) error {
	if err := ib.j.Append(e); err != nil {
		return fmt.Errorf("inbox: Journal-Event kind=%q ist nicht schreibbar: %w", e.Kind, err)
	}
	return nil
}

// Run startet den Watcher: initialer Reconcile + IngestOnce, danach
// fsnotify auf inbox/ (debounced), periodischer Rescan alle 5 s als
// Fallback und periodischer Reconcile alle 30 s (Crashfenster-Abgleich
// laeuft dauerhaft, nicht nur einmal beim Start). Run blockiert, bis ctx
// abgebrochen wird.
func (ib *Inbox) Run(ctx context.Context) {
	if err := ib.Reconcile(); err != nil {
		fmt.Fprintf(os.Stderr, "inbox: Reconcile beim Start fehlgeschlagen: %v\n", err)
	}
	if err := ib.IngestOnce(); err != nil {
		fmt.Fprintf(os.Stderr, "inbox: IngestOnce beim Start fehlgeschlagen: %v\n", err)
	}

	// fsnotify-Watcher auf inbox/. Schlaegt die Einrichtung fehl, laeuft
	// der periodische Rescan trotzdem weiter.
	var events chan fsnotify.Event
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		fmt.Fprintf(os.Stderr, "inbox: fsnotify-Watcher ist nicht startbar: %v\n", err)
	} else {
		defer watcher.Close()
		if aerr := watcher.Add(ib.inboxDir); aerr != nil {
			fmt.Fprintf(os.Stderr, "inbox: Verzeichnis %q ist nicht ueberwachbar: %v\n", ib.inboxDir, aerr)
		} else {
			events = make(chan fsnotify.Event, 256)
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case ev, ok := <-watcher.Events:
						if !ok {
							return
						}
						select {
						case events <- ev:
						case <-ctx.Done():
							return
						}
					case err, ok := <-watcher.Errors:
						if !ok {
							return
						}
						fmt.Fprintf(os.Stderr, "inbox: fsnotify-Fehler: %v\n", err)
					}
				}
			}()
		}
	}

	ticker := time.NewTicker(rescanInterval)
	defer ticker.Stop()
	reconcileTicker := time.NewTicker(reconcileInterval)
	defer reconcileTicker.Stop()
	debounce := time.NewTimer(debounceDelay)
	debounce.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write) != 0 {
				if !debounce.Stop() {
					select {
					case <-debounce.C:
					default:
					}
				}
				debounce.Reset(debounceDelay)
			}
		case <-debounce.C:
			if err := ib.IngestOnce(); err != nil {
				fmt.Fprintf(os.Stderr, "inbox: IngestOnce (Watcher) fehlgeschlagen: %v\n", err)
			}
		case <-ticker.C:
			if err := ib.IngestOnce(); err != nil {
				fmt.Fprintf(os.Stderr, "inbox: IngestOnce (Rescan) fehlgeschlagen: %v\n", err)
			}
		case <-reconcileTicker.C:
			if err := ib.Reconcile(); err != nil {
				fmt.Fprintf(os.Stderr, "inbox: Reconcile (periodisch) fehlgeschlagen: %v\n", err)
			}
		}
	}
}
