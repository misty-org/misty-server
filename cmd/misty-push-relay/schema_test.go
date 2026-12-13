package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

func TestOnlyTheFixedCodesCross(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	target := w.register(testOrigin, key, db.PushKindAPNs)
	notice := waitingNotice(t)
	var fields map[string]any
	if err := json.Unmarshal(notice, &fields); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"text", "message", "body", "turn", "file", "content", "preview"} {
		withContent := map[string]any{}
		for name, value := range fields {
			withContent[name] = value
		}
		withContent[content] = "the words of a message"
		raw, _ := json.Marshal(withContent)
		want(t, w.call(push.RelayPushRoute, testOrigin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(time.Hour).Unix(),
			Notice: raw}), http.StatusBadRequest, push.RelayInvalid)
		want(t, w.call(push.RelayPushRoute, testOrigin, key, map[string]any{"target": target, "expires_at": w.now.Add(time.Hour).Unix(),
			"notice": json.RawMessage(notice), content: "the words of a message"}), http.StatusBadRequest, push.RelayInvalid)
	}
	unknownCode := map[string]any{}
	for name, value := range fields {
		unknownCode[name] = value
	}
	unknownCode["code"] = "chat.message"
	raw, _ := json.Marshal(unknownCode)
	want(t, w.call(push.RelayPushRoute, testOrigin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(time.Hour).Unix(), Notice: raw}),
		http.StatusBadRequest, push.RelayInvalid)
	longTitle := map[string]any{}
	for name, value := range fields {
		longTitle[name] = value
	}
	longTitle["title"] = strings.Repeat("a", 400)
	raw, _ = json.Marshal(longTitle)
	want(t, w.call(push.RelayPushRoute, testOrigin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(time.Hour).Unix(), Notice: raw}),
		http.StatusBadRequest, push.RelayInvalid)
	want(t, w.call(push.RelayTargetsRoute, testOrigin, key, map[string]any{"kind": "apns", "environment": "sandbox", "token": testToken,
		"name": "Ana's iPhone"}), http.StatusBadRequest, push.RelayInvalid)
	for _, bad := range []push.RelayTargetRequest{
		{Kind: "webpush", Environment: "sandbox", Token: testToken},
		{Kind: "apns", Environment: "", Token: testToken},
		{Kind: "apns", Environment: "sandbox", Token: "not hex at all, not hex at all, not hex"},
		{Kind: "apns", Environment: "sandbox", Token: "abcd"},
	} {
		want(t, w.call(push.RelayTargetsRoute, testOrigin, key, bad), http.StatusBadRequest, push.RelayInvalid)
	}
	running, _ := push.New(push.TurnRunning, push.Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", At: w.now})
	raw, _ = json.Marshal(running)
	want(t, w.call(push.RelayPushRoute, testOrigin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(time.Hour).Unix(), Notice: raw}),
		http.StatusBadRequest, push.RelayInvalid)
	want(t, w.call(push.RelayPushRoute, testOrigin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(-time.Second).Unix(),
		Notice: notice}), http.StatusBadRequest, push.RelayInvalid)
	if w.apple.count() != 0 {
		t.Fatalf("%d pushes went out", w.apple.count())
	}
	want(t, w.call(push.RelayPushRoute, testOrigin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(72 * time.Hour).Unix(),
		Notice: notice}), http.StatusOK, "sent")
	if got := w.apple.sent[0].ExpiresAt; !got.Equal(w.now.Add(maxExpiry)) {
		t.Fatalf("expiry %v was not capped", got)
	}
}

func TestPushesAreRateLimitedPerTargetAndPerOrigin(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	target := w.register(testOrigin, key, db.PushKindAPNs)
	for range int(targetPushRate.burst) {
		want(t, w.pushTo(testOrigin, key, target), http.StatusOK, "sent")
	}
	limited := w.pushTo(testOrigin, key, target)
	want(t, limited, http.StatusTooManyRequests, push.RelayRateLimited)
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	w.now = w.now.Add(6 * time.Second)
	want(t, w.pushTo(testOrigin, key, target), http.StatusOK, "sent")

	saved := originTargetRate
	originTargetRate = rate{perSecond: 1000, burst: 10000}
	defer func() { originTargetRate = saved }()
	other := newWorld(t)
	other.publish(testOrigin, key)
	sent, limitedAt := 0, -1
	for i := range int(originPushRate.burst) + 5 {
		token := strings.Repeat("c", 58) + strings.Repeat("0", 6-len(itoa(i))) + itoa(i)
		answer := other.registerToken(testOrigin, key, db.PushKindAPNs, token)
		got := other.pushTo(testOrigin, key, answer)
		if got.Code == http.StatusOK {
			sent++
		} else if limitedAt < 0 {
			want(t, got, http.StatusTooManyRequests, push.RelayRateLimited)
			limitedAt = i
		}
	}
	if sent != int(originPushRate.burst) || limitedAt != int(originPushRate.burst) {
		t.Fatalf("an origin sent %d pushes, first limited at %d", sent, limitedAt)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var out []byte
	for ; i > 0; i /= 10 {
		out = append([]byte{byte('0' + i%10)}, out...)
	}
	return string(out)
}

func TestEnrollmentFetchesAreRateLimited(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	for range 3 {
		w.call(push.RelayTargetsRoute, testOrigin, key, push.RelayTargetRequest{Kind: "apns", Environment: "sandbox", Token: testToken})
	}
	if w.fetched() != int(originEnrollRate.burst) {
		t.Fatalf("an unknown origin made the relay fetch %d times", w.fetched())
	}
	want(t, w.call(push.RelayTargetsRoute, testOrigin, key, push.RelayTargetRequest{Kind: "apns", Environment: "sandbox", Token: testToken}),
		http.StatusTooManyRequests, push.RelayRateLimited)
}
