package main

import (
	"context"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

type alertBook struct {
	mu     sync.Mutex
	open   bool
	opened int
}

func (a *alertBook) OpenPushRelayAlert(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open = true
	a.opened++
	return nil
}

func (a *alertBook) ClosePushRelayAlert(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open = false
	return nil
}

func (a *alertBook) isOpen() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.open
}

func serverSender(t *testing.T, w *world, key []byte) (*push.Relay, *alertBook) {
	t.Helper()
	server := httptest.NewServer(w.handler)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	sender := push.NewRelay(base, testOrigin, key)
	sender.Client = server.Client()
	sender.Now = func() time.Time { return w.now }
	alerts := &alertBook{}
	sender.Alerts = alerts
	return sender, alerts
}

func duePush(w *world, token string) (db.DuePush, push.Notice) {
	notice, err := push.New(push.TurnFinished, push.Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Agent: "Scout", At: w.now})
	if err != nil {
		w.t.Fatal(err)
	}
	return db.DuePush{ID: 1, TargetID: "tgt_1", Kind: db.PushKindAPNs, Environment: "production", Token: token, Code: string(notice.Code),
		ExpiresAt: w.now.Add(time.Hour)}, notice
}

func TestTheServerSendsThroughTheRelayAndRelinksAfterAKeyChange(t *testing.T) {
	w := newWorld(t)
	old, fresh := newKey(t), newKey(t)
	w.publish(testOrigin, old)
	sender, alerts := serverSender(t, w, old)
	ctx := context.Background()
	due, notice := duePush(w, testToken)

	if outcome := sender.Send(ctx, due, notice); outcome.Kind != push.Sent {
		t.Fatalf("first send: %+v", outcome)
	}
	if outcome := sender.Send(ctx, due, notice); outcome.Kind != push.Sent {
		t.Fatalf("second send: %+v", outcome)
	}
	if w.apple.count() != 2 || w.apple.sent[0].Environment != "production" || w.apple.sent[0].Token != testToken {
		t.Fatalf("relay sent %+v", w.apple.sent)
	}

	rotated, _ := serverSender(t, w, fresh)
	rotated.Alerts = alerts
	if outcome := rotated.Send(ctx, due, notice); outcome.Kind != push.Retry || outcome.RetryAfter < 10*time.Minute {
		t.Fatalf("a changed key: %+v", outcome)
	}
	if !alerts.isOpen() {
		t.Fatal("a changed key opened no server alert")
	}
	if _, err := rotated.Link(ctx, true); err == nil {
		t.Fatal("relink succeeded while the server still published its old key")
	}
	w.publish(testOrigin, fresh)
	w.now = w.now.Add(11 * time.Minute)
	answer, err := rotated.Link(ctx, true)
	if err != nil || !answer.Relinked {
		t.Fatalf("relink: %+v %v", answer, err)
	}
	if alerts.isOpen() {
		t.Fatal("relinking left the alert open")
	}
	if outcome := rotated.Send(ctx, due, notice); outcome.Kind != push.Sent {
		t.Fatalf("after relink: %+v", outcome)
	}
	if outcome := sender.Send(ctx, due, notice); outcome.Kind != push.Retry {
		t.Fatalf("the old key still sends: %+v", outcome)
	}
}

func TestATargetTheRelayForgotIsRegisteredAgain(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	sender, _ := serverSender(t, w, key)
	ctx := context.Background()
	due, notice := duePush(w, testToken)
	if outcome := sender.Send(ctx, due, notice); outcome.Kind != push.Sent {
		t.Fatalf("first: %+v", outcome)
	}
	sealer, err := newSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	w.relay.sealer = sealer
	if outcome := sender.Send(ctx, due, notice); outcome.Kind != push.Sent {
		t.Fatalf("after the relay forgot its targets: %+v", outcome)
	}
	if w.apple.count() != 2 {
		t.Fatalf("%d pushes", w.apple.count())
	}
}

func TestAGoneTokenIsGoneOnTheServerToo(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	sender, _ := serverSender(t, w, key)
	due, notice := duePush(w, testToken)
	w.apple.outcome = push.Outcome{Kind: push.Gone, Reason: "apns_410"}
	if outcome := sender.Send(context.Background(), due, notice); outcome.Kind != push.Gone {
		t.Fatalf("gone: %+v", outcome)
	}
	webpush := due
	webpush.Kind = db.PushKindWebPush
	if outcome := sender.Send(context.Background(), webpush, notice); outcome.Kind != push.Dropped {
		t.Fatalf("a Web Push target went to the relay: %+v", outcome)
	}
}
