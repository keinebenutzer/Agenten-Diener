package config

import (
	"os"
	"strings"
	"testing"
)

// TestLoadTLSConfig table-testet das tls-Feld der Config (Addon-Plan
// Task D): fehlend/leer -> HTTP (TLS=nil), halbstaendig -> lauter
// Fehler, vollstaendig -> TLSConfig mit expandierten Pfaden.
func TestLoadTLSConfig(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(home+"/Machen", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	cases := []struct {
		name    string
		content string
		wantTLS bool   // nil erwartet (HTTP) oder gesetzt
		wantErr string // Teilfehler, wenn Load scheitern muss
	}{
		{"fehlend", `{}`, false, ""},
		{"null", `{"tls": null}`, false, ""},
		{"leer", `{"tls": {}}`, true, "cert und key"},
		{"nur cert", `{"tls": {"cert": "/x/ca.crt"}}`, true, "key"},
		{"nur key", `{"tls": {"key": "/x/server.key"}}`, true, "cert"},
		{"cert leer", `{"tls": {"cert": "", "key": "/x/k"}}`, true, "cert"},
		{"vollstaendig", `{"tls": {"cert": "/x/ca.crt", "key": "/x/server.key"}}`, true, ""},
		{"tilde-expandiert", `{"tls": {"cert": "~/tls/ca.crt", "key": "~/tls/server.key"}}`, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := writeTempConfig(t, c.content)
			cfg, err := Load(p)
			if c.wantErr != "" {
				if err == nil {
					t.Fatalf("Load(%s): nil-Fehler, erwartet Fehler mit %q", c.content, c.wantErr)
				}
				if !strings.Contains(err.Error(), c.wantErr) {
					t.Errorf("Fehler nennt %q nicht: %v", c.wantErr, err)
				}
				if cfg != nil {
					t.Errorf("bei Fehler muss cfg nil sein, ist aber %+v", cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.wantTLS && cfg.TLS == nil {
				t.Errorf("TLS = nil, erwartet gesetzt")
			}
			if !c.wantTLS && cfg.TLS != nil {
				t.Errorf("TLS = %+v, erwartet nil (HTTP)", cfg.TLS)
			}
		})
	}

	// Vollstaendig + Tilde: concrete Werte pruefen.
	p := writeTempConfig(t, `{"tls": {"cert": "~/tls/ca.crt", "key": "~/tls/server.key"}}`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TLS.Cert != home+"/tls/ca.crt" || cfg.TLS.Key != home+"/tls/server.key" {
		t.Errorf("TLS = %+v, erwartet expandierte Pfade unter %s", cfg.TLS, home)
	}
}

// TestConfigMarshalOmitemptyTLS: ohne tls-Feld darf das Skelett kein
// "tls": null ausgeben (Bestands-Configs bleiben byte-stabil).
func TestConfigMarshalOmitemptyTLS(t *testing.T) {
	data, err := (&Config{Port: 1}).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "tls") {
		t.Errorf("Skelett nennt tls, obwohl nil:\n%s", data)
	}
	withTLS := &Config{Port: 1, TLS: &TLSConfig{Cert: "/c", Key: "/k"}}
	data, err = withTLS.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"cert": "/c"`) || !strings.Contains(string(data), `"key": "/k"`) {
		t.Errorf("tls-Feld fehlt im Marshal:\n%s", data)
	}
}
