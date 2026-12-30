package testkit

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// AskComputer asks one of a person's computers something over a live connection, as their other devices do, and answers
// with the host.answer. base is the server's address without /v1.
func AskComputer(t *testing.T, base, ticket string, key *ProofKey, requestID, computer, op string, args []byte) map[string]any {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/v1/realtime?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	proof := key.HostProof(security.HostRequest{RequestID: requestID, Target: computer, Op: op, Args: args})
	if err := conn.WriteJSON(map[string]any{"type": "host.request", "request_id": requestID, "target_device_id": computer,
		"op": op, "args": json.RawMessage(args), "proof": proof}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Minute))
	for {
		var got map[string]any
		if err := conn.ReadJSON(&got); err != nil {
			t.Fatalf("%s got no answer: %v", op, err)
		}
		if got["request_id"] != requestID {
			continue
		}
		if got["type"] == "host.unavailable" {
			return map[string]any{"ok": false, "error": map[string]any{"code": got["reason"], "message": ""}}
		}
		return got
	}
}
