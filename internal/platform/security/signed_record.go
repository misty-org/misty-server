package security

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	SignedRecordType     = "misty-record+jwt"
	signedRecordMaxBytes = 8192

	DomainDeviceConfirm    = "misty.device.confirm.v1"
	DomainDeviceRevoke     = "misty.device.revoke.v1"
	DomainBotCard          = "misty.bot.card.v1"
	DomainAutomationScript = "misty.bot.automation.script.v1"
	DomainTurnTaint        = "misty.bot.taint.v1"
	DomainApprovalAnswer   = "misty.bot.approval.v1"
	DomainPermissions      = "misty.permissions.v1"
)

type SignedRecord struct {
	Domain      string
	PayloadHash string
	Version     int64
	JKT         string
	IssuedAt    time.Time
}

type signedRecordClaims struct {
	jwt.RegisteredClaims
	Domain      string `json:"dom"`
	PayloadHash string `json:"psh"`
	Version     int64  `json:"ver,omitempty"`
}

var errSignedRecord = errors.New("signed record verification failed")

// CanonicalJSONValue encodes a Go value into compact JSON with recursively sorted map keys
// and HTML escaping disabled, matching Rust/Desktop/Mobile canonical payloads byte-for-byte.
func CanonicalJSONValue(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// CanonicalJSON parses raw JSON (preserving numeric literals via json.Number) and re-encodes it
// as compact sorted-key canonical JSON.
func CanonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errSignedRecord
	}
	return CanonicalJSONValue(v)
}

func PayloadHash(payload []byte) string {
	sum := sha256.Sum256(payload)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func SignRecord(key *ecdsa.PrivateKey, domain string, payload []byte, version int64, issuedAt time.Time) (string, error) {
	if key == nil || strings.TrimSpace(domain) == "" {
		return "", errSignedRecord
	}
	jwk, err := publicKeyToJWK(&key.PublicKey)
	if err != nil {
		return "", err
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, signedRecordClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt: jwt.NewNumericDate(issuedAt.UTC()),
		},
		Domain:      domain,
		PayloadHash: PayloadHash(payload),
		Version:     version,
	})
	token.Header["typ"] = SignedRecordType
	token.Header["jwk"] = jwk
	return token.SignedString(key)
}

func VerifySignedRecord(raw, expectedDomain string, payload []byte, expectedJKT string) (SignedRecord, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > signedRecordMaxBytes || strings.Count(raw, ".") != 2 {
		return SignedRecord{}, errSignedRecord
	}
	if strings.TrimSpace(expectedDomain) == "" || !ValidThumbprint(expectedJKT) {
		return SignedRecord{}, errSignedRecord
	}
	claims := &signedRecordClaims{}
	var keyThumbprint string
	_, err := dpopParser.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		if typ, _ := token.Header["typ"].(string); typ != SignedRecordType {
			return nil, errSignedRecord
		}
		if alg, _ := token.Header["alg"].(string); alg != "ES256" {
			return nil, errSignedRecord
		}
		key, err := parseDPoPJWK(token.Header["jwk"])
		if err != nil {
			return nil, err
		}
		keyThumbprint = Thumbprint(key)
		return key, nil
	})
	if err != nil || keyThumbprint == "" {
		return SignedRecord{}, errSignedRecord
	}
	if subtle.ConstantTimeCompare([]byte(keyThumbprint), []byte(expectedJKT)) != 1 {
		return SignedRecord{}, errSignedRecord
	}
	if claims.IssuedAt == nil || claims.Domain != expectedDomain {
		return SignedRecord{}, errSignedRecord
	}
	wantHash := PayloadHash(payload)
	if subtle.ConstantTimeCompare([]byte(claims.PayloadHash), []byte(wantHash)) != 1 {
		return SignedRecord{}, errSignedRecord
	}
	return SignedRecord{
		Domain:      claims.Domain,
		PayloadHash: claims.PayloadHash,
		Version:     claims.Version,
		JKT:         keyThumbprint,
		IssuedAt:    claims.IssuedAt.Time,
	}, nil
}

func publicKeyToJWK(pub *ecdsa.PublicKey) (map[string]string, error) {
	if pub == nil || pub.Curve != elliptic.P256() {
		return nil, errSignedRecord
	}
	point, err := pub.Bytes()
	if err != nil {
		return nil, errSignedRecord
	}
	return map[string]string{
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(point[1:33]),
		"y":   base64.RawURLEncoding.EncodeToString(point[33:]),
	}, nil
}
