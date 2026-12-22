// Command diener ist der Einstiegspunkt des Agenten-Diener-Daemons:
// ohne Unterbefehl laeuft der Daemon (Store, Journal, Registry mit allen
// Faehigkeiten, Inbox-Watcher, Worker-Pumpe, REST-API, SIGTERM-Handler);
// admin (add-agent, rotate-token, add-key, list) und sign (Ed25519-
// Umschlag fuer signierte Drops) bleiben Verwaltungswege; setup prueft
// die Umgebung (--check) oder installiert (--install); der shim ist
// die interne Selbst-Shim-Durchgangsstelle des cgroup2-Backends.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agenten-diener/internal/api"
	"agenten-diener/internal/caps"
	"agenten-diener/internal/config"
	"agenten-diener/internal/drop"
	"agenten-diener/internal/inbox"
	"agenten-diener/internal/journal"
	"agenten-diener/internal/registry"
	"agenten-diener/internal/setup"
	"agenten-diener/internal/store"
	"agenten-diener/internal/supervisor"
	"agenten-diener/internal/worker"
)

// Version ist die Daemon-Version; sie erscheint im Startbanner und in
// /health.
const Version = "0.1.0-dev"

func main() {
	// Selbst-Shim fuer das cgroup2-Backend (Task 7): MUSS vor jeder
	// Flag-/Config-Verarbeitung geprueft werden — der Shim-Prozess ist
	// nur Durchgangsstelle zum Job-Prozess.
	if len(os.Args) > 1 && os.Args[1] == "shim" {
		os.Exit(runShim(os.Args[2:]))
	}

	configPath := flag.String("config", "", "Pfad zur JSON-Config (Default: ~/.agenten-diener/config.json)")
	homeFlag := flag.String("home", "", "Home-Verzeichnis des Maschinenbenutzers (überschreibt $HOME)")
	flag.Parse()

	if *homeFlag != "" {
		if err := os.Setenv("HOME", *homeFlag); err != nil {
			fmt.Fprintf(os.Stderr, "diener: HOME kann nicht gesetzt werden: %v\n", err)
			os.Exit(1)
		}
	}

	if args := flag.Args(); len(args) > 0 {
		switch args[0] {
		case "admin":
			os.Exit(runAdmin(args[1:]))
		case "sign":
			os.Exit(runSign(args[1:]))
		case "setup":
			os.Exit(runSetup(args[1:]))
		default:
			fmt.Fprintf(os.Stderr, "diener: unbekannter Unterbefehl %q (erwartet: admin, sign, setup)\n", args[0])
			os.Exit(2)
		}
	}

	path := *configPath
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "diener: home nicht ermittelbar (HOME fehlt?) und kein --config gegeben: %v\n", err)
			os.Exit(1)
		}
		path = home + "/.agenten-diener/config.json"
	}

	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("agenten-diener %s\n", Version)
	fmt.Printf("config:      %s\n", path)
	fmt.Printf("port:        %d (Quelle: %s)\n", cfg.Port, cfg.PortSource)
	fmt.Printf("diener_id:   %s\n", cfg.DienerID)
	fmt.Printf("home:        %s\n", cfg.Home)
	fmt.Printf("allowed_roots: %v\n", cfg.AllowedRoots)
	fmt.Printf("max_concurrency: %d\n", cfg.MaxConcurrency)
	fmt.Printf("drop: fenster=%ds max=%d bytes\n", cfg.DropWindowSec, cfg.MaxDropBytes)
	if cfg.TLS != nil {
		fmt.Printf("tls:        an (cert: %s, key: %s)\n", cfg.TLS.Cert, cfg.TLS.Key)
	} else {
		fmt.Printf("tls:        aus (HTTP)\n")
	}
	os.Exit(runDaemon(cfg))
}

