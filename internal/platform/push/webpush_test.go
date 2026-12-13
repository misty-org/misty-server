package push

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func b64(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestWebPushEncryptionMatchesRFC8291AppendixA(t *testing.T) {
	plaintext := b64(t, "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24")
	serverKey, err := ecdh.P256().NewPrivateKey(b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	if got := base64.RawURLEncoding.EncodeToString(serverKey.PublicKey().Bytes()); got != "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8" {
		t.Fatalf("as_public %s", got)
	}
	userPublic := b64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	body, err := EncryptWebPush(plaintext, userPublic, b64(t, "BTBZMqHH6r4Tts7J_aSIgg"), b64(t, "DGv6ra1nlYgDCS1FRnbzlw"), serverKey)
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := base64.RawURLEncoding.EncodeToString(body); got != want {
		t.Fatalf("encrypted\n got %s\nwant %s", got, want)
	}
}

func decryptWebPush(t *testing.T, body []byte, userKey *ecdh.PrivateKey, authSecret []byte) []byte {
	t.Helper()
	if len(body) < 86 || body[20] != 65 {
		t.Fatalf("header %x", body[:21])
	}
	salt, serverPublic := body[:16], body[21:86]
	server, err := ecdh.P256().NewPublicKey(serverPublic)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := userKey.ECDH(server)
	if err != nil {
		t.Fatal(err)
	}
	info := append(append([]byte("WebPush: info\x00"), userKey.PublicKey().Bytes()...), serverPublic...)
	prkKey, _ := hkdf.Extract(sha256.New, shared, authSecret)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, string(info), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain[len(plain)-1] != 0x02 {
		t.Fatal("missing the last record's delimiter")
	}
	return plain[:len(plain)-1]
}

func checkVAPID(t *testing.T, header, audience, subject string) {
	t.Helper()
	token, key, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(header, "vapid t=") {
		t.Fatalf("authorization %q", header)
	}
	public := b64(t, key)
	x, y := elliptic.Unmarshal(elliptic.P256(), public)
	if x == nil {
		t.Fatal("k is not a P-256 point")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q", token)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature := b64(t, parts[2])
	if len(signature) != 64 || !ecdsa.Verify(&ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, digest[:],
		new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Fatal("the VAPID signature does not verify")
	}
	var head, claims map[string]any
	_ = json.Unmarshal(b64(t, parts[0]), &head)
	_ = json.Unmarshal(b64(t, parts[1]), &claims)
	if head["alg"] != "ES256" || claims["aud"] != audience || claims["sub"] != subject {
		t.Fatalf("header %v claims %v", head, claims)
	}
	if exp, _ := claims["exp"].(float64); exp <= float64(time.Now().Unix()) || exp > float64(time.Now().Add(24*time.Hour).Unix()) {
		t.Fatalf("exp %v", claims["exp"])
	}
}

type pushServer struct {
	*httptest.Server
	status  int
	headers http.Header
	body    []byte
	retry   string
}

func newPushServer(t *testing.T) *pushServer {
	t.Helper()
	server := &pushServer{status: http.StatusCreated}
	server.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.headers = r.Header.Clone()
		server.body, _ = io.ReadAll(r.Body)
		if server.retry != "" {
			w.Header().Set("Retry-After", server.retry)
		}
		w.WriteHeader(server.status)
	}))
	t.Cleanup(server.Close)
	return server
}

func (s *pushServer) clientFor() *http.Client {
	client := s.Client()
	transport := client.Transport.(*http.Transport).Clone()
	address := s.Listener.Addr().String()
	dial := transport.DialContext
	if dial == nil {
		dialer := &net.Dialer{}
		dial = dialer.DialContext
	}
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) { return dial(ctx, network, address) }
	return &http.Client{Transport: transport}
}

func waitingNotice(t *testing.T) Notice {
	t.Helper()
	notice, err := New(TurnWaiting, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Agent: "Scout", Title: "Pricing audit"})
	if err != nil {
		t.Fatal(err)
	}
	return notice
}

