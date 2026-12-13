package security

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/misty-org/misty-server/internal/platform/config"
)

const AccessTokenTTL = 5 * time.Minute
const sessionIssuer = "misty-login"
const sessionAudience = "misty-api"

const RoomTicketTTL = time.Minute

type Confirmation struct {
	JKT string `json:"jkt"`
}

type SessionClaims struct {
	jwt.RegisteredClaims
	SessionID    string        `json:"sid"`
	Kind         string        `json:"token_use"`
	Confirmation *Confirmation `json:"cnf,omitempty"`
}

func (c *SessionClaims) JKT() string {
	if c == nil || c.Confirmation == nil {
		return ""
	}
	return c.Confirmation.JKT
}

func boundKind(kind string) bool { return kind == "access" || kind == "refresh" }

func confirmationFits(kind, jkt string) bool {
	if boundKind(kind) {
		return ValidThumbprint(jkt)
	}
	return kind == "room" && (jkt == "" || ValidThumbprint(jkt))
}

type SessionSigner struct {
	key   []byte
	keyID string
	keys  map[string][]byte
}

func SessionSignerFromEnv() (*SessionSigner, error) {
	raw := strings.TrimSpace(config.Getenv("MISTY_AUTH_SIGNING_KEY"))
	if raw == "" {
		return nil, errors.New("MISTY_AUTH_SIGNING_KEY is required")
	}
	key, err := decodeSessionKey(raw)
	if err != nil {
		return nil, err
	}
	signer := &SessionSigner{key: key, keyID: sessionKeyID(key), keys: map[string][]byte{sessionKeyID(key): key}}
	if previous := strings.TrimSpace(config.Getenv("MISTY_AUTH_SIGNING_KEY_PREVIOUS")); previous != "" {
		previousKey, err := decodeSessionKey(previous)
		if err != nil {
			return nil, err
		}
		signer.keys[sessionKeyID(previousKey)] = previousKey
	}
	return signer, nil
}

func decodeSessionKey(raw string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) < 32 {
		return nil, errors.New("auth signing keys must be base64-encoded with at least 32 random bytes")
	}
	return key, nil
}

func sessionKeyID(key []byte) string { sum := sha256.Sum256(key); return hex.EncodeToString(sum[:8]) }

func (s *SessionSigner) Mint(userID, sessionID, kind, jkt string, expires time.Time) (string, error) {
	if userID == "" || sessionID == "" || !confirmationFits(kind, jkt) || !expires.After(time.Now()) {
		return "", errors.New("invalid session claims")
	}
	var confirmation *Confirmation
	if jkt != "" {
		confirmation = &Confirmation{JKT: jkt}
	}
	id, err := GenerateSecureToken()
	if err != nil {
		return "", err
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, SessionClaims{
		RegisteredClaims: jwt.RegisteredClaims{Issuer: sessionIssuer, Subject: userID, Audience: jwt.ClaimStrings{sessionAudience},
			ExpiresAt: jwt.NewNumericDate(expires), IssuedAt: jwt.NewNumericDate(time.Now()), ID: id},
		SessionID: sessionID, Kind: kind, Confirmation: confirmation,
	})
	token.Header["kid"] = s.keyID
	return token.SignedString(s.key)
}

func (s *SessionSigner) Verify(raw, kind string) (*SessionClaims, error) {
	if len(raw) > 4096 {
		return nil, errors.New("invalid session token")
	}
	claims := &SessionClaims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		key, ok := s.keys[kid]
		if !ok {
			return nil, errors.New("unknown signing key")
		}
		return key, nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(sessionIssuer), jwt.WithAudience(sessionAudience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid {
		return nil, errors.New("invalid session token")
	}
	if claims.Kind != kind || claims.Subject == "" || claims.SessionID == "" || claims.ID == "" || claims.IssuedAt == nil ||
		!confirmationFits(kind, claims.JKT()) || (claims.Confirmation != nil && claims.JKT() == "") {
		return nil, errors.New("invalid session claims")
	}
	return claims, nil
}
