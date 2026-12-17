package security

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	OAuthAccessTokenTTL = time.Hour
	oauthIssuer         = "misty-oauth"
	oauthAudience       = "misty-mcp"
)

type OAuthAccessClaims struct {
	jwt.RegisteredClaims
	ConnectionID string `json:"connection_id,omitempty"`
	ClientID     string `json:"client_id"`
	Scope        string `json:"scope"`
	SpaceID      string `json:"space_id,omitempty"`
	Resource     string `json:"resource,omitempty"`
	Kind         string `json:"token_use"`
}

func (s *SessionSigner) MintOAuthAccess(userID, clientID, scope, spaceID, resource string, expires time.Time) (string, error) {
	return s.MintConnectedOAuthAccess(userID, clientID, scope, spaceID, resource, "", expires)
}
func (s *SessionSigner) MintConnectedOAuthAccess(userID, clientID, scope, spaceID, resource, connectionID string, expires time.Time) (string, error) {
	if userID == "" || clientID == "" || !expires.After(time.Now()) {
		return "", errors.New("invalid oauth token claims")
	}
	id, err := GenerateSecureToken()
	if err != nil {
		return "", err
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, OAuthAccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    oauthIssuer,
			Subject:   userID,
			Audience:  jwt.ClaimStrings{oauthAudience},
			ExpiresAt: jwt.NewNumericDate(expires),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ID:        id,
		},
		ClientID: clientID, ConnectionID: connectionID,
		Scope:    strings.TrimSpace(scope),
		SpaceID:  strings.TrimSpace(spaceID),
		Resource: strings.TrimSpace(resource),
		Kind:     "oauth_access",
	})
	token.Header["kid"] = s.keyID
	return token.SignedString(s.key)
}

func (s *SessionSigner) VerifyOAuthAccess(raw string) (*OAuthAccessClaims, error) {
	if len(raw) == 0 || len(raw) > 4096 {
		return nil, errors.New("invalid oauth token")
	}
	claims := &OAuthAccessClaims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		key, ok := s.keys[kid]
		if !ok {
			return nil, errors.New("unknown signing key")
		}
		return key, nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(oauthIssuer), jwt.WithAudience(oauthAudience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid || claims.Kind != "oauth_access" || claims.Subject == "" {
		return nil, errors.New("invalid oauth token")
	}
	return claims, nil
}

func VerifyPKCES256(codeVerifier, codeChallenge string) bool {
	if len(codeVerifier) < 43 || len(codeVerifier) > 128 || codeChallenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(codeVerifier))
	derived := base64.RawURLEncoding.EncodeToString(sum[:])
	return derived == codeChallenge
}