func TestWebPushSendsAnEncryptedNoticeWithVAPID(t *testing.T) {
	server := newPushServer(t)
	vapid, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	sender := &WebPush{Key: vapid, Subject: "https://misty.example.com", Client: server.clientFor()}
	userKey, _ := ecdh.P256().GenerateKey(rand.Reader)
	authSecret := make([]byte, 16)
	_, _ = rand.Read(authSecret)
	notice := waitingNotice(t)
	due := db.DuePush{ID: 1, TargetID: "spt_1", Kind: db.PushKindWebPush, Code: string(notice.Code),
		Endpoint: "https://example.com/push/abc", P256DH: base64.RawURLEncoding.EncodeToString(userKey.PublicKey().Bytes()),
		Auth: base64.RawURLEncoding.EncodeToString(authSecret), ExpiresAt: time.Now().Add(time.Hour)}
	if outcome := sender.Send(context.Background(), due, notice); outcome.Kind != Sent {
		t.Fatalf("outcome %+v", outcome)
	}
	if server.headers.Get("Content-Encoding") != "aes128gcm" || server.headers.Get("Urgency") != "high" ||
		len(server.headers.Get("Topic")) != 32 || server.headers.Get("TTL") == "" || server.headers.Get("TTL") == "0" {
		t.Fatalf("headers %v", server.headers)
	}
	checkVAPID(t, server.headers.Get("Authorization"), "https://example.com", "https://misty.example.com")
	plain := decryptWebPush(t, server.body, userKey, authSecret)
	parsed, err := ParseNotice(plain)
	if err != nil || parsed != notice {
		t.Fatalf("the phone would read %s (%v)", plain, err)
	}
	for status, want := range map[int]OutcomeKind{http.StatusGone: Gone, http.StatusNotFound: Gone, http.StatusTooManyRequests: Retry,
		http.StatusBadGateway: Retry, http.StatusBadRequest: Dropped, http.StatusRequestEntityTooLarge: Dropped} {
		server.status, server.retry = status, "120"
		outcome := sender.Send(context.Background(), due, notice)
		if outcome.Kind != want {
			t.Errorf("status %d gave %+v", status, outcome)
		}
		if want == Retry && outcome.RetryAfter != 2*time.Minute {
			t.Errorf("status %d did not keep Retry-After: %+v", status, outcome)
		}
	}
	due.Endpoint = "https://10.0.0.5/push"
	if outcome := sender.Send(context.Background(), due, notice); outcome.Kind != Gone {
		t.Fatalf("a private endpoint gave %+v", outcome)
	}
}

func TestThePublicClientRefusesPrivateAddressesAtDialTime(t *testing.T) {
	server := newPushServer(t)
	_, err := publicClient().Get(server.URL)
	if err == nil || !strings.Contains(err.Error(), ErrEndpointRefused.Error()) {
		t.Fatalf("dialled a loopback address: %v", err)
	}
}

func TestEndpointsMustBePublicHTTPS(t *testing.T) {
	for _, good := range []string{"https://ntfy.sh/upAbc?up=1", "https://push.example.com:8443/x", "https://[2606:4700::1]/x", "https://8.8.8.8/x"} {
		if _, err := CheckEndpoint(good); err != nil {
			t.Errorf("%s refused: %v", good, err)
		}
	}
	for _, bad := range []string{"", "http://ntfy.sh/x", "https://localhost/x", "https://127.0.0.1/x", "https://10.1.2.3/x",
		"https://192.168.1.10/x", "https://[::1]/x", "https://[fe80::1]/x", "https://169.254.169.254/latest", "https://100.64.0.1/x",
		"https://intranet/x", "https://printer.local/x", "https://db.internal/x", "https://user:pass@ntfy.sh/x", "https://ntfy.sh/x#frag",
		"https://[::ffff:127.0.0.1]/x", "https://0.0.0.0/x", "https://" + strings.Repeat("a", 2050) + ".com/"} {
		if _, err := CheckEndpoint(bad); err == nil {
			t.Errorf("%s taken", bad)
		}
	}
	userKey, _ := ecdh.P256().GenerateKey(rand.Reader)
	good := base64.RawURLEncoding.EncodeToString(userKey.PublicKey().Bytes())
	auth := base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	if err := CheckSubscriptionKeys(good, auth); err != nil {
		t.Fatal(err)
	}
	notOnCurve := append([]byte{4}, make([]byte, 64)...)
	for _, keys := range [][2]string{{"", auth}, {good, ""}, {base64.RawURLEncoding.EncodeToString(notOnCurve), auth},
		{good, base64.RawURLEncoding.EncodeToString(make([]byte, 15))}} {
		if err := CheckSubscriptionKeys(keys[0], keys[1]); err == nil {
			t.Errorf("keys %v taken", keys)
		}
	}
}