// runDaemon verdrahtet alles: Store + Journal, Supervisor-Backend (mit
// lauter Begruendung), Registry mit allen Faehigkeiten, Inbox-Watcher,
// Worker-Pumpe und REST-API. SIGTERM/SIGINT fahren den HTTP-Server
// gracefully herunter, Inbox und Worker bekommen Context-Cancel.
// Rueckgabe ist der Exit-Code.
func runDaemon(cfg *config.Config) int {
	base := filepath.Join(cfg.Home, ".agenten-diener")
	log.SetPrefix("diener: ")

	selfExe, err := os.Executable()
	if err != nil {
		log.Fatalf("FEHLER eigenes Programm kann nicht aufgeloeset werden (shim-Pfad): %v", err)
	}

	sup, backendReason, err := pickBackend(cfg, selfExe)
	if err != nil {
		log.Fatalf("FEHLER Backend-Auswahl: %v", err)
	}
	log.Printf("Backend: %s — %s", sup.Name(), backendReason)

	st, err := store.Open(filepath.Join(base, "diener.db"))
	if err != nil {
		log.Fatalf("FEHLER Store: %v", err)
	}
	defer st.Close()
	j := journal.New(filepath.Join(base, "journal.jsonl"))

	reg := registry.New()
	for _, c := range []*registry.Capability{
		caps.Exec(),
		caps.RunScript(),
		caps.FileStat(),
		caps.FileFetch(),
		caps.GPUStatus(),
		caps.JournalQuery(),
		caps.SelfRestart(),
		caps.UpdateStage(),
	} {
		if err := reg.Register(c); err != nil {
			log.Fatalf("FEHLER Registry: %v", err)
		}
	}
	log.Printf("Registry: %d Faehigkeiten bereit (%v)", len(reg.Describe()), capNames(reg))

	lookupKey := func(keyID string) (ed25519.PublicKey, error) {
		agent, err := st.AgentByKeyID(keyID)
		if err != nil {
			return nil, err
		}
		if agent.Pubkey == "" {
			return nil, fmt.Errorf("agent %q hat keinen Public-Key hinterlegt (diener admin add-key)", agent.AgentID)
		}
		raw, err := hex.DecodeString(agent.Pubkey)
		if err != nil {
			return nil, fmt.Errorf("agent %q: pubkey ist kein gueltiges Hex: %w", agent.AgentID, err)
		}
		return ed25519.PublicKey(raw), nil
	}
	ib := inbox.New(base, st, reg, j, lookupKey, cfg.DienerID, cfg.DropWindowSec, cfg.MaxDropBytes)

	for _, dir := range []string{
		filepath.Join(base, "scripts"),
		filepath.Join(base, "logs"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("FEHLER Arbeitsverzeichnis %q nicht anlegbar: %v", dir, err)
		}
	}
	runCtx := registry.RunCtx{
		Home:              cfg.Home,
		AllowedRoots:      cfg.AllowedRoots,
		ScriptsDir:        filepath.Join(base, "scripts"),
		LogDir:            filepath.Join(base, "logs"),
		Journal:           j,
		DefaultTimeoutSec: cfg.JobDefaultTimeoutSec,
	}
	w := worker.New(st, reg, sup, j, runCtx, cfg.MaxConcurrency)
	// self_restart (Task 18): der ECHTE Exit lebt hier, nicht in der
	// Capability — der Hook feuert, nachdem Outbox und Journal des
	// anfordernden Jobs geschrieben sind. systemd (Restart=always,
	// RestartSec=2) holt den Daemon zurueck.
	w.SetShutdown(func(reason string, drained int, note string) {
		log.Printf("self_restart: beende mich selbst (reason=%q drained=%d %s) — der Supervisor holt mich zurueck", reason, drained, note)
		os.Exit(0)
	})

	// Unterbrechungs-Protokoll: alte lauffaellige Jobs bereinigen und als
	// interrupted melden, bevor die Pumpe anlaeuft. Fehler hier sind laut,
	// aber nicht daemonmuendend — die Fakten stehen in Journal/Outbox.
	if err := w.Startup(); err != nil {
		log.Printf("WARNUNG Startup (Unterbrechungs-Protokoll unvollstaendig): %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go ib.Run(ctx)
	go w.Run(ctx)

	a := api.New(st, reg, w, j, Version, sup.Name(), backendReason)
	srv := &http.Server{Addr: fmt.Sprintf(":%d", cfg.Port), Handler: a.Handler()}
	// TLS (Addon, Task A): ist cfg.TLS gesetzt, lauscht der Server mit
	// ListenAndServeTLS. Cert/Key fehlen oder sind unlesbar -> LAUTER
	// Startabbruch (Exit != 0), kein stiller HTTP-Notbetrieb und kein
	// Rueckfall in die andere Richtung.
	tlsOn := cfg.TLS != nil
	if tlsOn {
		for _, p := range []string{cfg.TLS.Cert, cfg.TLS.Key} {
			if _, err := os.Stat(p); err != nil {
				log.Fatalf("FEHLER TLS: %s ist nicht lesbar: %v — tls ist in der Config gesetzt, Start bricht laut ab (kein HTTP-Notbetrieb; Behebung: \"diener setup --tls-init\" oder tls-Feld entfernen)", p, err)
			}
		}
		a.SetTLS(true)
	}
	serverErr := make(chan error, 1)
	go func() {
		var err error
		if tlsOn {
			err = srv.ListenAndServeTLS(cfg.TLS.Cert, cfg.TLS.Key)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()
	if tlsOn {
		log.Printf("HTTPS-API lauscht auf :%d (tls: cert=%s key=%s; health: GET /health, rest: /api/v1/)", cfg.Port, cfg.TLS.Cert, cfg.TLS.Key)
	} else {
		log.Printf("HTTP-API lauscht auf :%d (health: GET /health, rest: /api/v1/)", cfg.Port)
	}

	select {
	case err := <-serverErr:
		// Der Server ist von allein gestorben — lauter Abbruch, ein
		// Daemon ohne API ist ein halber Daemon.
		log.Fatalf("FEHLER HTTP-Server: %v", err)
	case <-ctx.Done():
		log.Printf("SIGTERM/SIGINT empfangen — fahre sauber herunter")
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("WARNUNG HTTP-Shutdown: %v", err)
	}
	// Inbox und Worker enden mit ctx.Done(): Worker wartet auf seine
	// laufenden Goroutinen, Inbox auf ihren Loop — beide bemerken den
	// Cancel sofort. Der Daemon endet mit Code 0.
	log.Printf("Agenten-Diener beendet (exit 0)")
	return 0
}

// capNames liefert die registrierten Faehigkeitsnamen fuer die Start-
// Zeile (alphabetisch, wie registry.Describe).
func capNames(reg *registry.Registry) []string {
	names := make([]string, 0)
	for _, c := range reg.Describe() {
		names = append(names, c.Name)
	}
	return names
}

// pickBackend waehlt das Supervisor-Backend — und begruendet die Wahl
// laut:
//   - auto: cgroup2, wenn Available(); sonst setpgid mit dem cgroup2-
//     Unverfuegbarkeits-Grund im Wortlaut.
//   - fest (cgroup2|setpgid): muss Available() sein, sonst lauter
//     Start-Abbruch — kein stiller Fallback auf ein anderes Backend.
func pickBackend(cfg *config.Config, selfExe string) (supervisor.Backend, string, error) {
	switch cfg.Backend {
	case "cgroup2":
		b := supervisor.NewCgroup2(selfExe)
		if ok, reason := b.Available(); !ok {
			return nil, "", fmt.Errorf("backend=cgroup2 ist fest konfiguriert, aber auf diesem System nicht verfuegbar: %s — Start abgebrochen (aendere backend auf \"auto\" oder \"setpgid\")", reason)
		}
		return b, "fest konfiguriert (backend=cgroup2) und verfuegbar", nil
	case "setpgid":
		b := supervisor.NewSetpgid()
		if ok, reason := b.Available(); !ok {
			return nil, "", fmt.Errorf("backend=setpgid ist fest konfiguriert, aber auf diesem System nicht verfuegbar: %s — Start abgebrochen", reason)
		}
		return b, "fest konfiguriert (backend=setpgid) und verfuegbar", nil
	default: // auto
		b := supervisor.NewCgroup2(selfExe)
		if ok, reason := b.Available(); ok {
			return b, "auto: cgroup2 ist verfuegbar — es wird gewaehlt (beweisbares Containment)", nil
		} else {
			return supervisor.NewSetpgid(), fmt.Sprintf("auto: cgroup2 ist NICHT verfuegbar (%s) — Fallback auf setpgid (kein Containment-Beweis moeglich)", reason), nil
		}
	}
}

// runAdmin dispatcht die admin-Unterbefehle; Rueckgabe ist der Exit-Code.
func runAdmin(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "diener admin: Unterbefehl fehlt (add-agent, rotate-token, add-key, list)")
		return 2
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "add-agent":
		return adminAddAgent(rest)
	case "rotate-token":
		return adminRotateToken(rest)
	case "add-key":
		return adminAddKey(rest)
	case "list":
		return adminList(rest)
	default:
		fmt.Fprintf(os.Stderr, "diener admin: unbekannter Unterbefehl %q (erwartet: add-agent, rotate-token, add-key, list)\n", sub)
		return 2
	}
}

// adminDBFlag haengt das gemeinsame --db-Flag an einen FlagSet.
func adminDBFlag(fs *flag.FlagSet) *string {
	return fs.String("db", "", "Pfad zur SQLite-DB (Default: $HOME/.agenten-diener/diener.db)")
}

// resolveDBPath liefert den DB-Pfad: --db-Wert oder Default unter $HOME.
func resolveDBPath(flagVal string) (string, error) {
	if flagVal != "" {
		return flagVal, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("HOME nicht ermittelbar und kein --db gegeben: %w", err)
	}
	return filepath.Join(home, ".agenten-diener", "diener.db"), nil
}

// newToken erzeugt 32 Zufallsbytes als 64-stelligen Hex-String.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("crypto/rand fehlgeschlagen: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// tokenHash ist der SHA-256-Hex des Klartext-Tokens — dieselbe Form,
// die internal/auth beim Vergleich erwartet. Der Klartext wird nie
// gespeichert, nur dieser Hash.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// resolveAdminToken liest einen Token aus einer Datei, trimmt das
// Whitespace an den Enden und verlangt 32..512 Zeichen. Fehlermeldungen
// enthalten nie den Token selbst.
func resolveAdminToken(pfad string) (string, bool, error) {
	raw, err := os.ReadFile(pfad)
	if err != nil {
		return "", false, fmt.Errorf("Token-Datei %q nicht lesbar: %w", pfad, err)
	}
	token := strings.TrimSpace(string(raw))
	if n := len(token); n < 32 || n > 512 {
		return "", false, fmt.Errorf("Token-Datei %q: Token hat nach Trim %d Zeichen, verlangt sind 32..512", pfad, n)
	}
	return token, true, nil
}

// adminAddAgent legt einen Agenten an, generiert seinen Token und gibt
// ihn EINMAL auf stdout aus (Warnung auf stderr). Mit --token-file wird
// stattdessen der feste Token aus der Datei verwendet (nur der Pfad
// erscheint in der Ausgabe, nie der Token selbst).
func adminAddAgent(args []string) int {
	fs := flag.NewFlagSet("admin add-agent", flag.ContinueOnError)
	agentID := fs.String("agent-id", "", "Agent-ID (Pflicht)")
	agentType := fs.String("type", "", "Agent-Typ (Pflicht)")
	host := fs.String("host", "", "Quell-Host des Agenten (Pflicht)")
	tokenFile := fs.String("token-file", "", "Datei mit festem Token (32..512 Zeichen nach Trim); statt neuem Zufalls-Token")
	dbFlag := adminDBFlag(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *agentID == "" || *agentType == "" || *host == "" {
		fmt.Fprintln(os.Stderr, "diener admin add-agent: --agent-id, --type und --host sind Pflicht")
		return 2
	}

	dbPath, err := resolveDBPath(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-agent: %v\n", err)
		return 1
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-agent: %v\n", err)
		return 1
	}
	defer st.Close()

	token, fromFile, err := resolveAdminTokenChoice(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-agent: %v\n", err)
		return 2
	}
	agent := &store.Agent{
		AgentID:    *agentID,
		AgentType:  *agentType,
		SourceHost: *host,
		TokenHash:  tokenHash(token),
		Active:     true,
	}
	if err := st.AddAgent(agent); err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-agent: %v\n", err)
		return 1
	}

	if fromFile {
		fmt.Fprintf(os.Stderr, "Token aus %s gesetzt.\n", *tokenFile)
		fmt.Fprintf(os.Stderr, "Agent %q angelegt (DB: %s).\n", *agentID, dbPath)
		return 0
	}
	fmt.Printf("Token: %s\n", token)
	fmt.Fprintf(os.Stderr, "WARNUNG: Token-*** jetzt sicher ablegen — er wird nur EINMAL angezeigt; gespeichert ist allein der SHA-256-Hash.\n")
	fmt.Fprintf(os.Stderr, "Agent %q angelegt (DB: %s).\n", *agentID, dbPath)
	return 0
}

// resolveAdminTokenChoice: ohne Datei neuer Zufalls-Token, mit Datei der
// feste Token aus resolveAdminToken.
func resolveAdminTokenChoice(tokenFile string) (string, bool, error) {
	if tokenFile == "" {
		tok, err := newToken()
		return tok, false, err
	}
	tok, _, err := resolveAdminToken(tokenFile)
	return tok, true, err
}

// adminRotateToken rotates den Token eines Agenten und gibt den neuen
// Token EINMAL auf stdout aus.
func adminRotateToken(args []string) int {
	fs := flag.NewFlagSet("admin rotate-token", flag.ContinueOnError)
	agentID := fs.String("agent-id", "", "Agent-ID (Pflicht)")
	tokenFile := fs.String("token-file", "", "Datei mit festem Token (32..512 Zeichen nach Trim); statt neuem Zufalls-Token")
	dbFlag := adminDBFlag(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *agentID == "" {
		fmt.Fprintln(os.Stderr, "diener admin rotate-token: --agent-id ist Pflicht")
		return 2
	}

	dbPath, err := resolveDBPath(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin rotate-token: %v\n", err)
		return 1
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin rotate-token: %v\n", err)
		return 1
	}
	defer st.Close()

	token, fromFile, err := resolveAdminTokenChoice(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin rotate-token: %v\n", err)
		return 2
	}
	if err := st.RotateToken(*agentID, tokenHash(token)); err != nil {
		fmt.Fprintf(os.Stderr, "diener admin rotate-token: %v\n", err)
		return 1
	}

	if fromFile {
		fmt.Fprintf(os.Stderr, "Token aus %s gesetzt.\n", *tokenFile)
		fmt.Fprintf(os.Stderr, "Token fuer Agent %q rotiert (DB: %s).\n", *agentID, dbPath)
		return 0
	}
	fmt.Printf("Token: %s\n", token)
	fmt.Fprintf(os.Stderr, "WARNUNG: Token-*** jetzt sicher ablegen — er wird nur EINMAL angezeigt; gespeichert ist allein der SHA-256-Hash.\n")
	fmt.Fprintf(os.Stderr, "Token fuer Agent %q rotiert (DB: %s).\n", *agentID, dbPath)
	return 0
}

// adminAddKey hinterlegt den Ed25519-Public-Key (64 Hex-Stellen) eines
// Agenten fuer signierte Drops.
func adminAddKey(args []string) int {
	fs := flag.NewFlagSet("admin add-key", flag.ContinueOnError)
	agentID := fs.String("agent-id", "", "Agent-ID (Pflicht)")
	keyFile := fs.String("key-file", "", "Datei mit dem Public-Key in Hex (Pflicht)")
	dbFlag := adminDBFlag(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *agentID == "" || *keyFile == "" {
		fmt.Fprintln(os.Stderr, "diener admin add-key: --agent-id und --key-file sind Pflicht")
		return 2
	}

	data, err := os.ReadFile(*keyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-key: %v\n", err)
		return 1
	}
	hexKey := strings.TrimSpace(string(data))
	if len(hexKey) != 2*ed25519.PublicKeySize {
		fmt.Fprintf(os.Stderr, "diener admin add-key: %s muss genau %d Hex-Stellen (32 Bytes Ed25519-Public-Key) enthalten, hat %d\n", *keyFile, 2*ed25519.PublicKeySize, len(hexKey))
		return 1
	}
	if _, err := hex.DecodeString(hexKey); err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-key: %s ist kein gueltiges Hex: %v\n", *keyFile, err)
		return 1
	}

	dbPath, err := resolveDBPath(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-key: %v\n", err)
		return 1
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-key: %v\n", err)
		return 1
	}
	defer st.Close()

	if err := st.SetAgentPubkey(*agentID, hexKey); err != nil {
		fmt.Fprintf(os.Stderr, "diener admin add-key: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "Public-Key fuer Agent %q hinterlegt (key_id = %q, DB: %s).\n", *agentID, *agentID, dbPath)
	return 0
}

// adminList listet alle Agenten OHNE Token-Hash.
func adminList(args []string) int {
	fs := flag.NewFlagSet("admin list", flag.ContinueOnError)
	dbFlag := adminDBFlag(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	dbPath, err := resolveDBPath(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin list: %v\n", err)
		return 1
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin list: %v\n", err)
		return 1
	}
	defer st.Close()

	agents, err := st.ListAgents()
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener admin list: %v\n", err)
		return 1
	}
	if len(agents) == 0 {
		fmt.Println("(keine Agenten)")
		return 0
	}
	fmt.Printf("%-20s %-10s %-15s %-20s %-6s %s\n", "AGENT_ID", "TYPE", "HOST", "KEY_ID", "ACTIVE", "LAST_SEEN")
	for _, a := range agents {
		fmt.Printf("%-20s %-10s %-15s %-20s %-6t %s\n", a.AgentID, a.AgentType, a.SourceHost, a.KeyID, a.Active, a.LastSeen)
	}
	return 0
}

// runSetup ist der setup-Unterbefehl (Task 14): ohne Flag --check
// (read-only Umgebungspruefung, funktioniert auch ohne gueltige Config
// ueber Defaults), mit --install die explizite Installation ohne
// versteckte Ketten. Rueckgabe ist der Exit-Code.
func runSetup(args []string) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.Bool("check", true, "Umgebungspruefung (read-only, Default)")
	install := fs.Bool("install", false, "Installation ausfuehren (nur explizit)")
	tlsInit := fs.Bool("tls-init", false, "TLS-Materialien erzeugen/erneuern (CA + Server-Zertifikat) und tls-Feld in die Config schreiben")
	yes := fs.Bool("yes", false, "Nicht-interaktiv: Fragen mit dem Default beantworten (TLS = N)")
	configPath := fs.String("config", "", "Pfad zur JSON-Config (Default: ~/.agenten-diener/config.json)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	path := *configPath
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "diener setup: home nicht ermittelbar (HOME fehlt?) und kein --config gegeben: %v\n", err)
			return 1
		}
		path = home + "/.agenten-diener/config.json"
	}

	// --check muss auch OHNE gueltige Config laufen: Defaults + lauter
	// Hinweis, dass die Config fehlt/ungueltig ist.
	cfg, cfgErr := config.Load(path)
	if cfgErr != nil {
		cfg = config.Defaults()
		fmt.Fprintf(os.Stderr, "setup: HINWEIS Config %s nicht geladen (%v) — Pruefung laeuft mit Defaults\n", path, cfgErr)
	}

	// --tls-init: nur die TLS-Materialien (Task B), laut, ohne
	// Installation. Idempotent: CA bleibt, Server-Zertifikat erneuert.
	if *tlsInit {
		if *install {
			fmt.Fprintln(os.Stderr, "setup: --tls-init wird ausgefuehrt; --install wird in diesem Aufruf ignoriert — bitte getrennt aufrufen")
		}
		res, err := setup.InitTLS(cfg, path, os.Stdout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "diener setup --tls-init: %v\n", err)
			return 1
		}
		fmt.Printf("setup: tls-init abgeschlossen (CA %s, cert gueltig bis %s%s)\n",
			res.CAPath, res.NotAfter.Format("2006-01-02"),
			map[bool]string{true: ", CA wiederverwendet", false: ", CA neu erzeugt"}[res.CAReused])
		return 0
	}

	if *install {
		// Installation braucht eine verwendbare Config: Bei Fehl-Laden
		// wird das Skelett geschrieben und die Defaults verwendet.
		selfExe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "diener setup: eigenes Programm nicht aufloesbar: %v\n", err)
			return 1
		}
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "setup: installiere mit Defaults (Config %s war nicht ladbar: %v) — Config-Skelett wird geschrieben, bestehende Dateien bleiben unberuehrt\n", path, cfgErr)
		}
		fmt.Printf("setup: Installation gestartet (keine versteckten Ketten — jeder Schritt meldet sich)\n")
		return setup.Install(cfg, selfExe, path, setup.InstallOpts{Yes: *yes})
	}

	// --check: read-only Pruefung, laut, Exit 1 bei fehlt.
	// selfExe ist das echte Diener-Binary (Vertrag von RunChecks), nicht der Config-Pfad.
	selfExe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "setup: eigenes Binary nicht ermittelbar: %v\n", err)
		return 1
	}
	fmt.Printf("setup: Umgebungspruefung (read-only, config: %s)\n", path)
	return setup.ReportChecks(setup.RunChecks(cfg, selfExe))
}

