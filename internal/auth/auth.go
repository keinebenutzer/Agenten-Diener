// Package auth authentifiziert HTTP-Requests gegen die Agent-Registry:
// Token aus dem Header X-Diener-Token, SHA-256-Hash gegen die in der
// SQLite-Tabelle agents gespeicherten Token-Hashes (nur active=1),
// Konstantzeit-Vergleich. Grundsatz: kein Tokenmaterial in Logs oder
// Fehlern — abgelehnt wird immer nur mit dem Grund, nie mit dem Wert.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"agenten-diener/internal/store"
)

// HeaderToken ist der Header, in dem Agenten ihren Token mitschicken.
const HeaderToken = "X-Diener-Token"

// ctxKeyAgentID ist der context-Schluessel fuer die authentifizierte
// AgentID (untypisiert, damit niemand andere Keys collisions baut).
type ctxKeyAgentID struct{}

// Middleware prueft X-Diener-Token gegen die Agent-Registry und laesst
// nur aktive Agenten durch. Bei Erfolg liegt die AgentID im Request-
// Kontext (AgentIDFrom). last_seen wird best effort auf jetzt (RFC3339)
// aktualisiert — ein Schreibfehler blockiert den Request nicht, wird
// aber laut ins Journal der Fehler weitergereicht (kein Tokenmaterial).
func Middleware(st *store.Store, next http.Handler) http.Handler {
	if st == nil {
		panic("auth.Middleware: store ist nil")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get(HeaderToken)
		if token == "" {
			deny(w, "missing token")
			return
		}
		hash := tokenHash(token)

		agent, err := st.AgentByTokenHash(hash)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				deny(w, "unknown token")
				return
			}
			// Store-Fehler sind infra, nicht auth: laut, aber ohne
			// Tokenmaterial.
			http.Error(w, `{"error":"token lookup failed"}`, http.StatusInternalServerError)
			return
		}
		// Konstantzeit-Vergleich der Hash-Bytes (Defense in Depth; die
		// Registry hat per SQL-Gleichheit schon getroffen).
		if subtle.ConstantTimeCompare([]byte(agent.TokenHash), []byte(hash)) != 1 {
			deny(w, "unknown token")
			return
		}
		if !agent.Active {
			deny(w, "inactive token")
			return
		}

		// last_seen best effort: ein Schreibfehler wird laut gemeldet
		// (ohne Tokenmaterial), blockiert aber den authentifizierten
		// Request nicht.
		lastSeen := time.Now().UTC().Format(time.RFC3339)
		if err := st.TouchAgent(agent.AgentID, lastSeen); err != nil {
			log.Printf("auth: last_seen fuer Agent %q nicht aktualisiert: %v", agent.AgentID, err)
		}

		ctx := context.WithValue(r.Context(), ctxKeyAgentID{}, agent.AgentID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// AgentIDFrom liefert die im Kontext abgelegte AgentID — leer, wenn der
// Request nicht (erfolgreich) durch die Middleware lief.
func AgentIDFrom(r *http.Request) string {
	if id, ok := r.Context().Value(ctxKeyAgentID{}).(string); ok {
		return id
	}
	return ""
}

// tokenHash ist der SHA-256-Hex des Klartext-Tokens.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// deny antwortet mit 401 und kurzem JSON {"error":"<Grund>"}. Der Grund
// nennt nie den Token-Wert.
func deny(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}
