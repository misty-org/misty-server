package security

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

var errDPoPKey = errors.New("the proof's key is not an ES256 public key")

func parseDPoPJWK(raw any) (*ecdsa.PublicKey, error) {
	members, ok := raw.(map[string]any)
	if !ok {
		return nil, errDPoPKey
	}
	for name := range members {
		switch name {
		case "kty", "crv", "x", "y", "alg", "use", "kid":
		default:
			return nil, errDPoPKey
		}
	}
	kty, _ := members["kty"].(string)
	crv, _ := members["crv"].(string)
	if kty != "EC" || crv != "P-256" {
		return nil, errDPoPKey
	}
	x, err := dpopCoordinate(members["x"])
	if err != nil {
		return nil, err
	}
	y, err := dpopCoordinate(members["y"])
	if err != nil {
		return nil, err
	}
	point := make([]byte, 0, 65)
	point = append(point, 4)
	point = append(point, x...)
	point = append(point, y...)
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, errDPoPKey
	}
	return key, nil
}

func dpopCoordinate(raw any) ([]byte, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, errDPoPKey
	}
	value, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(value) != 32 {
		return nil, errDPoPKey
	}
	return value, nil
}

func Thumbprint(pub *ecdsa.PublicKey) string {
	point, err := pub.Bytes()
	if err != nil || len(point) != 65 || pub.Curve != elliptic.P256() {
		return ""
	}
	x := base64.RawURLEncoding.EncodeToString(point[1:33])
	y := base64.RawURLEncoding.EncodeToString(point[33:])
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + x + `","y":"` + y + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func PublicJWK(pub *ecdsa.PublicKey) map[string]string {
	point, err := pub.Bytes()
	if err != nil || len(point) != 65 {
		return nil
	}
	return map[string]string{
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(point[1:33]),
		"y":   base64.RawURLEncoding.EncodeToString(point[33:]),
	}
}

func ValidThumbprint(jkt string) bool {
	if len(jkt) != 43 {
		return false
	}
	value, err := base64.RawURLEncoding.DecodeString(jkt)
	return err == nil && len(value) == sha256.Size
}

func AccessTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
