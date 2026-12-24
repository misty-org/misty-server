package api

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/misty-org/misty-server/test/testkit"
)

func TestRealtimeFanoutOverRealPostgresListenNotify(t *testing.T) {
	if os.Getenv("TEST_DB_HOST") == "" {
		t.Skip("requires a test database")
	}
	database := testkit.OpenDatabase(t)

	replicaA := NewRealtimeService(database, database.DSN)
	replicaB := NewRealtimeService(database, database.DSN)
	if err := replicaA.Start(); err != nil {
		t.Fatalf("replicaA.Start(): %v", err)
	}
	t.Cleanup(func() { _ = replicaA.Close() })
	if err := replicaB.Start(); err != nil {
		t.Fatalf("replicaB.Start(): %v", err)
	}
	t.Cleanup(func() { _ = replicaB.Close() })

	clientA := testRealtimeClient(replicaA, "user_pg_1", 8)
	clientB := testRealtimeClient(replicaB, "user_pg_1", 8)

	// Fan out a profile update from replicaA -> arrives at replicaB over PG NOTIFY, not echoed on replicaA.
	frame, _ := json.Marshal(map[string]any{
		"type":    "profile",
		"profile": map[string]any{"user_id": "user_pg_2", "avatar_version": 7},
	})
	replicaA.publishFanoutToUsers(realtimeFanoutProfile, []string{"user_pg_1"}, frame)

	got := waitFrame(t, clientB)
	if got["type"] != "profile" {
		t.Fatalf("replicaB got %v, want profile", got)
	}
	select {
	case unexpected := <-clientA.Send:
		t.Fatalf("replicaA echoed its own PG fanout: %s", unexpected)
	case <-time.After(100 * time.Millisecond):
	}

	// Fan out DeviceRemoved from replicaA -> clears device and delivers on replicaB over PG NOTIFY.
	replicaB.Mu.Lock()
	clientB.device = &onlineDevice{ID: "dev_pg_removed"}
	replicaB.Mu.Unlock()

	replicaA.DeviceRemoved("user_pg_1", "dev_pg_removed")
	got = waitFrame(t, clientB)
	if got["type"] != "device.removed" || got["device_id"] != "dev_pg_removed" {
		t.Fatalf("replicaB got %v, want device.removed", got)
	}
	replicaB.Mu.RLock()
	stillAttached := clientB.device != nil
	replicaB.Mu.RUnlock()
	if stillAttached {
		t.Fatal("replicaB did not clear device over PG NOTIFY")
	}
}
