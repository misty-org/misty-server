package push

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	RelayKeyPath         = "/.well-known/misty-push-key"
	RelayLinkRoute       = "/v1/link"
	RelayTargetsRoute    = "/v1/targets"
	RelayPushRoute       = "/v1/push"
	RelayHeaderOrigin    = "Misty-Push-Origin"
	RelayHeaderTime      = "Misty-Push-Time"
	RelayHeaderNonce     = "Misty-Push-Nonce"
	RelayHeaderSignature = "Misty-Push-Signature"
	RelayClockSkew       = 5 * time.Minute
	RelayMaxBody         = 8192
	relayKeyVersion      = 1
	relayScheme          = "misty-push-relay/1"
)

const (
	RelayUnknownTarget = "unknown_target"
	RelayTargetGone    = "target_gone"
	RelayKeyChanged    = "key_changed"
	RelayInvalid       = "invalid"
	RelayRateLimited   = "rate_limited"
	RelayUnavailable   = "unavailable"
	RelayRefused       = "refused"
	RelayUnauthorized  = "unauthorized"
	RelayUnreachable   = "origin_unreachable"
)

var (
	ErrRelaySignature = errors.New("push relay signature invalid")
	ErrRelayOrigin    = errors.New("push relay origin invalid")
)

type RelayKey struct {
	V      int    `json:"v"`
	Origin string `json:"origin"`
	Key    string `json:"key"`
}

type RelayLinkRequest struct {
	Relink bool `json:"relink"`
}

type RelayLinkAnswer struct {
	Linked   bool `json:"linked"`
	Relinked bool `json:"relinked"`
}

type RelayTargetRequest struct {
	Kind        string `json:"kind"`
	Environment string `json:"environment"`
	Token       string `json:"token"`
}

type RelayTargetAnswer struct {
	Target string `json:"target"`
}

type RelayPushRequest struct {
	Target    string          `json:"target"`
	ExpiresAt int64           `json:"expires_at"`
	Notice    json.RawMessage `json:"notice"`
}

type RelayAnswer struct {
	Code   string `json:"code"`
	Reason string `json:"reason,omitempty"`
}

func NewRelayKey(origin string, key ed25519.PrivateKey) RelayKey {
	public := key.Public().(ed25519.PublicKey)
	return RelayKey{V: relayKeyVersion, Origin: origin, Key: base64.RawURLEncoding.EncodeToString(public)}
}

func ParseRelayKey(raw []byte, origin string) (ed25519.PublicKey, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var published RelayKey
	if err := decoder.Decode(&published); err != nil || decoder.More() {
		return nil, ErrRelayOrigin
	}
	if published.V != relayKeyVersion || published.Origin != origin {
		return nil, ErrRelayOrigin
	}
	key, err := base64.RawURLEncoding.DecodeString(published.Key)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, ErrRelayOrigin
	}
	return ed25519.PublicKey(key), nil
}

func RelayOrigin(raw string) (string, error) {
	origin := strings.ToLower(strings.TrimSpace(raw))
	if origin == "" || len(origin) > 260 || origin != raw {
		return "", ErrRelayOrigin
	}
	parsed, err := url.Parse("https://" + origin)
	if err != nil || parsed.Host != origin || parsed.Path != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", ErrRelayOrigin
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return "", ErrRelayOrigin
		}
	}
	if strings.HasSuffix(parsed.Hostname(), ".") {
		return "", ErrRelayOrigin
	}
	if _, err := CheckEndpoint("https://" + origin + RelayKeyPath); err != nil {
		return "", ErrRelayOrigin
	}
	return origin, nil
}

func relayMessage(method, route, origin string, at int64, nonce string, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{relayScheme, method, route, origin, strconv.FormatInt(at, 10), nonce, hex.EncodeToString(sum[:])}, "\n"))
}

func SignRelayRequest(request *http.Request, route, origin string, key ed25519.PrivateKey, body []byte, now time.Time) error {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw)
	at := now.Unix()
	signature := ed25519.Sign(key, relayMessage(request.Method, route, origin, at, nonce, body))
	request.Header.Set(RelayHeaderOrigin, origin)
	request.Header.Set(RelayHeaderTime, strconv.FormatInt(at, 10))
	request.Header.Set(RelayHeaderNonce, nonce)
	request.Header.Set(RelayHeaderSignature, base64.RawURLEncoding.EncodeToString(signature))
	return nil
}

type RelaySignature struct {
	Origin    string
	At        time.Time
	Nonce     string
	signature []byte
	message   []byte
}

func ReadRelaySignature(request *http.Request, body []byte, now time.Time) (RelaySignature, error) {
	origin, err := RelayOrigin(request.Header.Get(RelayHeaderOrigin))
	if err != nil {
		return RelaySignature{}, err
	}
	at, err := strconv.ParseInt(request.Header.Get(RelayHeaderTime), 10, 64)
	if err != nil {
		return RelaySignature{}, ErrRelaySignature
	}
	signedAt := time.Unix(at, 0)
	if signedAt.Before(now.Add(-RelayClockSkew)) || signedAt.After(now.Add(RelayClockSkew)) {
		return RelaySignature{}, ErrRelaySignature
	}
	nonce := request.Header.Get(RelayHeaderNonce)
	if raw, err := base64.RawURLEncoding.DecodeString(nonce); err != nil || len(raw) < 16 || len(raw) > 32 {
		return RelaySignature{}, ErrRelaySignature
	}
	signature, err := base64.RawURLEncoding.DecodeString(request.Header.Get(RelayHeaderSignature))
	if err != nil || len(signature) != ed25519.SignatureSize {
		return RelaySignature{}, ErrRelaySignature
	}
	return RelaySignature{Origin: origin, At: signedAt, Nonce: nonce, signature: signature,
		message: relayMessage(request.Method, request.URL.Path, origin, at, nonce, body)}, nil
}

func (s RelaySignature) VerifiedBy(key ed25519.PublicKey) bool {
	return len(key) == ed25519.PublicKeySize && len(s.signature) == ed25519.SignatureSize && ed25519.Verify(key, s.message, s.signature)
}

func DecodeStrict(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil || decoder.More() {
		return ErrInvalidNotice
	}
	return nil
}

func RelayKeyClient() *http.Client { return publicClient() }
