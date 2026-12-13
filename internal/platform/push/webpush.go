package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	webPushRecordSize = 4096
	webPushMaxPayload = 4096
	vapidLifetime     = 12 * time.Hour
	vapidReuse        = time.Hour
)

type WebPush struct {
	Key     *ecdsa.PrivateKey
	Subject string
	Client  *http.Client
	Now     func() time.Time

	mu     sync.Mutex
	tokens map[string]vapidToken
}

type vapidToken struct {
	value  string
	minted time.Time
}

func NewWebPush(key *ecdsa.PrivateKey, subject string) *WebPush {
	return &WebPush{Key: key, Subject: subject, Client: publicClient()}
}

func VAPIDPublicKey(key *ecdsa.PrivateKey) (string, error) {
	if key == nil {
		return "", errors.New("VAPID key is not configured")
	}
	public, err := uncompressedPublicKey(key)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(public), nil
}

func EncryptWebPush(plaintext, userPublic, authSecret, salt []byte, serverKey *ecdh.PrivateKey) ([]byte, error) {
	if len(authSecret) != 16 || len(salt) != 16 {
		return nil, errors.New("web push needs a 16-byte auth secret and salt")
	}
	if len(plaintext)+86+17 > webPushMaxPayload {
		return nil, errors.New("web push payload too large")
	}
	userKey, err := ecdh.P256().NewPublicKey(userPublic)
	if err != nil {
		return nil, err
	}
	shared, err := serverKey.ECDH(userKey)
	if err != nil {
		return nil, err
	}
	serverPublic := serverKey.PublicKey().Bytes()
	keyInfo := append(append([]byte("WebPush: info\x00"), userPublic...), serverPublic...)
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	header := make([]byte, 0, 86)
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, webPushRecordSize)
	header = append(header, byte(len(serverPublic)))
	header = append(header, serverPublic...)
	record := append(append([]byte{}, plaintext...), 0x02)
	return gcm.Seal(header, nonce, record, nil), nil
}

func (w *WebPush) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *WebPush) vapid(audience string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if token, ok := w.tokens[audience]; ok && now.Sub(token.minted) < vapidReuse && now.After(token.minted) {
		return token.value, nil
	}
	value, err := es256JWT(map[string]any{"typ": "JWT", "alg": "ES256"},
		map[string]any{"aud": audience, "exp": now.Add(vapidLifetime).Unix(), "sub": w.Subject}, w.Key)
	if err != nil {
		return "", err
	}
	if w.tokens == nil || len(w.tokens) > 1024 {
		w.tokens = map[string]vapidToken{}
	}
	w.tokens[audience] = vapidToken{value: value, minted: now}
	return value, nil
}

func (w *WebPush) Send(ctx context.Context, due db.DuePush, notice Notice) Outcome {
	endpoint, err := CheckEndpoint(due.Endpoint)
	if err != nil {
		return Outcome{Kind: Gone, Reason: "endpoint_refused"}
	}
	if err := CheckSubscriptionKeys(due.P256DH, due.Auth); err != nil {
		return Outcome{Kind: Gone, Reason: "keys_refused"}
	}
	userPublic, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(due.P256DH, "="))
	authSecret, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(due.Auth, "="))
	plaintext, err := notice.MarshalJSON()
	if err != nil {
		return Outcome{Kind: Dropped, Reason: "notice"}
	}
	serverKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return Outcome{Kind: Retry, Reason: "key"}
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return Outcome{Kind: Retry, Reason: "salt"}
	}
	body, err := EncryptWebPush(plaintext, userPublic, authSecret, salt, serverKey)
	if err != nil {
		return Outcome{Kind: Dropped, Reason: "encrypt"}
	}
	token, err := w.vapid(endpoint.Scheme + "://" + endpoint.Host)
	if err != nil {
		return Outcome{Kind: Retry, Reason: "vapid"}
	}
	public, err := VAPIDPublicKey(w.Key)
	if err != nil {
		return Outcome{Kind: Retry, Reason: "vapid"}
	}
	ttl := int(max(0, due.ExpiresAt.Sub(w.now()).Seconds()))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return Outcome{Kind: Gone, Reason: "endpoint_refused"}
	}
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("Content-Encoding", "aes128gcm")
	request.Header.Set("TTL", strconv.Itoa(ttl))
	request.Header.Set("Urgency", notice.urgency())
	request.Header.Set("Topic", topic(notice.PushCollapse()))
	request.Header.Set("Authorization", "vapid t="+token+", k="+public)
	client := w.Client
	if client == nil {
		client = publicClient()
	}
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, ErrEndpointRefused) {
			return Outcome{Kind: Gone, Reason: "endpoint_refused"}
		}
		return Outcome{Kind: Retry, Reason: "unreachable"}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	_ = response.Body.Close()
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		return Outcome{Kind: Sent}
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone:
		return Outcome{Kind: Gone, Reason: "webpush_" + strconv.Itoa(response.StatusCode)}
	case response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
		return Outcome{Kind: Retry, RetryAfter: retryAfter(response.Header.Get("Retry-After")), Reason: "webpush_" + strconv.Itoa(response.StatusCode)}
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return Outcome{Kind: Gone, Reason: "webpush_" + strconv.Itoa(response.StatusCode)}
	}
	return Outcome{Kind: Dropped, Reason: "webpush_" + strconv.Itoa(response.StatusCode)}
}

func (n Notice) urgency() string {
	switch n.Code {
	case TurnWaiting, QueueReady, NewSignIn, SessionRevoked, SecondFactorChanged:
		return "high"
	case TurnRunning, Sync:
		return "low"
	}
	return "normal"
}

func topic(collapse string) string {
	sum := sha256.Sum256([]byte(collapse))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:32]
}

func retryAfter(header string) time.Duration {
	if seconds, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, time.Hour)
	}
	if at, err := http.ParseTime(header); err == nil {
		return min(max(time.Until(at), 0), time.Hour)
	}
	return 0
}
