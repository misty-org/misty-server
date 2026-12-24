package security

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"
)

func TestSignedRecordRoundTripAndTamperRejection(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	jkt := Thumbprint(&key.PublicKey)
	payload := []byte(`{"bot_id":"bot_1","card_version":3,"mode":"ask"}`)
	now := time.Unix(1_790_000_000, 0).UTC()

	sig, err := SignRecord(key, DomainBotCard, payload, 3, now)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}

	verified, err := VerifySignedRecord(sig, DomainBotCard, payload, jkt)
	if err != nil {
		t.Fatalf("VerifySignedRecord: %v", err)
	}
	if verified.Version != 3 || verified.JKT != jkt || verified.Domain != DomainBotCard {
		t.Fatalf("unexpected verified record: %+v", verified)
	}

	// Tampered payload fails.
	if _, err := VerifySignedRecord(sig, DomainBotCard, []byte(`{"bot_id":"bot_1","card_version":3,"mode":"bypass"}`), jkt); err == nil {
		t.Fatal("expected tampered payload to fail verification")
	}

	// Wrong domain fails.
	if _, err := VerifySignedRecord(sig, DomainDeviceConfirm, payload, jkt); err == nil {
		t.Fatal("expected wrong domain to fail verification")
	}

	// Wrong signer key fails.
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if _, err := VerifySignedRecord(sig, DomainBotCard, payload, Thumbprint(&other.PublicKey)); err == nil {
		t.Fatal("expected wrong JKT to fail verification")
	}
}

func TestCanonicalJSONSortsRecursivelyAndDoesNotEscapeHTML(t *testing.T) {
	raw := []byte(` { "z": 1, "a": { "d": "x&y<z>", "b": [2, 1] }, "m": 42 } `)
	got, err := CanonicalJSON(raw)
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	want := `{"a":{"b":[2,1],"d":"x&y<z>"},"m":42,"z":1}`
	if string(got) != want {
		t.Fatalf("CanonicalJSON = %s, want %s", string(got), want)
	}
	if _, err := CanonicalJSON([]byte(`{"a":1}{"b":2}`)); err == nil {
		t.Fatal("expected trailing JSON document to be rejected")
	}
}
