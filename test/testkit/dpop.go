package testkit

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/security"
)

type ProofKey struct {
	private *ecdsa.PrivateKey
}

func NewProofKey() *ProofKey {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return &ProofKey{private: private}
}

// Secret is the key as Misty's app keeps it.
func (k *ProofKey) Secret() string {
	raw, err := k.private.Bytes()
	if err != nil {
		panic(err)
	}
	return base64.RawStdEncoding.EncodeToString(raw)
}

func (k *ProofKey) Thumbprint() string { return security.Thumbprint(&k.private.PublicKey) }

type ProofClaims struct {
	Method      string
	URL         string
	AccessToken string
	Nonce       string
	JTI         string
	IssuedAt    time.Time
}

func (k *ProofKey) Sign(claims ProofClaims) string {
	if claims.IssuedAt.IsZero() {
		claims.IssuedAt = time.Now()
	}
	if claims.JTI == "" {
		raw := make([]byte, 18)
		_, _ = rand.Read(raw)
		claims.JTI = base64.RawURLEncoding.EncodeToString(raw)
	}
	body := jwt.MapClaims{"jti": claims.JTI, "htm": claims.Method, "htu": claims.URL, "iat": claims.IssuedAt.Unix()}
	if claims.AccessToken != "" {
		body["ath"] = security.AccessTokenHash(claims.AccessToken)
	}
	if claims.Nonce != "" {
		body["nonce"] = claims.Nonce
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, body)
	token.Header["typ"] = "dpop+jwt"
	token.Header["jwk"] = security.PublicJWK(&k.private.PublicKey)
	signed, err := token.SignedString(k.private)
	if err != nil {
		panic(err)
	}
	return signed
}

func (k *ProofKey) Proof(method, path, accessToken string) string {
	return k.Sign(ProofClaims{Method: method, URL: ProofURL(path), AccessToken: accessToken})
}

func ProofURL(path string) string {
	if parsed, err := url.Parse(path); err == nil {
		path = parsed.EscapedPath()
	}
	public, err := url.Parse(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL")))
	if err != nil || public.Host == "" {
		return "https://api.misty.test" + path
	}
	return public.Scheme + "://" + public.Host + path
}

const TestThumbprint = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func (k *ProofKey) ProofFor(method, address, accessToken string) string {
	if parsed, err := url.Parse(address); err == nil {
		parsed.RawQuery, parsed.Fragment = "", ""
		address = parsed.String()
	}
	return k.Sign(ProofClaims{Method: method, URL: address, AccessToken: accessToken})
}
