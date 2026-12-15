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
	notice := waitingNotice(t)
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
	if alert["title"] != "Scout is waiting for you" || alert["body"] != "Pricing audit" || aps["interruption-level"] != "time-sensitive" ||
		aps["thread-id"] != "thr_1" {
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
	now := time.Unix(1_900_000_000, 0)
	running, _ := New(TurnRunning, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Agent: "Scout", Title: "Pricing audit", Doing: "Reading files", At: now})
	start, err := BuildAppleRequest("com.mistysys.mobile", db.PushKindAPNsStart, running, now)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	_ = json.Unmarshal(start.Payload, &payload)
	aps := payload["aps"].(map[string]any)
	if start.PushType != "liveactivity" || start.Topic != "com.mistysys.mobile.push-type.liveactivity" || aps["event"] != "start" ||
		aps["attributes-type"] != ActivityAttributes || aps["input-push-token"] != float64(1) || aps["stale-date"] != float64(now.Add(15*time.Minute).Unix()) {
		t.Fatalf("start %s %s", start.PushType, start.Payload)
	}
	attributes := aps["attributes"].(map[string]any)
	if aps["attributes-type"] != "MistyTurnActivityAttributes" || attributes["threadId"] != "thr_1" || attributes["channelId"] != "chn_1" || attributes["spaceId"] != "spc_1" || attributes["thread"] != "Pricing audit" || attributes["mark"] != "S" {
		t.Fatalf("ActivityKit attributes %v", attributes)
	}
	if attributes["agent"] != "Scout" || attributes["route"] != "space/spc_1/c/chn_1/t/thr_1" {
		t.Fatalf("attributes %v", attributes)
	}
	update, _ := BuildAppleRequest("com.mistysys.mobile", db.PushKindAPNsActivity, running, now)
	_ = json.Unmarshal(update.Payload, &payload)
	if aps = payload["aps"].(map[string]any); aps["event"] != "update" || update.Priority != 5 || aps["alert"] != nil {
		t.Fatalf("update %s", update.Payload)
	}
	state := aps["content-state"].(map[string]any)
	if state["state"] != "working" || state["startedAt"] != float64(now.UnixMilli()) {
		t.Fatalf("ActivityKit state %v", state)
	}
	if state["code"] != "turn.running" || state["doing"] != "Reading files" {
		t.Fatalf("content-state %v", state)
	}
	waiting, _ := New(TurnWaiting, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", At: now})
	action, err := BuildAppleRequest("com.mistysys.mobile", db.PushKindAPNsActivity, waiting, now)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(action.Payload, &payload)
	if payload["aps"].(map[string]any)["content-state"].(map[string]any)["state"] != "waiting" {
		t.Fatal("missing waiting state")
	}
	finished, _ := New(TurnFinished, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Agent: "Scout", At: now})
	end, _ := BuildAppleRequest("com.mistysys.mobile", db.PushKindAPNsActivity, finished, now)
	_ = json.Unmarshal(end.Payload, &payload)
	if aps = payload["aps"].(map[string]any); aps["event"] != "end" || aps["dismissal-date"] != float64(now.Add(15*time.Minute).Unix()) {
		t.Fatalf("end %s", end.Payload)
	}
	passive, _ := BuildAppleRequest("com.mistysys.mobile", db.PushKindAPNs, finished, now)
	_ = json.Unmarshal(passive.Payload, &payload)
	if aps = payload["aps"].(map[string]any); aps["interruption-level"] != "passive" || aps["sound"] != nil {
		t.Fatalf("finished alert %s", passive.Payload)
	}
	read, _ := New(Read, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", At: now})
	silent, _ := BuildAppleRequest("com.mistysys.mobile", db.PushKindAPNs, read, now)
	_ = json.Unmarshal(silent.Payload, &payload)
	if aps = payload["aps"].(map[string]any); silent.PushType != "background" || silent.Priority != 5 || aps["content-available"] != float64(1) || aps["alert"] != nil {
		t.Fatalf("read %s %s", silent.PushType, silent.Payload)
	}
}
