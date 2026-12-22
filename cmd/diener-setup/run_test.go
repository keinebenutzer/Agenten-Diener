package main

import (
	"time"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeExec protokolliert jeden Aufruf und liefert programmierte Antworten.
type fakeExec struct {
	calls  []string
	output map[string]string // Teilstring-Match -> Ausgabe
	errs   map[string]error
}

func (f *fakeExec) run(name string, argv []string) (string, error) {
	line := name + " " + strings.Join(argv, " ")
	f.calls = append(f.calls, line)
	for key, err := range f.errs {
		if contains(line, key) {
			return f.output[key], err
		}
	}
	for key, out := range f.output {
		if contains(line, key) {
			return out, nil
		}
	}
	return "", nil
}

func (f *fakeExec) count(needle string) int {
	n := 0
	for _, c := range f.calls {
		if contains(c, needle) {
			n++
		}
	}
	return n
}

func (f *fakeExec) indexOf(needle string) int {
	for i, c := range f.calls {
		if contains(c, needle) {
			return i
		}
	}
	return -1
}

// envSetup: Home/LocalAppData in ein Temp-Verzeichnis legen.
func envSetup(t *testing.T) (home, local string) {
	t.Helper()
	home = t.TempDir()
	local = t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", local)
	return home, local
}

func init() { servicePollDelay = time.Millisecond }

func identityOK() map[string]string {
	return map[string]string{
		"whoami":     "sandbox.local\n",
		"query user": "\r\nUSERNAME                ID  STATE   SESSION\r\nsandbox.local            1  Active  1\r\n",
	}
}

func TestInstallReihenfolge(t *testing.T) {
	home, local := envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	f := &fakeExec{output: identityOK()}
	var out, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &out, &errOut, f.run)
	if code != 0 {
		t.Fatalf("Exit %d, stderr: %s", code, errOut.String())
	}
	// Binary liegt an ihrem Platz und ist bytegleich mit dem Embed.
	want := filepath.Join(local, "agenten-diener", "agenten-diener.exe")
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("Binary nicht geschrieben: %v", err)
	}
	if !bytes.Equal(data, embeddedBinary) {
		t.Error("geschriebenes Binary ist nicht bytegleich mit dem Embed")
	}
	// Reihenfolge der Vertragszeilen.
	seq := []string{"whoami", "query user", "/End", "setup --install", "add-agent", "firewall delete", "firewall add", "reg add", "nssm.exe start"}
	last := -1
	for _, s := range seq {
		i := f.indexOf(s)
		if i < 0 {
			t.Fatalf("Schritt %s gar nicht aufgerufen; calls: %v", s, f.calls)
		}
		if i <= last {
			t.Fatalf("Schritt %s out of order: %v", s, f.calls)
		}
		last = i
	}
	if f.count("reg add") != 5 {
		t.Errorf("fuenf ARP-Werte erwartet, kam %d", f.count("reg add"))
	}
	_ = home
}

func TestIdentitaetVerschieden(t *testing.T) {
	_, _ = envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	out := map[string]string{
		"whoami":     "andrer.admin\n",
		"query user": "\r\nsandbox.local            1  Active  1\r\n",
	}
	f := &fakeExec{output: out}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code == 0 {
		t.Fatal("fremder Konsolensitzer muss laut abbrechen")
	}
	for _, c := range f.calls {
		if contains(c, "setup --install") || contains(c, "reg add") || contains(c, "firewall") || contains(c, "nssm.exe start") || contains(c, "add-agent") {
			t.Fatalf("Schreibschritt trotz Identitaets-Konflikt: %s", c)
		}
	}
	if !contains(errOut.String(), "angemeldet") && !contains(stdout.String(), "angemeldet") {
		t.Errorf("Abbruch muss die Erklaerung nennen (angemeldeter Nutzer), stdout: %s stderr: %s", stdout.String(), errOut.String())
	}
}

