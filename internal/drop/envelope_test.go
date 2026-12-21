package drop

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const testSelf = "diener-1"

// testKeys erzeugt ein Test-Schluesselpaar; t.Fatalf bei Fehler.
func testKeys(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey: %v", err)
	}
	return priv, pub
}

// testPayload baut ein gueltiges Drop-Payload-JSON.
func testPayload(t *testing.T, requestID, target string, issued time.Time) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"request_id":       requestID,
		"target_diener_id": target,
		"issued_at":        issued.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

// lookupOne liefert immer denselben Public Key.
func lookupOne(pub ed25519.PublicKey) func(string) (ed25519.PublicKey, error) {
	return func(string) (ed25519.PublicKey, error) { return pub, nil }
}

// TestSignVerifyRoundtrip: SignPayload -> Verify liefert die Payload-Bytes
// byte-genau zurueck; Envelope-Felder sind gesetzt.
func TestSignVerifyRoundtrip(t *testing.T) {
	priv, pub := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	payload := testPayload(t, "req-1", testSelf, now)

	env := SignPayload(priv, "key-1", payload)
	if env.KeyID != "key-1" {
		t.Errorf("Envelope.KeyID = %q, wollen key-1", env.KeyID)
	}
	raw, err := base64.StdEncoding.DecodeString(env.PayloadB64)
	if err != nil || !bytes.Equal(raw, payload) {
		t.Errorf("PayloadB64 dekodiert nicht byte-genau zum Payload (err=%v)", err)
	}

	got, err := Verify(env, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("Verify-Payload = %q, wollen %q", got, payload)
	}
}

// TestTamperedPayload: ein Byte im Payload geaendert -> Signaturfehler.
func TestTamperedPayload(t *testing.T) {
	priv, pub := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	payload := testPayload(t, "req-1", testSelf, now)

	env := SignPayload(priv, "key-1", payload)
	raw, err := base64.StdEncoding.DecodeString(env.PayloadB64)
	if err != nil {
		t.Fatalf("DecodeString: %v", err)
	}
	raw[len(raw)/2] ^= 0xFF
	env.PayloadB64 = base64.StdEncoding.EncodeToString(raw)

	_, err = Verify(env, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20)
	if err == nil {
		t.Fatal("Verify(manipuliert): wollen Fehler, bekommen nil")
	}
	if !strings.Contains(err.Error(), "Signatur") {
		t.Errorf("Fehler nennt keine Signatur: %v", err)
	}
}

// TestWrongDienerID: target_diener_id != selfDienerID -> Ablehnung.
func TestWrongDienerID(t *testing.T) {
	priv, pub := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	payload := testPayload(t, "req-1", "fremd-diener", now)

	env := SignPayload(priv, "key-1", payload)
	_, err := Verify(env, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20)
	if err == nil {
		t.Fatal("Verify(fremde Diener-ID): wollen Fehler, bekommen nil")
	}
	if !strings.Contains(err.Error(), "fremd-diener") {
		t.Errorf("Fehler nennt die fremde Diener-ID nicht: %v", err)
	}
}

// TestExpiredIssuedAt: issued_at ausserhalb +/- Fenster -> Ablehnung
// (vergangen und zu weit in der Zukunft); knapp innerhalb -> OK.
func TestExpiredIssuedAt(t *testing.T) {
	priv, pub := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	window := 15 * time.Minute

	cases := []struct {
		name    string
		issued  time.Time
		wantErr bool
	}{
		{"vergangen", now.Add(-2 * window), true},
		{"zukunft", now.Add(2 * window), true},
		{"knapp-innerhalb", now.Add(-window + time.Second), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := testPayload(t, "req-1", testSelf, tc.issued)
			env := SignPayload(priv, "key-1", payload)
			_, err := Verify(env, lookupOne(pub), testSelf, now, window, 1<<20)
			if tc.wantErr && err == nil {
				t.Errorf("issued_at %v: wollen Fehler, bekommen nil", tc.issued)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("issued_at %v: wollen OK, bekommen %v", tc.issued, err)
			}
		})
	}
}

