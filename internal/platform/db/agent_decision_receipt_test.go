package db

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestActorReceiptNeverExposesDecisionBody(t *testing.T) {
	for _, example := range []struct{ state, body, label string }{
		{"delivered", `{"decision":"allow_once"}`, "allow_once"},
		{"delivered", `{"kind":"input","answer":"private"}`, "input"},
		{"delivered", `{"decision":"deny_with_note","note":"private"}`, "deny"},
		{"delivered", `{"decision":"private"}`, ""},
		{"answered", `{"decision":"allow_once"}`, ""},
		{"unknown_outcome", `{"decision":"deny"}`, ""},
	} {
		a := AgentDecision{ID: "id", State: example.state, ConnectionID: "private", Decision: json.RawMessage(example.body)}
		receipt := a.Receipt()
		data, err := json.Marshal(receipt)
		if err != nil || receipt.Outcome != example.label || receipt.Decision != nil || bytes.Contains(data, []byte("private")) || string(a.Decision) != example.body {
			t.Fatalf("unsafe receipt for %s, wanted %q", example.state, example.label)
		}
	}
}