func TestBestehendeConfigUnangetastet(t *testing.T) {
	home, _ := envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	tokenDir := filepath.Join(home, ".agenten-diener-token")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(tokenDir, "hermes")
	if err := os.WriteFile(tokenPath, []byte("EXISTIERENDER-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeExec{output: identityOK()}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("Exit %d: %s", code, errOut.String())
	}
	data, _ := os.ReadFile(tokenPath)
	if string(data) != "EXISTIERENDER-TOKEN" {
		t.Error("bestehender Token veraendert")
	}
	if contains(stdout.String(), "EXISTIERENDER-TOKEN") {
		t.Error("bestehender Token darf nicht in der Konsole erscheinen")
	}
	if f.indexOf("add-agent") < 0 {
		t.Error("add-agent muss auch bei vorhandenem Token aufgerufen werden (selbstheilend)")
	}
	if !contains(f.calls[f.indexOf("add-agent")], tokenPath) {
		t.Errorf("add-agent muss den vorhandenen Token-Pfad nutzen: %s", f.calls[f.indexOf("add-agent")])
	}
}

func TestNeuerTokenSichtbarEinmal(t *testing.T) {
	home, _ := envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	f := &fakeExec{output: identityOK()}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("Exit %d: %s", code, errOut.String())
	}
	tokenPath := filepath.Join(home, ".agenten-diener-token", "hermes")
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("Token-Datei nicht geschrieben: %v", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" || len(token) < 32 {
		t.Fatalf("Token ungenuegend: %q", token)
	}
	if n := strings.Count(stdout.String(), token); n != 1 {
		t.Errorf("Token muss genau EINMAL in der Konsole stehen, kam %d mal", n)
	}
}

func TestAddAgentDuplicateToleriert(t *testing.T) {
	_, _ = envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	out := identityOK()
	out["add-agent"] = "FEHLER: UNIQUE constraint failed: agents.agent_id"
	f := &fakeExec{output: out, errs: map[string]error{"add-agent": errors.New("exit 1")}}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("Duplicate muss toleriert werden, Exit %d: %s", code, errOut.String())
	}
	if f.indexOf("nssm.exe start") < 0 {
		t.Error("nach Duplicate muss die Installation weiterlaufen")
	}
}

func TestAddAgentFremderFehlerBricht(t *testing.T) {
	_, _ = envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	f := &fakeExec{output: identityOK(), errs: map[string]error{"add-agent": errors.New("exit 1")}}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code == 0 {
		t.Fatal("add-agent-Fehler ohne Duplicate-Meldung muss abbrechen")
	}
	if f.indexOf("nssm.exe start") >= 0 {
		t.Error("nach Abbruch darf die Aufgabe nicht gestartet werden")
	}
}

