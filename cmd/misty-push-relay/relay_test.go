package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const testOrigin = "misty.example.com"

var testToken = strings.Repeat("ab", 32)

type fakeApple struct {
	mu      sync.Mutex
	sent    []db.DuePush
	notices []push.Notice
	outcome push.Outcome
}

func (f *fakeApple) Send(_ context.Context, due db.DuePush, notice push.Notice) push.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, due)
	f.notices = append(f.notices, notice)
	return f.outcome
}

func (f *fakeApple) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

type world struct {
	t         *testing.T
	dir       string
	relay     *relay
	apple     *fakeApple
	handler   http.Handler
	now       time.Time
	mu        sync.Mutex
	published map[string]ed25519.PrivateKey
	fetches   int
}

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dir: t.TempDir(), apple: &fakeApple{}, now: time.Unix(1_800_000_000, 0), published: map[string]ed25519.PrivateKey{}}
	w.open()
	return w
}

func (w *world) open() {
	origins, err := openOriginBook(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	sealer, err := openSealer(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	w.relay = newRelay(origins, sealer, w.apple, w.fetch)
	w.relay.now = func() time.Time { return w.now }
	w.handler = w.relay.routes()
}

func (w *world) fetch(_ context.Context, origin string) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fetches++
	key, ok := w.published[origin]
	if !ok {
		return nil, errors.New("no key published")
	}
	return json.Marshal(push.NewRelayKey(origin, key))
}

func (w *world) publish(origin string, key ed25519.PrivateKey) {
	w.mu.Lock()
	w.published[origin] = key
	w.mu.Unlock()
}

func (w *world) fetched() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fetches
}

func (w *world) signedRequest(route, origin string, key ed25519.PrivateKey, body []byte) *http.Request {
	request := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(body))
	if err := push.SignRelayRequest(request, route, origin, key, body, w.now); err != nil {
		w.t.Fatal(err)
	}
	return request
}

func (w *world) serve(request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	w.handler.ServeHTTP(recorder, request)
	return recorder
}

func (w *world) call(route, origin string, key ed25519.PrivateKey, payload any) *httptest.ResponseRecorder {
	body, err := json.Marshal(payload)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.serve(w.signedRequest(route, origin, key, body))
}

func code(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	var answer push.RelayAnswer
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	return answer.Code
}

func want(t *testing.T, recorder *httptest.ResponseRecorder, status int, wantCode string) {
	t.Helper()
	if recorder.Code != status || (wantCode != "" && code(t, recorder) != wantCode) {
		t.Fatalf("got %d %s, want %d %s", recorder.Code, recorder.Body.String(), status, wantCode)
	}
}

func (w *world) register(origin string, key ed25519.PrivateKey, kind string) string {
	return w.registerToken(origin, key, kind, testToken)
}

func (w *world) registerToken(origin string, key ed25519.PrivateKey, kind, token string) string {
	recorder := w.call(push.RelayTargetsRoute, origin, key, push.RelayTargetRequest{Kind: kind, Environment: "sandbox", Token: token})
	want(w.t, recorder, http.StatusOK, "")
	var answer push.RelayTargetAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Target == "" {
		w.t.Fatalf("no target: %s", recorder.Body.String())
	}
	return answer.Target
}

