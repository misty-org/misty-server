package app

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
)

func genDeviceKeyPair(t *testing.T) (*ecdsa.PrivateKey, string, json.RawMessage) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	jwkObj := map[string]string{
		"kty": "EC", "crv": "P-256",
		"x": base64.RawURLEncoding.EncodeToString(point[1:33]),
		"y": base64.RawURLEncoding.EncodeToString(point[33:]),
	}
	jwkBytes, _ := json.Marshal(jwkObj)
	canon, _ := json.Marshal(struct {
		Crv string `json:"crv"`
		Kty string `json:"kty"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}{"P-256", "EC", jwkObj["x"], jwkObj["y"]})
	sum := sha256.Sum256(canon)
	return priv, base64.RawURLEncoding.EncodeToString(sum[:]), jwkBytes
}

func seedConfirmedDevice(t *testing.T, server *Server, userID, deviceID string) (*ecdsa.PrivateKey, string) {
	t.Helper()
	upPriv, upJKT, upJWK := genDeviceKeyPair(t)
	_, bgJKT, bgJWK := genDeviceKeyPair(t)
	_, err := server.Database.Conn.Exec(`
		INSERT INTO account_devices (user_id, device_id, name, platform, user_present_jkt, user_present_jwk, background_jkt, background_jwk, confirmed_at, last_seen_at)
		VALUES ($1, $2, 'Test Mac', 'macos', $3, $4::jsonb, $5, $6::jsonb, now(), now())
		ON CONFLICT (user_id, device_id) DO UPDATE SET confirmed_at = now(), revoked_at = NULL, user_present_jkt = $3, user_present_jwk = $4::jsonb
	`, userID, deviceID, upJKT, string(upJWK), bgJKT, string(bgJWK))
	if err != nil {
		t.Fatalf("seed confirmed device: %v", err)
	}
	return upPriv, upJKT
}

func decodeBody(t *testing.T, code int, expected int, body string, out any) {
	t.Helper()
	if code != expected {
		t.Fatalf("expected HTTP %d, got %d: %s", expected, code, body)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			t.Fatalf("decode json: %v (body=%s)", err, body)
		}
	}
}