func TestUninstallLoeschtKonfiguriertes(t *testing.T) {
	home, _ := envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	cfgDir := filepath.Join(home, ".agenten-diener")
	tokenDir := filepath.Join(home, ".agenten-diener-token")
	for _, d := range []string{cfgDir, tokenDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeExec{}
	var stdout, errOut bytes.Buffer
	code := Run([]string{"--uninstall"}, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("Exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{"/End", "/Delete", "firewall delete", "reg delete"} {
		if f.indexOf(want) < 0 {
			t.Errorf("Uninstall-Schritt %s fehlt: %v", want, f.calls)
		}
	}
	if _, err := os.Stat(cfgDir); err != nil {
		t.Error("Config-Verzeichnis darf ohne --purge nicht geloescht sein")
	}
	if _, err := os.Stat(tokenDir); err != nil {
		t.Error("Token-Verzeichnis darf ohne --purge nicht geloescht sein")
	}
}

func TestPurgeOhneBestaetigungLoeschtNicht(t *testing.T) {
	home, _ := envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	cfgDir := filepath.Join(home, ".agenten-diener")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeExec{}
	var stdout, errOut bytes.Buffer
	code := Run([]string{"--uninstall", "--purge"}, strings.NewReader("nein\n"), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("Exit %d: %s", code, errOut.String())
	}
	if !contains(stdout.String(), "purge") && !contains(stdout.String(), "Config") {
		t.Errorf("Rueckfrage muss in der Konsole stehen: %s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "config.json")); err != nil {
		t.Error("ohne Bestaetigung darf nichts geloescht sein")
	}
}

func shaOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var _ = io.Discard

// TestIdentitaetFallbackWMI: query user existiert in Session 0 nicht —
// der zweite Weg (WMI-Konsolenbesitzer) muss es richten.
func TestIdentitaetFallbackWMI(t *testing.T) {
	_, _ = envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	f := &fakeExec{
		output: map[string]string{
			"whoami":                               "sandbox.local\n",
			"Get-CimInstance Win32_ComputerSystem": "sandbox\\sandbox.local\r\n",
		},
		errs: map[string]error{"query user": errors.New("exit 1")},
	}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("WMI-Fallback muss durchlassen, Exit %d: %s", code, errOut.String())
	}
}

// TestIdentitaetFallbackExplorer: Realbefund .51 (22.12.) — query user
// fehlerhaft UND Win32_ComputerSystem.UserName leer (RDP-Betrieb ohne
// physische Konsolensitzung). Der explorer.exe-Besitzer muss es richten.
func TestIdentitaetFallbackExplorer(t *testing.T) {
	_, _ = envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	f := &fakeExec{
		output: map[string]string{
			"whoami":                              "desktop-abc\\nutzer\n",
			"Get-CimInstance Win32_ComputerSystem": "\r\n",
			"explorer.exe":                        "desktop-abc\\nutzer\r\n",
		},
		errs: map[string]error{"query user": errors.New("exit 1")},
	}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 0 {
		t.Fatalf("explorer-Fallback muss durchlassen, Exit %d: %s", code, errOut.String())
	}
}

// TestIdentitaetAlleSondenLeer: bleiben alle drei Sonden leer, muss der
// Abbruch JEDE Sonde mit Fehler/Rohausgabe nennen — nie ein nackter
// Erklaerungs-Exit-1.
func TestIdentitaetAlleSondenLeer(t *testing.T) {
	_, _ = envSetup(t)
	embeddedSHA = shaOf(embeddedBinary)
	f := &fakeExec{
		output: map[string]string{"whoami": "irgendwer\n"},
		errs: map[string]error{
			"query user": errors.New("exit 1"),
		},
	}
	var stdout, errOut bytes.Buffer
	code := Run(nil, strings.NewReader(""), &stdout, &errOut, f.run)
	if code != 1 {
		t.Fatalf("erwartet Exit 1, bekam %d", code)
	}
	msg := errOut.String()
	for _, want := range []string{"Sonden-Protokoll", "query user", "explorer.exe", "Win32_ComputerSystem"} {
		if !contains(msg, want) {
			t.Errorf("Abbruch nennt Sonde %q nicht:\n%s", want, msg)
		}
	}
}

// TestConsoleOwnerAktiverMarker: die '>'-Markierung der eigenen Sitzung
// darf nicht als Nutzername gelesen werden.
func TestConsoleOwnerAktiverMarker(t *testing.T) {
	got := consoleOwner("\r\nUSERNAME  ID  STATE\r\n> nutzer  1  Active\r\n")
	if got != "nutzer" {
		t.Fatalf("Marker '>' nicht entfernt: %q", got)
	}
}

// TestConsoleOwnerDeutscherHeader: deutsches Windows uebersetzt die
// query-user-Tafel — die Ueberschrift darf nicht als Nutzer gelesen
// werden (Realbefund .51 und Sandbox-Smoke 22.12.).
func TestConsoleOwnerDeutscherHeader(t *testing.T) {
	got := consoleOwner("\r\nBENUTZERNAME         SITZUNGSNAME  ID  STATUS   \r\n> sandbox.local      Konsol        1   Aktiv    \r\n")
	if got != "sandbox.local" {
		t.Fatalf("deutscher Header als Nutzer gelesen: %q", got)
	}
}