func waitingNotice(t *testing.T) json.RawMessage {
	t.Helper()
	notice, err := push.New(push.TurnWaiting, push.Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Agent: "Scout",
		Title: "Pricing audit", At: time.Unix(1_800_000_000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (w *world) pushTo(origin string, key ed25519.PrivateKey, target string) *httptest.ResponseRecorder {
	return w.call(push.RelayPushRoute, origin, key, push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(time.Hour).Unix(),
		Notice: waitingNotice(w.t)})
}

func TestAnOriginIsEnrolledOnFirstUseAndPinned(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	target := w.register(testOrigin, key, db.PushKindAPNs)
	if w.fetched() != 1 {
		t.Fatalf("fetched the key %d times", w.fetched())
	}
	w.register(testOrigin, key, db.PushKindAPNs)
	want(t, w.pushTo(testOrigin, key, target), http.StatusOK, "sent")
	if w.fetched() != 1 {
		t.Fatalf("a pinned origin fetched its key again (%d)", w.fetched())
	}
	w.open()
	pinned, ok := w.relay.origins.key(testOrigin)
	if !ok || !pinned.Equal(key.Public().(ed25519.PublicKey)) {
		t.Fatal("the pin did not survive a restart")
	}
	want(t, w.pushTo(testOrigin, key, target), http.StatusOK, "sent")
	if w.fetched() != 1 || w.apple.count() != 2 {
		t.Fatalf("fetched %d, sent %d", w.fetched(), w.apple.count())
	}
	sent := w.apple.sent[1]
	if sent.Kind != db.PushKindAPNs || sent.Environment != "sandbox" || sent.Token != testToken || w.apple.notices[1].Agent != "Scout" {
		t.Fatalf("sent %+v %+v", sent, w.apple.notices[1])
	}
}

func TestAnOriginThatPublishesNoKeyOrAnotherKeyIsNotEnrolled(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	want(t, w.call(push.RelayTargetsRoute, testOrigin, key, push.RelayTargetRequest{Kind: "apns", Environment: "sandbox", Token: testToken}),
		http.StatusBadGateway, push.RelayUnreachable)
	w.now = w.now.Add(2 * time.Minute)
	w.publish(testOrigin, newKey(t))
	want(t, w.call(push.RelayTargetsRoute, testOrigin, key, push.RelayTargetRequest{Kind: "apns", Environment: "sandbox", Token: testToken}),
		http.StatusUnauthorized, push.RelayUnauthorized)
	if w.relay.origins.count() != 0 {
		t.Fatal("an origin was pinned to a key it did not publish")
	}
}

func TestSignaturesAreCheckedBeforeAnything(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	target := w.register(testOrigin, key, db.PushKindAPNs)
	body, _ := json.Marshal(push.RelayPushRequest{Target: target, ExpiresAt: w.now.Add(time.Hour).Unix(), Notice: waitingNotice(t)})

	tampered := w.signedRequest(push.RelayPushRoute, testOrigin, key, body)
	tampered.Body = http.NoBody
	tampered.ContentLength = 0
	want(t, w.serve(tampered), http.StatusConflict, push.RelayKeyChanged)

	otherRoute := w.signedRequest(push.RelayTargetsRoute, testOrigin, key, body)
	otherRoute.URL.Path = push.RelayPushRoute
	want(t, w.serve(otherRoute), http.StatusConflict, push.RelayKeyChanged)

	stale := w.signedRequest(push.RelayPushRoute, testOrigin, key, body)
	w.now = w.now.Add(push.RelayClockSkew + time.Second)
	want(t, w.serve(stale), http.StatusUnauthorized, push.RelayUnauthorized)

	replay := w.signedRequest(push.RelayPushRoute, testOrigin, key, body)
	want(t, w.serve(replay), http.StatusOK, "sent")
	again := httptest.NewRequest(http.MethodPost, push.RelayPushRoute, bytes.NewReader(body))
	again.Header = replay.Header.Clone()
	want(t, w.serve(again), http.StatusUnauthorized, push.RelayUnauthorized)

	unsigned := httptest.NewRequest(http.MethodPost, push.RelayPushRoute, bytes.NewReader(body))
	want(t, w.serve(unsigned), http.StatusUnauthorized, push.RelayUnauthorized)

	for _, origin := range []string{"127.0.0.1", "localhost", "relay.local", "10.0.0.8", "misty.example.com/x", "MISTY.example.com"} {
		request := w.signedRequest(push.RelayPushRoute, origin, key, body)
		want(t, w.serve(request), http.StatusUnauthorized, push.RelayUnauthorized)
	}
	if w.apple.count() != 1 {
		t.Fatalf("%d pushes went out", w.apple.count())
	}
}

func TestAChangedKeyIsRefusedUntilTheOwnerRelinks(t *testing.T) {
	w := newWorld(t)
	old, fresh := newKey(t), newKey(t)
	w.publish(testOrigin, old)
	target := w.register(testOrigin, old, db.PushKindAPNs)

	want(t, w.call(push.RelayTargetsRoute, testOrigin, fresh, push.RelayTargetRequest{Kind: "apns", Environment: "sandbox", Token: testToken}),
		http.StatusConflict, push.RelayKeyChanged)
	want(t, w.pushTo(testOrigin, fresh, target), http.StatusConflict, push.RelayKeyChanged)
	want(t, w.call(push.RelayLinkRoute, testOrigin, fresh, push.RelayLinkRequest{}), http.StatusConflict, push.RelayKeyChanged)
	want(t, w.call(push.RelayLinkRoute, testOrigin, fresh, push.RelayLinkRequest{Relink: true}), http.StatusUnauthorized, push.RelayUnauthorized)

	w.publish(testOrigin, fresh)
	w.now = w.now.Add(time.Second)
	want(t, w.call(push.RelayLinkRoute, testOrigin, fresh, push.RelayLinkRequest{Relink: true}), http.StatusTooManyRequests, push.RelayRateLimited)
	w.now = w.now.Add(11 * time.Minute)
	recorder := w.call(push.RelayLinkRoute, testOrigin, fresh, push.RelayLinkRequest{Relink: true})
	want(t, recorder, http.StatusOK, "")
	var linked push.RelayLinkAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &linked); err != nil || !linked.Linked || !linked.Relinked {
		t.Fatalf("relink answered %s", recorder.Body.String())
	}

	want(t, w.pushTo(testOrigin, old, target), http.StatusConflict, push.RelayKeyChanged)
	want(t, w.pushTo(testOrigin, fresh, target), http.StatusNotFound, push.RelayUnknownTarget)
	fresher := w.register(testOrigin, fresh, db.PushKindAPNs)
	want(t, w.pushTo(testOrigin, fresh, fresher), http.StatusOK, "sent")
	want(t, w.call(push.RelayLinkRoute, testOrigin, fresh, push.RelayLinkRequest{}), http.StatusOK, "")
	if w.apple.count() != 1 {
		t.Fatalf("%d pushes went out", w.apple.count())
	}
}

func TestATargetOpensOnlyForTheOriginThatRegisteredIt(t *testing.T) {
	w := newWorld(t)
	ours, theirs := newKey(t), newKey(t)
	w.publish(testOrigin, ours)
	w.publish("other.example.org", theirs)
	target := w.register(testOrigin, ours, db.PushKindAPNs)
	want(t, w.pushTo("other.example.org", theirs, target), http.StatusNotFound, push.RelayUnknownTarget)
	want(t, w.pushTo(testOrigin, ours, target[:len(target)-2]+"AA"), http.StatusNotFound, push.RelayUnknownTarget)
	want(t, w.pushTo(testOrigin, ours, target), http.StatusOK, "sent")
}

func TestApplesAnswersReachTheServer(t *testing.T) {
	w := newWorld(t)
	key := newKey(t)
	w.publish(testOrigin, key)
	target := w.register(testOrigin, key, db.PushKindAPNs)
	w.apple.outcome = push.Outcome{Kind: push.Gone, Reason: "apns_410"}
	want(t, w.pushTo(testOrigin, key, target), http.StatusGone, push.RelayTargetGone)
	w.apple.outcome = push.Outcome{Kind: push.Retry, RetryAfter: 90 * time.Second, Reason: "apns_503"}
	recorder := w.pushTo(testOrigin, key, target)
	want(t, recorder, http.StatusServiceUnavailable, push.RelayUnavailable)
	if recorder.Header().Get("Retry-After") != "90" {
		t.Fatalf("Retry-After %q", recorder.Header().Get("Retry-After"))
	}
	w.apple.outcome = push.Outcome{Kind: push.Dropped, Reason: "apns_400_PayloadEmpty"}
	want(t, w.pushTo(testOrigin, key, target), http.StatusBadRequest, push.RelayRefused)
}
