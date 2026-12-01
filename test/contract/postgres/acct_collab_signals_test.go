package db

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/collab"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func acctCollabSignals(t *testing.T, dsn string) func(settle time.Duration) []map[string]string {
	t.Helper()
	listener := pq.NewListener(dsn, time.Second, time.Minute, nil)
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.Listen("misty_space_control"); err != nil {
		t.Fatal(err)
	}
	return func(settle time.Duration) []map[string]string {
		out := []map[string]string{}
		for {
			select {
			case notification := <-listener.Notify:
				var payload map[string]string
				if notification != nil && json.Unmarshal([]byte(notification.Extra), &payload) == nil && payload["kind"] != "" {
					out = append(out, payload)
				}
			case <-time.After(settle):
				return out
			}
		}
	}
}

func TestAcctCollabEndSignalsNameWhatEnded(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	signals := acctCollabSignals(t, database.DSN)
	if err := database.SignalCollabSessionEnded(ctx, ""); err == nil {
		t.Fatal("SignalCollabSessionEnded(\"\") was accepted")
	}
	if got := signals(300 * time.Millisecond); len(got) != 0 {
		t.Fatalf("refused signals still reached rooms: %v", got)
	}
	if err := database.SignalCollabSessionEnded(ctx, "sess_acct"); err != nil {
		t.Fatal(err)
	}
	got := signals(time.Second)
	if len(got) != 1 || got[0]["kind"] != CollabSignalSessionEnded || got[0]["session_id"] != "sess_acct" {
		t.Fatalf("signals = %v", got)
	}
}

func acctCollabLockKey(roomID string) (int64, int64) {
	sum := sha256.Sum256([]byte("misty:collab-room:" + roomID))
	key := binary.BigEndian.Uint64(sum[:8])
	return int64(key >> 32), int64(uint32(key))
}

func TestAcctACollabStoreThatLosesItsLockConnectionSaysSoAndRecovers(t *testing.T) {
	f := newRolesFixture(t, "acct-collab-lost")
	store, peer := f.database.CollabStore(), f.database.CollabStore()
	defer store.Close()
	defer peer.Close()
	lost := make(chan struct{}, 1)
	store.OnLost = func() { lost <- struct{}{} }
	held, err := store.CreateRoom(f.ctx, f.space.ID, "acct:held", collab.Options{})
	if err != nil {
		t.Fatal(err)
	}
	next, err := store.CreateRoom(f.ctx, f.space.ID, "acct:next", collab.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.ClaimRoom(f.ctx, held.ID); err != nil || !got {
		t.Fatalf("ClaimRoom() = %v, %v", got, err)
	}
	high, low := acctCollabLockKey(held.ID)
	if ended := count(t, f.database, `SELECT count(*) FROM (SELECT pg_terminate_backend(pid, 5000) FROM pg_locks
		WHERE locktype='advisory' AND granted AND classid::bigint=$1 AND objid::bigint=$2 AND objsubid=1) ended`, high, low); ended != 1 {
		t.Fatalf("ended %d lock connections, want the store's one", ended)
	}
	if _, err := store.ClaimRoom(f.ctx, next.ID); err == nil {
		t.Fatal("a claim over a dead lock connection succeeded")
	}
	select {
	case <-lost:
	case <-time.After(5 * time.Second):
		t.Fatal("OnLost was never called after the lock connection died")
	}
	if got, err := peer.ClaimRoom(f.ctx, held.ID); err != nil || !got {
		t.Fatalf("the room stayed held after its lock connection died: %v, %v", got, err)
	}
	if got, err := store.ClaimRoom(f.ctx, next.ID); err != nil || !got {
		t.Fatalf("the store did not recover with a new lock connection: %v, %v", got, err)
	}
	if got, err := store.ClaimRoom(f.ctx, held.ID); err != nil || got {
		t.Fatalf("the store took back a room its peer now holds: %v, %v", got, err)
	}
}