// TestOversize: Payload groesser als maxBytes -> Fehler VOR jeder
// Signatur-/Schluessel-Arbeit (lookupKey darf nie laufen).
func TestOversize(t *testing.T) {
	priv, _ := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	boom := errors.New("lookupKey DARF NICHT laufen")
	never := func(string) (ed25519.PublicKey, error) { return nil, boom }

	// Kleiner Fall: 200 Bytes bei max 100.
	small := SignPayload(priv, "key-1", bytes.Repeat([]byte("x"), 200))
	if _, err := Verify(small, never, testSelf, now, 15*time.Minute, 100); err == nil {
		t.Error("oversize(200>100): wollen Fehler, bekommen nil")
	} else if strings.Contains(err.Error(), boom.Error()) {
		t.Errorf("Groessenpruefung lief nicht vor lookupKey: %v", err)
	}

	// Brief-Fall: > 1 MB bei Default-Deckel.
	big := SignPayload(priv, "key-1", bytes.Repeat([]byte("y"), 1<<20+1))
	if _, err := Verify(big, never, testSelf, now, 15*time.Minute, 1<<20); err == nil {
		t.Error("oversize(1MB+1): wollen Fehler, bekommen nil")
	} else if strings.Contains(err.Error(), boom.Error()) {
		t.Errorf("Groessenpruefung lief nicht vor lookupKey: %v", err)
	}
}

// TestUnknownKeyID: lookupKey meldet Unbekanntes -> lauter Fehler mit Grund.
func TestUnknownKeyID(t *testing.T) {
	priv, _ := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	payload := testPayload(t, "req-1", testSelf, now)
	env := SignPayload(priv, "key-1", payload)

	unknown := func(kid string) (ed25519.PublicKey, error) {
		return nil, errors.New("Schluessel " + kid + " unbekannt")
	}
	_, err := Verify(env, unknown, testSelf, now, 15*time.Minute, 1<<20)
	if err == nil {
		t.Fatal("Verify(unbekannter key_id): wollen Fehler, bekommen nil")
	}
	if !strings.Contains(err.Error(), "key-1") || !strings.Contains(err.Error(), "unbekannt") {
		t.Errorf("Fehler nennt key_id/Grund nicht konkret: %v", err)
	}
}

// TestBadBase64: ungueltiges Base64 in payload_b64 oder signature_b64 ->
// lauter Decode-Fehler.
func TestBadBase64(t *testing.T) {
	priv, pub := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	payload := testPayload(t, "req-1", testSelf, now)
	good := SignPayload(priv, "key-1", payload)

	badPayload := good
	badPayload.PayloadB64 = "!!!kein-base64!!!"
	if _, err := Verify(badPayload, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20); err == nil {
		t.Error("Verify(captchas payload_b64): wollen Fehler, bekommen nil")
	}

	badSig := good
	badSig.SignatureB64 = "!!!kein-base64!!!"
	if _, err := Verify(badSig, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20); err == nil {
		t.Error("Verify(captchas signature_b64): wollen Fehler, bekommen nil")
	}
}

// TestBadPayloadJSON: gueltige Signatur, aber Payload ist kein JSON mit
// den Pflichtfeldern -> laute Fehler.
func TestBadPayloadJSON(t *testing.T) {
	priv, pub := testKeys(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("kein-json", func(t *testing.T) {
		env := SignPayload(priv, "key-1", []byte("hallo welt, kein json"))
		if _, err := Verify(env, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20); err == nil {
			t.Error("Verify(nicht-JSON): wollen Fehler, bekommen nil")
		}
	})

	t.Run("request-id-leer", func(t *testing.T) {
		payload, err := json.Marshal(map[string]any{
			"request_id":       "",
			"target_diener_id": testSelf,
			"issued_at":        now.UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		env := SignPayload(priv, "key-1", payload)
		_, err = Verify(env, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20)
		if err == nil || !strings.Contains(err.Error(), "request_id") {
			t.Errorf("Verify(leere request_id): wollen lauten request_id-Fehler, bekommen %v", err)
		}
	})

	t.Run("issued-at-kaputt", func(t *testing.T) {
		payload, err := json.Marshal(map[string]any{
			"request_id":       "req-1",
			"target_diener_id": testSelf,
			"issued_at":        "nicht-ein-zeitstempel",
		})
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		env := SignPayload(priv, "key-1", payload)
		_, err = Verify(env, lookupOne(pub), testSelf, now, 15*time.Minute, 1<<20)
		if err == nil || !strings.Contains(err.Error(), "RFC3339") {
			t.Errorf("Verify(kaputtes issued_at): wollen RFC3339-Fehler, bekommen %v", err)
		}
	})
}
