// Package drop prueft signierte Drop-Umschlaege (Envelopes) fuer den
// Inbox-Eingang des Agenten-Dieners: Ed25519-Signatur ueber
// prefix + exakt dekoderte Payload-Bytes, Zeitfenster- und
// Ziel-Pruefung. Grundsatz: laute Fehler — jede Ablehnung nennt den
// konkreten Grund, und die Groessenpruefung laeuft VOR jeder
// Signaturarbeit.
package drop

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// prefix ist der Domain-Separator fuer die Signatur: Die signierte
// Nachricht ist prefix + exakt dekoderte Payload-Bytes.
const prefix = "agenten-diener/drop/v1\x00"

// Envelope ist ein signierter Drop-Umschlag.
type Envelope struct {
	KeyID        string `json:"key_id"`
	PayloadB64   string `json:"payload_b64"`
	SignatureB64 string `json:"signature_b64"`
}

// dropClaims sind die Pflichtfelder im Payload-JSON.
type dropClaims struct {
	RequestID      string `json:"request_id"`
	TargetDienerID string `json:"target_diener_id"`
	IssuedAt       string `json:"issued_at"`
}

// SignPayload signiert payload mit priv und liefert den Envelope.
// Signierte Nachricht ist prefix + payload (byte-genau, ohne
// Re-Encoding).
func SignPayload(priv ed25519.PrivateKey, keyID string, payload []byte) Envelope {
	msg := make([]byte, 0, len(prefix)+len(payload))
	msg = append(msg, prefix...)
	msg = append(msg, payload...)
	sig := ed25519.Sign(priv, msg)
	return Envelope{
		KeyID:        keyID,
		PayloadB64:   base64.StdEncoding.EncodeToString(payload),
		SignatureB64: base64.StdEncoding.EncodeToString(sig),
	}
}

// Verify prueft einen Umschlag in fester Reihenfolge:
//
//	(1) Groessenwächter: dekodierte Laenge von payload_b64 (aus der
//	    Rohtext-Laenge geschätzt) ueber maxBytes -> Fehler VOR jeder
//	    Signatur- und Schluessel-Arbeit; zusaetzlich exakter Check nach
//	    der Dekodierung.
//	(2) Base64-Dekodierung von payload_b64 und signature_b64 (laute
//	    Decode-Fehler).
//	(3) Schluessel-Nachschlag ueber lookupKey; Unbekanntes -> Fehler.
//	(4) Ed25519-Signatur ueber prefix + Payload-Bytes.
//	(5) Payload-JSON: request_id (nicht leer), target_diener_id ==
//	    selfDienerID, issued_at (RFC3339) innerhalb +/- window von now.
//
// Bei Erfolg werden die Payload-Bytes byte-genau zurueckgegeben (ohne
// Re-Encoding).
func Verify(env Envelope, lookupKey func(keyID string) (ed25519.PublicKey, error), selfDienerID string, now time.Time, window time.Duration, maxBytes int) ([]byte, error) {
	// (1) Groessenwächter VOR der Signaturarbeit: dekodierte Laenge aus
	//     der Base64-Rohtext-Laenge abschätzen (Padding abziehen).
	if estimated := decodedSize(env.PayloadB64); estimated > maxBytes {
		return nil, fmt.Errorf("drop: payload_b64 dekodiert auf ca. %d Bytes, erlaubte Groesse max. %d Bytes — Ablehnung VOR Signaturpruefung", estimated, maxBytes)
	}

	// (2) Base64-Dekodierung, laute Fehler.
	payload, err := base64.StdEncoding.DecodeString(env.PayloadB64)
	if err != nil {
		return nil, fmt.Errorf("drop: payload_b64 ist kein gueltiges Standard-Base64: %w", err)
	}
	if len(payload) > maxBytes {
		return nil, fmt.Errorf("drop: Payload ist %d Bytes, erlaubte Groesse max. %d Bytes", len(payload), maxBytes)
	}
	sig, err := base64.StdEncoding.DecodeString(env.SignatureB64)
	if err != nil {
		return nil, fmt.Errorf("drop: signature_b64 ist kein gueltiges Standard-Base64: %w", err)
	}

	// (3) Schluessel nachschlagen.
	if env.KeyID == "" {
		return nil, errors.New("drop: key_id ist leer — kein Schluessel zuordenbar")
	}
	pub, err := lookupKey(env.KeyID)
	if err != nil {
		return nil, fmt.Errorf("drop: Schluessel %q nicht verfuegbar: %w", env.KeyID, err)
	}

	// (4) Signatur pruefen: Nachricht = prefix + Payload-Bytes.
	msg := make([]byte, 0, len(prefix)+len(payload))
	msg = append(msg, prefix...)
	msg = append(msg, payload...)
	if !ed25519.Verify(pub, msg, sig) {
		return nil, fmt.Errorf("drop: Signatur ungueltig fuer key_id %q (Nachricht = prefix + %d Payload-Bytes)", env.KeyID, len(payload))
	}

	// (5) Payload-JSON pruefen.
	var claims dropClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("drop: Payload ist kein gueltiges JSON: %w", err)
	}
	if claims.RequestID == "" {
		return nil, errors.New("drop: Payload-Feld request_id fehlt oder ist leer")
	}
	if claims.TargetDienerID != selfDienerID {
		return nil, fmt.Errorf("drop: Payload zielt auf Diener %q, dieser Diener ist %q", claims.TargetDienerID, selfDienerID)
	}
	issued, err := time.Parse(time.RFC3339, claims.IssuedAt)
	if err != nil {
		return nil, fmt.Errorf("drop: Payload-Feld issued_at %q ist kein gueltiges RFC3339: %w", claims.IssuedAt, err)
	}
	if diff := issued.Sub(now); diff > window || diff < -window {
		return nil, fmt.Errorf("drop: issued_at %s liegt %s ausserhalb des Zeitfensters %s (jetzt: %s)", claims.IssuedAt, diff, window, now.Format(time.RFC3339))
	}
	return payload, nil
}

// decodedSize schätzt die dekodierte Byte-Laenge aus der Base64-Rohtext-
// Laenge (fuer gueltiges Standard-Base64 exakt; als Groessenwächter
// vor der eigentlichen Dekodierung).
func decodedSize(b64 string) int {
	n := len(b64)
	for n > 0 && b64[n-1] == '=' {
		n--
	}
	return n * 3 / 4
}
