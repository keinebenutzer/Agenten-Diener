package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// resolveAdminToken liest eine Token-Datei, trimmt Whitespace und
// verlangt 32..512 Zeichen. Lauter Fehler ohne Token-Inhalt in der
// Fehlermeldung.
func TestResolveTokenFileHappy(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tok")
	if err := os.WriteFile(p, []byte("  "+strings.Repeat("a", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, fromFile, err := resolveAdminToken(p)
	if err != nil {
		t.Fatalf("resolveAdminToken: %v", err)
	}
	if !fromFile {
		t.Error("wollen fromFile=true")
	}
	if tok != strings.Repeat("a", 32) {
		t.Errorf("Token falsch getrimmt: %d Zeichen", len(tok))
	}
}

func TestResolveTokenFileTooShort(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tok")
	if err := os.WriteFile(p, []byte("zu-kurz"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := resolveAdminToken(p)
	if err == nil {
		t.Fatal("wollen Fehler fuer zu kurzen Token")
	}
	if strings.Contains(err.Error(), "zu-kurz") {
		t.Errorf("Fehler darf den Token nicht enthalten: %q", err.Error())
	}
}

func TestResolveTokenFileTooLong(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tok")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", 513)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolveAdminToken(p); err == nil {
		t.Fatal("wollen Fehler fuer zu langen Token")
	}
}

func TestResolveTokenFileMissing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "existiert-nicht")
	if _, _, err := resolveAdminToken(p); err == nil {
		t.Fatal("wollen Fehler fuer fehlende Datei")
	}
}
