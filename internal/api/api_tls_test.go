package api

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenten-diener/internal/tlscerts"
)

// TestHealthTLS reports tls:false ohne und tls:true mit gesetztem
// Schalter (Add-on-Plan Task A/D).
func TestHealthTLSFlag(t *testing.T) {
	env := newTestEnv(t)

	// Ohne: tls:false.
	rec := doReq(t, env, "GET", "/health", "", nil)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("Health-JSON: %v", err)
	}
	if v, ok := body["tls"]; !ok || v != false {
		t.Errorf("tls im Health-Body = %v (vorhanden: %v), erwartet false", body["tls"], ok)
	}

	// Mit: tls:true.
	env.a.SetTLS(true)
	rec = doReq(t, env, "GET", "/health", "", nil)
	body = nil
	json.Unmarshal(rec.Body.Bytes(), &body)
	if v, ok := body["tls"]; !ok || v != true {
		t.Errorf("tls im Health-Body = %v (vorhanden: %v), erwartet true", body["tls"], ok)
	}
}

// TestHealthOverTLS laesst einen echten TLS-Server (httptest) mit dem
// API-Handler laufen: Health antwortet ueber TLS, Body traegt tls:true,
// der Client pinnt die eigene CA via --cacert-Pendant (RootCAs).
func TestHealthOverTLS(t *testing.T) {
	env := newTestEnv(t)

	dir := filepath.Join(t.TempDir(), "tls")
	res, err := tlscerts.Init(dir, nil)
	if err != nil {
		t.Fatalf("tlscerts.Init: %v", err)
	}
	cert, err := tls.LoadX509KeyPair(res.CertPath, res.KeyPath)
	if err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}
	env.a.SetTLS(true)

	srv := httptest.NewUnstartedServer(env.handler)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()

	caPEM, err := os.ReadFile(res.CAPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("CA-Pool leer")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    pool,
		ServerName: "localhost",
	}}}
	resp, err := client.Get(srv.URL + "/health")
	if err != nil {
		t.Fatalf("GET ueber TLS: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Status = %d, erwartet 200", resp.StatusCode)
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	if v, ok := body["tls"]; !ok || v != true {
		t.Errorf("tls im Body ueber TLS = %v (vorhanden: %v), erwartet true", body["tls"], ok)
	}
	if !strings.Contains(srv.URL, "https://") {
		t.Errorf("Server laeuft nicht auf https: %s", srv.URL)
	}
}
