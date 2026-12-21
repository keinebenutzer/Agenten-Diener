package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agenten-diener/internal/store"
)

// newAuthStore oeffnet einen frischen Store mit einem aktiven und einem
// inaktiven Agenten. Tokens sind Testmaterial, keine echten Credentials.
func newAuthStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "diener.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	if err := s.AddAgent(&store.Agent{
		AgentID:   "agent-1",
		AgentType: "cli",
		TokenHash: sha256hex("tok-geheim"),
		Active:    true,
	}); err != nil {
		t.Fatalf("AddAgent(agent-1): %v", err)
	}
	if err := s.AddAgent(&store.Agent{
		AgentID:   "agent-2",
		AgentType: "cli",
		TokenHash: sha256hex("tok-inaktiv"),
		Active:    false,
	}); err != nil {
		t.Fatalf("AddAgent(agent-2): %v", err)
	}
	return s
}

// sha256hex ist der SHA-256-Hex des Klartext-Tokens — unabhaengig von
// der Implementierung nachgestellt.
func sha256hex(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// expect401 prueft Status, JSON-Form und den Grund — und dass der Body
// niemals Tokenmaterial enthaelt.
func expect401(t *testing.T, rec *httptest.ResponseRecorder, wantReason, forbiddenToken string) {
	t.Helper()
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Status = %d, wollen 401 (Body: %s)", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("Body ist kein JSON: %v (%s)", err, rec.Body.String())
	}
	if body["error"] != wantReason {
		t.Errorf("error = %q, wollen %q", body["error"], wantReason)
	}
	if forbiddenToken != "" && strings.Contains(rec.Body.String(), forbiddenToken) {
		t.Errorf("Body echoed Tokenmaterial: %q", rec.Body.String())
	}
}

// TestMiddlewareHappy: Gueltiger Token laesst durch, AgentID liegt im
// Kontext, last_seen wird aktualisiert (RFC3339).
func TestMiddlewareHappy(t *testing.T) {
	st := newAuthStore(t)

	var called bool
	var gotID string
	h := Middleware(st, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		gotID = AgentIDFrom(r)
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	req.Header.Set("X-Diener-Token", "tok-geheim")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("Status = %d, wollen 204 (Body: %s)", rec.Code, rec.Body.String())
	}
	if !called {
		t.Error("next-Handler wurde nicht aufgerufen")
	}
	if gotID != "agent-1" {
		t.Errorf("AgentIDFrom = %q, wollen agent-1", gotID)
	}

	a, err := st.AgentByTokenHash(sha256hex("tok-geheim"))
	if err != nil {
		t.Fatalf("AgentByTokenHash: %v", err)
	}
	if a.LastSeen == "" {
		t.Error("last_seen wurde nicht aktualisiert")
	}
	if _, err := time.Parse(time.RFC3339, a.LastSeen); err != nil {
		t.Errorf("last_seen %q ist kein RFC3339: %v", a.LastSeen, err)
	}
}

// TestMiddlewareMissing: Ohne Header 401 mit Grund "missing token".
func TestMiddlewareMissing(t *testing.T) {
	st := newAuthStore(t)
	h := Middleware(st, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("next-Handler darf bei fehlendem Token nicht laufen")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil))
	expect401(t, rec, "missing token", "")
}

// TestMiddlewareUnknown: Unbekannter Token 401, Body ohne Tokenmaterial.
func TestMiddlewareUnknown(t *testing.T) {
	st := newAuthStore(t)
	h := Middleware(st, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("next-Handler darf bei unbekanntem Token nicht laufen")
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	req.Header.Set("X-Diener-Token", "tok-unbekannt")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect401(t, rec, "unknown token", "tok-unbekannt")
}

// TestMiddlewareInactive: Inaktiver Agent 401, next laeuft nicht.
func TestMiddlewareInactive(t *testing.T) {
	st := newAuthStore(t)
	h := Middleware(st, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("next-Handler darf bei inaktivem Agenten nicht laufen")
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	req.Header.Set("X-Diener-Token", "tok-inaktiv")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect401(t, rec, "inactive token", "tok-inaktiv")
}

// TestMiddlewareRotated: Nach RotateToken gilt altes Token nicht mehr,
// das neue schon.
func TestMiddlewareRotated(t *testing.T) {
	st := newAuthStore(t)
	h := Middleware(st, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	req.Header.Set("X-Diener-Token", "tok-geheim")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("vor Rotation: Status = %d, wollen 204", rec.Code)
	}

	if err := st.RotateToken("agent-1", sha256hex("tok-neu")); err != nil {
		t.Fatalf("RotateToken: %v", err)
	}

	req.Header.Set("X-Diener-Token", "tok-geheim")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect401(t, rec, "unknown token", "tok-geheim")

	req.Header.Set("X-Diener-Token", "tok-neu")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("nach Rotation: Status = %d, wollen 204 (Body: %s)", rec.Code, rec.Body.String())
	}
}

// TestAgentIDFromUnauthentifiziert: Ohne Middleware-Kontext leer.
func TestAgentIDFromUnauthentifiziert(t *testing.T) {
	if got := AgentIDFrom(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Errorf("AgentIDFrom = %q, wollen leeren String", got)
	}
}

// TestTouchAgentUnbekannt: Die Store-Methode meldet unbekannte Agenten
// laute als ErrNotFound.
func TestTouchAgentUnbekannt(t *testing.T) {
	st := newAuthStore(t)
	err := st.TouchAgent("agent-x", time.Now().UTC().Format(time.RFC3339))
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("TouchAgent(agent-x) = %v, wollen ErrNotFound", err)
	}
}
