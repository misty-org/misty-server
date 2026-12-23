package api

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHTTPRequestsShareTheSessionsLimits(t *testing.T) {
	w := newHostTestWorld(t)
	limited := 0
	for range hostRequestBurst + 5 {
		_, body := w.askTestBody(t, "op.unknown", `{}`)
		if w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)) == "rate_limited" {
			limited++
		}
	}
	if limited == 0 || limited > 5 {
		t.Fatalf("%d requests of a burst of %d were refused", limited, hostRequestBurst+5)
	}

	s := NewRealtimeService(nil, "")
	for range hostAskedPerConnection {
		if !s.addAsker(&RealtimeClient{SessionID: "ses_many"}) {
			t.Fatal("refused too early")
		}
	}
	if s.addAsker(&RealtimeClient{SessionID: "ses_many"}) {
		t.Fatal("one session may ask for any number of things at once")
	}
	if !s.addAsker(&RealtimeClient{SessionID: "ses_other"}) {
		t.Fatal("another session is held up")
	}
}

func TestARequestLimitIsForgottenOnceItIsFullAgain(t *testing.T) {
	limit, now := hostBuckets{burst: hostRequestBurst, refill: hostRequestRefill}, time.Now()
	limit.take("ses_old", now.Add(-2*limit.refilled()))
	limit.take("ses_new", now)
	limit.swept = now.Add(-2 * time.Minute)
	limit.take("ses_new", now)
	if limit.buckets["ses_old"] != nil || limit.buckets["ses_new"] == nil {
		t.Fatalf("limits = %v", limit.buckets)
	}
}

func TestAFolderOfPicturesLeavesRoomForAStop(t *testing.T) {
	w := newHostTestWorld(t)
	w.hostServer.Unregister(w.host)
	client := func() *RealtimeClient {
		client := w.askTestClient()
		client.SessionID = w.phone.SessionID
		return client
	}
	for picture := range hostFileRequestBurst {
		_, body := w.askTestBody(t, "files.thumbnail", `{"path":"/a.jpg","size":256}`)
		if got := w.askCode(t, w.ask(t.Context(), client(), body)); got != "asleep" {
			t.Fatalf("picture %d: %q", picture, got)
		}
	}
	limited := askTestAnswer{}
	for range hostFileRequestRefill {
		_, body := w.askTestBody(t, "files.thumbnail", `{"path":"/a.jpg","size":256}`)
		if limited = askTestWait(t, w.ask(t.Context(), client(), body)); limited.Error.Code == "rate_limited" {
			break
		}
	}
	if limited.Error.Code != "rate_limited" || limited.Error.Message == "" {
		t.Fatalf("a session may ask for files without end: %+v", limited.Error)
	}
	w.request(t, w.phone, "turn.stop", `{}`)
	if got := hostTestFrame(t, w.phone); got["type"] != "host.unavailable" {
		t.Fatalf("the stop was held up by the pictures: %v", got)
	}
}

func TestArgumentsWithinTheLimitArePassedOnWhateverTheyHold(t *testing.T) {
	w := newHostTestWorld(t)
	args := `{"path":"` + strings.Repeat("&<>", (hostArgsLimit-11)/3) + `"}`
	requestID := hostTestID("req")
	body, err := relayJSON(map[string]any{"request_id": requestID, "op": "files.trash", "args": json.RawMessage(args),
		"proof": w.key.proof(t, requestID, hostTestLaptop, "files.trash", []byte(args), time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	answered := w.ask(t.Context(), w.askTestClient(), body)
	select {
	case payload := <-w.host.Send:
		if !bytes.Contains(payload, []byte(args)) {
			t.Fatal("the computer got other arguments")
		}
	case answer := <-answered:
		t.Fatalf("%d bytes of arguments were refused: %+v", len(args), answer.Error)
	case <-time.After(5 * time.Second):
		t.Fatal("the computer was not asked")
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
	askTestWait(t, answered)
}

func TestEditingOnAnotherComputerHasItsOwnLimitAndNeedsTwoFactor(t *testing.T) {
	for op, want := range map[string]bool{
		"project.folders": true, "project.part": true, "project.call": true, "project.subscribe": true,
		"project.lsp.status": true, "project.lsp.start": true, "project.lsp.send": true, "project.lsp.stop": true, "project.lsp.install": true,
		"project.": false, "project.lsp": false, "project.lsp.poll": false, "project.grant": false, "project.call.chunk": false, "project.wait": false,
	} {
		if hostOpAllowed(op) != want || hostOpNeedsTwoFactor(op) != want {
			t.Errorf("%q: allowed %v, needs two-factor %v, want %v", op, hostOpAllowed(op), hostOpNeedsTwoFactor(op), want)
		}
	}

	w := newHostTestWorld(t)
	w.hostServer.Unregister(w.host)
	limited := ""
	for range hostProjectRequestBurst + 2*hostProjectRequestRefill {
		if limited = hostTestAskRefusal(t, w, "project.part"); limited == "rate_limited" {
			break
		}
	}
	if limited != "rate_limited" {
		t.Fatalf("typing may ask without end: %q", limited)
	}
	if got := hostTestAskRefusal(t, w, "turn.stop"); got != "asleep" {
		t.Fatalf("the stop was held up by the typing: %q", got)
	}
	if args, ok := hostArgs([]byte(`{"chunk":"` + strings.Repeat("a", hostArgsLimit) + `"}`)); ok {
		t.Fatalf("a part of %d bytes was passed on", len(args))
	}
}

// hostTestAskRefusal asks over HTTP, as a phone does, and says why it was refused.
func hostTestAskRefusal(t *testing.T, w *hostTestWorld, op string) string {
	t.Helper()
	client := w.askTestClient()
	client.SessionID = w.phone.SessionID
	_, body := w.askTestBody(t, op, `{}`)
	return w.askCode(t, w.ask(t.Context(), client, body))
}
