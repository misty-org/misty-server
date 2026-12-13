package collab

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/wire"
)

func waitForOpLogFrame(t *testing.T, c *fakeConn, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case frame := <-c.frames:
			if !frame.Text {
				continue
			}
			var msg map[string]any
			if json.Unmarshal(frame.Data, &msg) == nil && match(msg) {
				return msg
			}
		case <-deadline:
			t.Fatal("timed out waiting for expected oplog frame")
		}
	}
}

func TestOpLogRoomBroadcastAckSnapshotAndWriter(t *testing.T) {
	store := newMemoryStore()
	rooms := New(Config{
		Store: store,
		Gate: admit.Gate{
			VerifyPerson: func(token string) (admit.PersonToken, error) {
				if token == "tok_a" {
					return admit.PersonToken{UserID: "u_a", SessionID: "s_a"}, nil
				}
				return admit.PersonToken{UserID: "u_b", SessionID: "s_b"}, nil
			},
			Member: func(_ context.Context, _, userID string) (admit.Member, error) {
				return admit.Member{Name: "User " + userID}, nil
			},
			File: func(_ context.Context, _, _, userID string) (admit.FileAccess, error) {
				return admit.FileAccess{Read: true, Write: userID == "u_a"}, nil
			},
		},
		PublicURL: "https://collab.test",
	})
	defer rooms.Shutdown(context.Background())

	connA := newFakeConn("conn_a")
	sessA := rooms.Open(connA, admit.TokenCredential("tok_a"))
	sessA.Receive(wire.TextFrame(map[string]any{
		"type":    "open",
		"v":       1,
		"space":   "sp_1",
		"key":     "file:art_1",
		"options": map[string]any{"file": "art_1", "mode": "oplog"},
	}))
	<-sessA.opened
	waitForOpLogFrame(t, connA, func(m map[string]any) bool { return m["type"] == "oplog_writer" && m["writer"] == true })

	connB := newFakeConn("conn_b")
	sessB := rooms.Open(connB, admit.TokenCredential("tok_b"))
	sessB.Receive(wire.TextFrame(map[string]any{
		"type":    "open",
		"v":       1,
		"space":   "sp_1",
		"key":     "file:art_1",
		"options": map[string]any{"file": "art_1", "mode": "oplog"},
	}))
	<-sessB.opened
	waitForOpLogFrame(t, connB, func(m map[string]any) bool { return m["type"] == "oplog_synced" })

	sessA.Receive(wire.TextFrame(map[string]any{
		"type":    "oplog_append",
		"ref":     "op1",
		"payload": map[string]any{"baseRev": 0, "op": "insert"},
	}))
	waitForOpLogFrame(t, connA, func(m map[string]any) bool {
		return m["type"] == "oplog_ack" && m["ref"] == "op1" && m["seq"] == float64(1)
	})
	waitForOpLogFrame(t, connB, func(m map[string]any) bool {
		return m["type"] == "oplog_op" && m["seq"] == float64(1)
	})

	sessA.Receive(wire.TextFrame(map[string]any{
		"type":   "oplog_snapshot",
		"covers": 1,
		"data":   "c25hcHNob3Q=",
	}))
	waitForOpLogFrame(t, connA, func(m map[string]any) bool {
		return m["type"] == "oplog_snapshot_saved" && m["covers"] == float64(1)
	})

	sessB.Receive(wire.TextFrame(map[string]any{
		"type":    "oplog_append",
		"ref":     "ro1",
		"payload": map[string]any{"op": "forbidden"},
	}))
	waitForOpLogFrame(t, connB, func(m map[string]any) bool {
		return m["type"] == "error" && m["code"] == "read_only"
	})
}
