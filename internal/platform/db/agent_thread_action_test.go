package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestWaitingRequestsRequireUnambiguousTargets(t *testing.T) {
	const approval = `{"id":"ask","type":"approval_request","requestId":"1","status":"waiting","targetItem":"cmd"}`
	const target = `{"id":"cmd","type":"command","command":"pwd"}`
	for _, items := range []string{approval, target + "," + target + "," + approval, strings.Replace(approval, `"cmd"`, `"ask"`, 1)} {
		if _, _, err := waitingRequests(json.RawMessage(`{"v":2,"invocationId":"run","items":[` + items + `]}`)); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("%s: %v", items, err)
		}
	}
	_, pending, err := waitingRequests(json.RawMessage(`{"v":2,"invocationId":"run","items":[` + target + "," + approval + `]}`))
	if err != nil || len(pending) != 1 {
		t.Fatal(pending, err)
	}
}

func TestWaitingRequestsEvidenceRestrictsApprovals(t *testing.T) {
	for _, tc := range []struct {
		kind, action string
		ok           bool
	}{
		{"command", `{"type":"command","command":"pwd","cwd":"src"}`, true},
		{"command", `{"type":"command","command":" "}`, false},
		{"file-change", `{"type":"command","command":"pwd"}`, false},
		{"file-change", `{"type":"file_change","changes":[{"path":"docs.md","kind":"edit","before":"","after":"test","replaceAll":false},{"path":"a","kind":"move","moveTo":"b"}]}`, true},
		{"file-change", `{"type":"file_change","changes":[{"path":"docs.md","kind":"update","diff":""}]}`, false},
		{"file-change", `{"type":"file_change","changes":[]}`, false},
		{"command", `{"type":"unavailable"}`, false},
		{"command", `{"type":"command","command":"` + strings.Repeat("a", 65536) + `"}`, false},
	} {
		req := storedRequest{Type: "approval_request", Kind: tc.kind, Action: json.RawMessage(tc.action)}
		if req.allows(json.RawMessage(`{"decision":"allow_once"}`)) != tc.ok || req.allows(json.RawMessage(`{"decision":"allow_always"}`)) || req.allows(json.RawMessage(`{"decision":"allow_thread"}`)) || !req.allows(json.RawMessage(`{"decision":"deny"}`)) {
			t.Errorf("invalid choices for %s", tc.kind)
		}
	}
}
