package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type appleServer struct {
	*httptest.Server
	status  int
	reason  string
	proto   string
	path    string
	headers http.Header
	payload map[string]any
}

func newAppleServer(t *testing.T) *appleServer {
	t.Helper()
	server := &appleServer{status: http.StatusOK}
	server.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.proto, server.path, server.headers = r.Proto, r.URL.Path, r.Header.Clone()
		body, _ := io.ReadAll(r.Body)
		server.payload = nil
		_ = json.Unmarshal(body, &server.payload)
		w.WriteHeader(server.status)
		if server.reason != "" {
			_ = json.NewEncoder(w).Encode(map[string]string{"reason": server.reason})
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func verifyProviderToken(t *testing.T, header string, key *ecdsa.PrivateKey) map[string]any {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(header, "bearer "), ".")
	if len(parts) != 3 || !strings.HasPrefix(header, "bearer ") {
		t.Fatalf("authorization %q", header)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature := b64(t, parts[2])
	if !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Fatal("the provider token does not verify")
	}
	var head, claims map[string]any
	_ = json.Unmarshal(b64(t, parts[0]), &head)
	_ = json.Unmarshal(b64(t, parts[1]), &claims)
	if head["alg"] != "ES256" || head["kid"] != "KEYID12345" || claims["iss"] != "TEAMID1234" {
		t.Fatalf("header %v claims %v", head, claims)
	}
	return claims
}

func TestAPNsSendsOverHTTP2WithAFreshProviderToken(t *testing.T) {
	server := newAppleServer(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	clock := time.Now()
	sender := NewAPNs("TEAMID1234", "KEYID12345", "com.mistysys.mobile", key)
	sender.Client = server.Client()
	sender.Hosts = map[string]string{db.PushEnvironmentSandbox: server.URL, db.PushEnvironmentProduction: server.URL}
	sender.Now = func() time.Time { return clock }
	notice := mentionNotice(t)
	notice.Title, notice.Who, notice.Messages, notice.Mentions, notice.Badge = "#general · Harbor", "Ana", 1, 1, 2
	token := strings.Repeat("ab", 32)
	due := db.DuePush{ID: 1, TargetID: "spt_1", Kind: db.PushKindAPNs, Environment: db.PushEnvironmentSandbox, Code: string(notice.Code),
		Token: token, ExpiresAt: clock.Add(time.Hour)}
	if outcome := sender.Send(context.Background(), due, notice); outcome.Kind != Sent {
		t.Fatalf("outcome %+v", outcome)
	}
	if server.proto != "HTTP/2.0" || server.path != "/3/device/"+token {
		t.Fatalf("%s %s", server.proto, server.path)
	}
	if server.headers.Get("apns-push-type") != "alert" || server.headers.Get("apns-topic") != "com.mistysys.mobile" ||
		server.headers.Get("apns-priority") != "10" || len(server.headers.Get("apns-collapse-id")) != 64 ||
		server.headers.Get("apns-expiration") == "" {
		t.Fatalf("headers %v", server.headers)
	}
	first := server.headers.Get("Authorization")
	verifyProviderToken(t, first, key)
	aps := server.payload["aps"].(map[string]any)
	alert := aps["alert"].(map[string]any)
	if alert["title"] != "#general · Harbor" || alert["body"] != "Ana mentioned you" || aps["badge"] != float64(2) || aps["interruption-level"] != "active" ||
		aps["thread-id"] != "spc_1" {
		t.Fatalf("aps %v", aps)
	}
	clock = clock.Add(10 * time.Minute)
	sender.Send(context.Background(), due, notice)
	if server.headers.Get("Authorization") != first {
		t.Fatal("the provider token was minted again within 20 minutes")
	}
	clock = clock.Add(11 * time.Minute)
	sender.Send(context.Background(), due, notice)
	if server.headers.Get("Authorization") == first {
		t.Fatal("a provider token older than 20 minutes was reused")
	}
	if claims := verifyProviderToken(t, server.headers.Get("Authorization"), key); int64(claims["iat"].(float64)) != clock.Unix() {
		t.Fatalf("iat %v", claims["iat"])
	}
	for _, c := range []struct {
		status int
		reason string
		want   OutcomeKind
	}{
		{http.StatusGone, "Unregistered", Gone}, {http.StatusBadRequest, "BadDeviceToken", Gone},
		{http.StatusBadRequest, "DeviceTokenNotForTopic", Gone}, {http.StatusBadRequest, "PayloadEmpty", Dropped},
		{http.StatusTooManyRequests, "TooManyRequests", Retry}, {http.StatusServiceUnavailable, "ServiceUnavailable", Retry},
		{http.StatusForbidden, "ExpiredProviderToken", Retry}, {http.StatusRequestEntityTooLarge, "PayloadTooLarge", Dropped},
	} {
		server.status, server.reason = c.status, c.reason
		outcome := sender.Send(context.Background(), due, notice)
		if outcome.Kind != c.want || !strings.Contains(outcome.Reason, c.reason) {
			t.Errorf("%d %s gave %+v", c.status, c.reason, outcome)
		}
	}
	server.status, server.reason = http.StatusForbidden, "InvalidProviderToken"
	sender.Send(context.Background(), due, notice)
	before := server.headers.Get("Authorization")
	server.status, server.reason = http.StatusOK, ""
	sender.Send(context.Background(), due, notice)
	if server.headers.Get("Authorization") == before {
		t.Fatal("a refused provider token was used again")
	}
}

func TestAppleRequestsForEachDelivery(t *testing.T) {
	payload := func(notice Notice) (AppleRequest, map[string]any) {
		request, err := BuildAppleRequest("com.mistysys.mobile", notice)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(request.Payload, &body); err != nil {
			t.Fatal(err)
		}
		return request, body["aps"].(map[string]any)
	}
	mention, _ := New(Chat, Fields{Space: "spc_1", Channel: "chn_1", Who: "Ana"})
	if request, aps := payload(mention); request.PushType != "alert" || request.Priority != 10 || aps["alert"] == nil ||
		aps["sound"] != "default" || aps["thread-id"] != "spc_1" {
		t.Fatalf("mention %s %s", request.PushType, request.Payload)
	}
	read, _ := New(Read, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1"})
	if request, aps := payload(read); request.PushType != "background" || request.Priority != 5 || aps["content-available"] != float64(1) || aps["alert"] != nil {
		t.Fatalf("read %s %s", request.PushType, request.Payload)
	}
	mention.Quiet = true
	if _, aps := payload(mention); aps["interruption-level"] != "passive" || aps["sound"] != nil {
		t.Fatalf("a quiet notice makes a sound: %v", aps)
	}
	agents, _ := New(Agents, Fields{})
	agents.NeedsYou = 2
	if _, aps := payload(agents); aps["thread-id"] != "agents" || aps["badge"] == nil {
		t.Fatalf("agents %v", aps)
	}
}
