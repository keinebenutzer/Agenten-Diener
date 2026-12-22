package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/store"
)

// runAdminCapture leitet stdout und stderr waehrend fn um und liefert
// (stdout, stderr, Exit-Code).
func runAdminCapture(t *testing.T, fn func() int) (string, string, int) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	code := fn()
	wOut.Close()
	wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	var bOut, bErr bytes.Buffer
	if _, err := io.Copy(&bOut, rOut); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(&bErr, rErr); err != nil {
		t.Fatal(err)
	}
	return bOut.String(), bErr.String(), code
}

// addAgentTokenFileHappy: fester Token landet als Hash in der DB und
// findet sich via Auth-Lookup; stdout enthaelt den Token NICHT.
func TestAddAgentTokenFileHappy(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tokenPath := filepath.Join(dir, "token")
	fixed := strings.Repeat("f", 64)
	if err := os.WriteFile(tokenPath, []byte(fixed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{
			"--agent-id", "ag-x", "--type", "cli", "--host", "h1",
			"--db", dbPath, "--token-file", tokenPath,
		})
	})
	if code != 0 {
		t.Fatalf("Exit-Code %d, wollen 0", code)
	}
	if strings.Contains(out, fixed) {
		t.Error("stdout enthaelt den Token — verboten bei --token-file")
	}

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a, err := st.AgentByTokenHash(tokenHash(fixed))
	if err != nil {
		t.Fatalf("AgentByTokenHash: %v", err)
	}
	if a.AgentID != "ag-x" || !a.Active {
		t.Errorf("Agent falsch: %+v", a)
	}
	if _, err := st.AgentByTokenHash(tokenHash(fixed)); err != nil {
		t.Errorf("Middleware-Lookup (AgentByTokenHash) mit festem Token: %v", err)
	}
}

// addAgentTokenFileTooShort: lauter Fehler, Exit 2.
func TestAddAgentTokenFileTooShort(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("kurz"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{
			"--agent-id", "ag-k", "--type", "cli", "--host", "h1",
			"--db", filepath.Join(dir, "test.db"), "--token-file", tokenPath,
		})
	})
	if code != 2 {
		t.Fatalf("Exit-Code %d, wollen 2", code)
	}
}

// addAgentTokenFileMissing: fehlende Datei -> Exit 2.
func TestAddAgentTokenFileMissing(t *testing.T) {
	dir := t.TempDir()
	_, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{
			"--agent-id", "ag-m", "--type", "cli", "--host", "h1",
			"--db", filepath.Join(dir, "test.db"),
			"--token-file", filepath.Join(dir, "fehlt"),
		})
	})
	if code != 2 {
		t.Fatalf("Exit-Code %d, wollen 2", code)
	}
}

// addAgentRandomPathStillPrintsToken: ohne --token-file bleibt das
// bisherige Verhalten (Token einmal auf stdout).
func TestAddAgentRandomPathStillPrintsToken(t *testing.T) {
	dir := t.TempDir()
	out, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{
			"--agent-id", "ag-r", "--type", "cli", "--host", "h1",
			"--db", filepath.Join(dir, "test.db"),
		})
	})
	if code != 0 {
		t.Fatalf("Exit-Code %d, wollen 0", code)
	}
	if !strings.HasPrefix(out, "Token: ") {
		t.Errorf("Random-Pfad soll Token auf stdout drucken, hat: %q", out)
	}
}

// rotateTokenTokenFile: fester Token via rotate-token, kein Token auf
// stdout, Hash auffindbar.
func TestRotateTokenTokenFile(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tokenPath := filepath.Join(dir, "token")
	fixed := strings.Repeat("r", 48)
	if err := os.WriteFile(tokenPath, []byte(fixed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{
			"--agent-id", "ag-rot", "--type", "cli", "--host", "h1",
			"--db", dbPath, "--token-file", tokenPath,
		})
	}); code != 0 {
		t.Fatalf("add-agent Exit %d", code)
	}
	out, _, code := runAdminCapture(t, func() int {
		return adminRotateToken([]string{
			"--agent-id", "ag-rot", "--db", dbPath,
			"--token-file", tokenPath,
		})
	})
	if code != 0 {
		t.Fatalf("rotate-token Exit-Code %d, wollen 0", code)
	}
	if strings.Contains(out, fixed) {
		t.Error("stdout enthaelt den Token — verboten bei --token-file")
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AgentByTokenHash(tokenHash(fixed)); err != nil {
		t.Fatalf("rotierter Hash nicht auffindbar: %v", err)
	}
}