// runSign signiert ein Payload mit einem Ed25519-Privatkey und gibt den
// Umschlag (Envelope) als JSON auf stdout aus.
func runSign(args []string) int {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	keyFile := fs.String("key", "", "Datei mit dem Privatkey in Hex: 128 Stellen (Seed+Public) oder 64 Stellen (nur Seed) (Pflicht)")
	payloadFile := fs.String("payload", "", "Datei mit dem Payload (Rohbytes, wird byte-genau signiert) (Pflicht)")
	keyID := fs.String("key-id", "", "key_id fuer den Umschlag (Pflicht)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *keyFile == "" || *payloadFile == "" || *keyID == "" {
		fmt.Fprintln(os.Stderr, "diener sign: --key, --payload und --key-id sind Pflicht")
		return 2
	}

	priv, err := loadPrivateKey(*keyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener sign: %v\n", err)
		return 1
	}
	payload, err := os.ReadFile(*payloadFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener sign: %v\n", err)
		return 1
	}

	env := drop.SignPayload(priv, *keyID, payload)
	out, err := json.Marshal(env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diener sign: Umschlag-JSON nicht erstellbar: %v\n", err)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// loadPrivateKey liest einen Hex-Privatkey: 128 Hex-Stellen = volles
// Ed25519-Privatkey (Seed+Public), 64 Hex-Stellen = nur Seed. Ein
// inkonsistenter Public-Teil (passt nicht zum Seed) ist ein lauter
// Fehler.
func loadPrivateKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("Schluesseldatei %v", err)
	}
	h := strings.TrimSpace(string(data))
	raw, err := hex.DecodeString(h)
	if err != nil {
		return nil, fmt.Errorf("%s ist kein gueltiges Hex: %w", path, err)
	}
	switch len(raw) {
	case ed25519.PrivateKeySize:
		priv := ed25519.PrivateKey(raw)
		if !bytes.Equal(priv.Public().(ed25519.PublicKey), raw[ed25519.SeedSize:]) {
			return nil, fmt.Errorf("%s: Public-Key-Teil passt nicht zum Seed — keine gueltige Seed+Public-Kombination", path)
		}
		return priv, nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	default:
		return nil, fmt.Errorf("%s: erwartet %d Hex-Stellen (volles Ed25519-Privatkey, Seed+Public) oder %d Hex-Stellen (nur Seed), hat %d Bytes", path, 2*ed25519.PrivateKeySize, 2*ed25519.SeedSize, len(raw))
	}
}

