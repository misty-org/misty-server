package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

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

func TestArgumentsWithinTheLimitArePassedOnWhateverTheyHold(t *testing.T) {
	w := newHostTestWorld(t)
	args := `{"path":"` + strings.Repeat("&<>", (hostArgsLimit-11)/3) + `"}`
	requestID := hostTestID("req")
	// Marshalling would write these characters in a longer form.
	frame, err := relayJSON(map[string]any{"type": "host.request", "request_id": requestID, "target_device_id": hostTestLaptop,
		"op": "workspace.files.change", "args": json.RawMessage(args),
		"proof": w.key.proof(t, requestID, hostTestLaptop, "workspace.files.change", []byte(args), time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	w.phoneServer.HandleClientMessage(w.phone, frame)
	select {
	case payload := <-w.host.Send:
		if !bytes.Contains(payload, []byte(args)) {
			t.Fatal("the computer got other arguments")
		}
	case answer := <-w.phone.Send:
		t.Fatalf("%d bytes of arguments were refused: %s", len(args), answer)
	case <-time.After(5 * time.Second):
		t.Fatal("the computer was not asked")
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
}

func TestEditingOnAnotherComputerHasItsOwnLimitAndNeedsTwoFactor(t *testing.T) {
	for op, want := range map[string]bool{
		"project.folders": true, "project.part": true, "project.call": true, "project.subscribe": true,
		"project.": false, "project.lsp": false, "project.lsp.start": false, "project.grant": false, "project.call.chunk": false, "project.wait": false,
	} {
		if hostOpAllowed(op) != want || hostOpNeedsTwoFactor(op) != want {
			t.Errorf("%q: allowed %v, needs two-factor %v, want %v", op, hostOpAllowed(op), hostOpNeedsTwoFactor(op), want)
		}
	}

	w := newHostTestWorld(t)
	w.hostServer.Unregister(w.host)
	limited := ""
	for range hostProjectRequestBurst + 2*hostProjectRequestRefill {
		if limited = hostTestRefusal(t, w.phone, w.request(t, w.phone, "project.part", `{}`)); limited == "rate_limited" {
			break
		}
	}
	if limited != "rate_limited" {
		t.Fatalf("typing may ask without end: %q", limited)
	}
	if got := hostTestRefusal(t, w.phone, w.request(t, w.phone, "turn.stop", `{}`)); got != "unavailable:asleep" {
		t.Fatalf("the stop was held up by the typing: %q", got)
	}
	if args, ok := hostArgs([]byte(`{"chunk":"` + strings.Repeat("a", hostArgsLimit) + `"}`)); ok {
		t.Fatalf("a part of %d bytes was passed on", len(args))
	}
}

func TestWorkspaceOpsNeedTwoFactor(t *testing.T) {
	for op, want := range map[string]bool{
		"workspace.files.list": true, "workspace.files.change": true, "workspaces.list": true, "app.wait": true,
		"workspace.files.": false, "workspace.files.List": false, "workspace.files.list\n": false, "files.list": false, "folder.write": false,
	} {
		if hostOpAllowed(op) != want || hostOpNeedsTwoFactor(op) != want {
			t.Errorf("%q: allowed %v, needs two-factor %v, want %v", op, hostOpAllowed(op), hostOpNeedsTwoFactor(op), want)
		}
	}
	if hostOpNeedsTwoFactor("status.get") || !hostOpAllowed("status.get") {
		t.Error("status.get changed")
	}

	w := newHostTestWorld(t)
	on, failure := false, error(nil)
	w.phoneServer.hosts.secondFactor = func(context.Context, string) (bool, error) { return on, failure }
	ask := func() string { return w.request(t, w.phone, "workspace.files.list", `{}`) }
	if got := hostTestRefusal(t, w.phone, ask()); got != "two_factor_required" {
		t.Fatalf("without two-factor: %q", got)
	}
	failure = errors.New("no database")
	if got := hostTestRefusal(t, w.phone, ask()); got != "internal_error" {
		t.Fatalf("when it can't be checked: %q", got)
	}
	hostTestQuiet(t, w.host)
	on, failure = true, nil
	ask()
	if asked := hostTestFrame(t, w.host); asked["two_factor_verified"] != true {
		t.Fatalf("the host was asked %v", asked)
	}
}
