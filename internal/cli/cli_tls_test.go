package cli

// Tests fuer ca_cert in der Fleet-Config (Review-Fund F1, 22.12.2026):
// https-Diener mit eigener CA muessen dem CLI die CA-Datei anvertrauen
// koennen; ohne Pin scheitert der Transport laut, mit Pin gelingt er.

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	})
}

func TestLoadConfigCaCertTilde(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	p := filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(p, []byte(`{"hosts":{"a":"https://a:8471"},"agent":"hermes","token_dir":"~/tok/","ca_cert":"~/tls/ca.crt"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p, home)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := filepath.Join(home, "tls", "ca.crt")
	if cfg.CaCert != want {
		t.Fatalf("ca_cert Tilde-Expand: %q, erwartet %q", cfg.CaCert, want)
	}
}

func TestHTTPClientOhneCaCertSystemRoots(t *testing.T) {
	srv := httptest.NewTLSServer(okHandler())
	defer srv.Close()
	var cfg Config
	status, _, err := cfg.do("GET", srv.URL+"/health", "", nil)
	// System-Roots kennen das selbstsignierte Testzert nicht -> lauter Transportfehler.
	if err == nil || !strings.Contains(err.Error(), "Transport") {
		t.Fatalf("ohne Pin erwartet: lauter Transportfehler, bekam status=%d err=%v", status, err)
	}
}

func TestHTTPClientMitCaCertPin(t *testing.T) {
	srv := httptest.NewTLSServer(okHandler())
	defer srv.Close()
	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.crt")
	// Das Testzert ist selbstsigniert und damit seine eigene CA — als PEM ablegen.
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{CaCert: caPath}
	status, body, err := cfg.do("GET", srv.URL+"/health", "", nil)
	if err != nil {
		t.Fatalf("mit Pin erwartet: Erfolg, bekam: %v", err)
	}
	if status != 200 || body != "ok" {
		t.Fatalf("status=%d body=%q, erwartet 200/ok", status, body)
	}
}

func TestHTTPClientCaCertFehltLaut(t *testing.T) {
	cfg := Config{CaCert: filepath.Join(t.TempDir(), "nicht-da.crt")}
	_, _, err := cfg.do("GET", "https://example.invalid/health", "", nil)
	if err == nil || !strings.Contains(err.Error(), "nicht lesbar") {
		t.Fatalf("fehlende CA-Datei muss laut sein, bekam: %v", err)
	}
}

func TestHTTPClientCaCertKeinPEMLaut(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "muell.crt")
	if err := os.WriteFile(p, []byte("kein pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{CaCert: p}
	_, _, err := cfg.do("GET", "https://example.invalid/health", "", nil)
	if err == nil || !strings.Contains(err.Error(), "gueltiges PEM") {
		t.Fatalf("kein PEM muss laut sein, bekam: %v", err)
	}
}