// runShim ist der Selbst-Shim des cgroup2-Backends (Task 7):
//
//	diener shim --cgroup <pfad> -- <argv...>
//
// Reihenfolge: erst EINE PID in <cgroup>/cgroup.procs schreiben
// (Schreibfehler => Exit-Code 97, laut auf stderr), dann per
// syscall.Exec in den Job uebergehen — die PID bleibt dieselbe, ist
// also weiterhin in der Cgroup.
//
// Vereinfachung (dokumentiert): Der Shim erbt die Umgebung des
// Daemons. Ein Job-Env wird vom Daemon als cmd.Env am Shim-Process
// gesetzt und vom Shim per syscall.Exec unveraendert vererbt.
func runShim(args []string) int {
	cgroupPath := ""
	sep := -1
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			sep = i
			break
		}
		if a == "--cgroup" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "diener shim: --cgroup braucht einen Wert")
				return 2
			}
			cgroupPath = args[i+1]
			i++ // Wert ueberspringen — sonst waere er ein "unbekanntes Argument".
			continue
		}
		if strings.HasPrefix(a, "--cgroup=") {
			cgroupPath = strings.TrimPrefix(a, "--cgroup=")
			continue
		}
		fmt.Fprintf(os.Stderr, "diener shim: unbekanntes Argument %q (erwartet: --cgroup <pfad> -- <argv...>)\n", a)
		return 2
	}
	if sep < 0 {
		fmt.Fprintln(os.Stderr, "diener shim: Trenner \"--\" fehlt (erwartet: --cgroup <pfad> -- <argv...>)")
		return 2
	}
	if cgroupPath == "" {
		fmt.Fprintln(os.Stderr, "diener shim: --cgroup <pfad> fehlt")
		return 2
	}
	argv := args[sep+1:]
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "diener shim: argv nach \"--\" ist leer")
		return 2
	}

	// 1) Beitritt zur Cgroup — lauter Abbruch bei Fehler.
	// Hinweis: Dieses Schreiben in cgroup.procs ist auf
	// clone3-faehigen Kerneln (>= 5.3, cgroup-FD-Variante ab 5.7)
	// TOTER CODE: Der Daemon startet den Kindprozess bereits per
	// CLONE_INTO_CGROUP IN der Ziel-Cgroup, ein nachtraegliches
	// Schreiben ist unnoetig (und unter nsdelegate verboten, EACCES).
	// Der echte Rueckfall fuer Kernel ohne CLONE_INTO_CGROUP ist
	// NICHT dieser Shim, sondern der LAUTE STARTFEHLER des Daemons.
	// Das Schreiben hier dient nur der Selbstkontrolle: Wenn
	// /proc/self/cgroup nicht den Ziel-Pfad zeigt, war der
	// Cgroup-FD-Beitritt nicht wirksam und wir brechen laut ab.
	procsFile := filepath.Join(cgroupPath, "cgroup.procs")
	pidLine := strconv.Itoa(os.Getpid()) + "\n"
	if err := os.WriteFile(procsFile, []byte(pidLine), 0o644); err != nil {
		if inCgroup(cgroupPath) {
			// Bereits per Cgroup-FD eingetreten — nichts zu tun.
		} else {
			fmt.Fprintf(os.Stderr, "diener shim: FEHLER kann PID %s nicht in %s schreiben und /proc/self/cgroup zeigt nicht auf die Ziel-Cgroup: %v\n",
				strconv.Itoa(os.Getpid()), procsFile, err)
			return 97
		}
	}

	// 2) In den Job uebergehen (syscall.Exec ersetzt das Image, die
	// PID bleibt gleich — Gehorsam gegenueber cgroup.kill gewaehrleistet).
	if err := syscall.Exec(argv[0], argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "diener shim: FEHLER Exec %v: %v\n", argv, err)
		return 97
	}
	return 0 // unreachable
}

// inCgroup prueft, ob der eigene Prozess laut /proc/self/cgroup
// ("0::-Zeile") bereits in der Cgroup cgroupPath (absolut unter dem
// cgroup2-Mount) laeuft. Wird vom Shim als Rueckfallebene benutzt,
// wenn der Beitritt schon per CLONE_INTO_CGROUP erfolgt ist.
func inCgroup(cgroupPath string) bool {
	want := strings.TrimPrefix(cgroupPath, "/sys/fs/cgroup")
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.Trim(rest, "/") == strings.Trim(want, "/")
		}
	}
	return false
}