// addAgentDuplicateTokenHash: zweiter Agent mit demselben festen Token
// stoesst an den UNIQUE-Index (agents.token_hash) — lauter Fehler.
func TestAddAgentDuplicateTokenHash(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tokenPath := filepath.Join(dir, "token")
	fixed := strings.Repeat("d", 40)
	if err := os.WriteFile(tokenPath, []byte(fixed), 0o600); err != nil {
		t.Fatal(err)
	}
	args := func(id string) []string {
		return []string{
			"--agent-id", id, "--type", "cli", "--host", "h1",
			"--db", dbPath, "--token-file", tokenPath,
		}
	}
	if _, _, code := runAdminCapture(t, func() int { return adminAddAgent(args("ag-1")) }); code != 0 {
		t.Fatalf("erster Agent Exit %d", code)
	}
	if _, _, code := runAdminCapture(t, func() int { return adminAddAgent(args("ag-2")) }); code == 0 {
		t.Fatal("doppelter token_hash wollte Fehler (UNIQUE)")
	}
}

// TestAddAgentIdempotenz: zweiter Anruf mit demselben Agenten und
// demselben Token ist der Installer-Wiederholungsfall — Erfolg mit
// Meldung, kein SQLite-Crash (Realbefund Sandbox-Smoke 22.12.).
func TestAddAgentIdempotenz(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tokenPath := filepath.Join(dir, "token")
	fixed := strings.Repeat("d", 64)
	if err := os.WriteFile(tokenPath, []byte(fixed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--agent-id", "hermes", "--type", "cli", "--host", "h1", "--db", dbPath, "--token-file", tokenPath}
	if _, _, code := runAdminCapture(t, func() int { return adminAddAgent(args) }); code != 0 {
		t.Fatalf("erster Anruf: Exit %d", code)
	}
	_, errOut, code := runAdminCapture(t, func() int { return adminAddAgent(args) })
	if code != 0 {
		t.Fatalf("zweiter Anruf muss Erfolg sein, Exit %d: %s", code, errOut)
	}
	if !strings.Contains(errOut, "nichts geaendert") {
		t.Errorf("Idempotenz-Meldung fehlt: %s", errOut)
	}
}

// TestAddAgentTokenandererAgent: ein Token, der schon von einem
// anderen Agenten benutzt wird, bleibt ein lauter Fehler.
func TestAddAgentTokenandererAgent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tokenPath := filepath.Join(dir, "token")
	fixed := strings.Repeat("e", 64)
	if err := os.WriteFile(tokenPath, []byte(fixed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{"--agent-id", "hermes", "--type", "cli", "--host", "h1", "--db", dbPath, "--token-file", tokenPath})
	}); code != 0 {
		t.Fatal("erster Anruf fehlgeschlagen")
	}
	_, errOut, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{"--agent-id", "anderer", "--type", "cli", "--host", "h1", "--db", dbPath, "--token-file", tokenPath})
	})
	if code == 0 {
		t.Fatal("Tokenklau auf anderen Agenten muss fehlschlagen")
	}
	if !strings.Contains(errOut, "bereits von Agent") {
		t.Errorf("klare Kollisionsmeldung fehlt: %s", errOut)
	}
}

// TestAddAgentAndererToken: derselbe Agentname mit anderem Token ist
// kein Anlegefall — die Meldung nennt rotate-token als Weg.
func TestAddAgentAndererToken(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tok1 := filepath.Join(dir, "token1")
	tok2 := filepath.Join(dir, "token2")
	if err := os.WriteFile(tok1, []byte(strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tok2, []byte(strings.Repeat("b", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{"--agent-id", "hermes", "--type", "cli", "--host", "h1", "--db", dbPath, "--token-file", tok1})
	}); code != 0 {
		t.Fatal("erster Anruf fehlgeschlagen")
	}
	_, errOut, code := runAdminCapture(t, func() int {
		return adminAddAgent([]string{"--agent-id", "hermes", "--type", "cli", "--host", "h1", "--db", dbPath, "--token-file", tok2})
	})
	if code == 0 {
		t.Fatal("anderer Token fuer bestehenden Agenten darf nicht still anlegen")
	}
	if !strings.Contains(errOut, "rotate-token") {
		t.Errorf("Meldung muss rotate-token nennen: %s", errOut)
	}
}
