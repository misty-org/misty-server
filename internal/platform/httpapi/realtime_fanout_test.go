package api

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func bridgeReplicas(replicas ...*RealtimeService) {
	deliver := func(payload []byte) {
		copied := append([]byte(nil), payload...)
		for _, r := range replicas {
			r.broadcastControl(copied)
		}
	}
	for _, r := range replicas {
		r.notifyControl = func(_ context.Context, payload []byte) error {
			if len(payload) > db.SpaceControlLimit {
				return db.ErrHostControlTooLarge
			}
			deliver(payload)
			return nil
		}
	}
}

func waitFrame(t *testing.T, client *RealtimeClient) map[string]any {
	t.Helper()
	select {
	case raw := <-client.Send:
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode frame %q: %v", raw, err)
		}
		return out
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for realtime frame")
		return nil
	}
}

func TestRealtimeFanoutDeliversToPeersAndSkipsOwnEcho(t *testing.T) {
	replicaA := NewRealtimeService(nil, "")
	replicaB := NewRealtimeService(nil, "")
	defer replicaA.Close()
	defer replicaB.Close()
	bridgeReplicas(replicaA, replicaB)

	clientOnA := testRealtimeClient(replicaA, "user_target", 8)
	clientOnB := testRealtimeClient(replicaB, "user_target", 8)

	// Publish typing/status/profile fanout from replicaA; replicaA skips its own echo, replicaB delivers.
	frame, _ := json.Marshal(map[string]any{"type": "typing", "space_id": "spc_1", "user_id": "user_sender", "active": true})
	replicaA.publishFanoutToUsers(realtimeFanoutTyping, []string{"user_target"}, frame)

	got := waitFrame(t, clientOnB)
	if got["type"] != "typing" || got["user_id"] != "user_sender" {
		t.Fatalf("replicaB got %v, want typing from user_sender", got)
	}
	select {
	case unexpected := <-clientOnA.Send:
		t.Fatalf("replicaA echoed its own fanout: %s", unexpected)
	case <-time.After(50 * time.Millisecond):
	}

	// DeviceRemoved on replicaA clears device and notifies client on replicaB.
	replicaB.Mu.Lock()
	clientOnB.device = &onlineDevice{ID: "dev_removed"}
	replicaB.Mu.Unlock()

	replicaA.DeviceRemoved("user_target", "dev_removed")
	got = waitFrame(t, clientOnB)
	if got["type"] != "device.removed" || got["device_id"] != "dev_removed" {
		t.Fatalf("replicaB got %v, want device.removed", got)
	}
	replicaB.Mu.RLock()
	stillAttached := clientOnB.device != nil
	replicaB.Mu.RUnlock()
	if stillAttached {
		t.Fatal("replicaB did not clear client.device on cross-replica DeviceRemoved")
	}
}

func TestRealtimeFanoutChunksLargeUserListsUnderPGNotifyLimit(t *testing.T) {
	replicaA := NewRealtimeService(nil, "")
	defer replicaA.Close()

	var mu sync.Mutex
	var payloads [][]byte
	done := make(chan struct{})
	const totalUsers = 300
	seen := map[string]bool{}
	replicaA.notifyControl = func(_ context.Context, payload []byte) error {
		if len(payload) > db.SpaceControlLimit {
			t.Errorf("payload %d exceeds PG NOTIFY limit %d", len(payload), db.SpaceControlLimit)
		}
		var msg realtimeFanout
		if err := json.Unmarshal(payload, &msg); err != nil {
			t.Errorf("unmarshal chunk: %v", err)
		}
		mu.Lock()
		payloads = append(payloads, append([]byte(nil), payload...))
		for _, id := range msg.UserIDs {
			seen[id] = true
		}
		if len(seen) == totalUsers {
			select {
			case <-done:
			default:
				close(done)
			}
		}
		mu.Unlock()
		return nil
	}

	users := make([]string, totalUsers)
	for i := range users {
		users[i] = fmt.Sprintf("usr_00000000-0000-0000-0000-%012d", i)
	}
	frame := []byte(`{"type":"status","status":{"user_id":"usr_a","status":"online"}}`)
	replicaA.publishFanoutToUsers(realtimeFanoutStatus, users, frame)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("only delivered %d/%d users", len(seen), totalUsers)
	}
	mu.Lock()
	chunks := len(payloads)
	mu.Unlock()
	if chunks < 2 {
		t.Fatalf("expected >1 chunk for %d users, got %d", totalUsers, chunks)
	}
}

func TestRealtimeVoiceStateMergesAndClearsAcrossReplicas(t *testing.T) {
	replicaA := NewRealtimeService(nil, "")
	replicaB := NewRealtimeService(nil, "")
	defer replicaA.Close()
	defer replicaB.Close()
	bridgeReplicas(replicaA, replicaB)

	clientA := testRealtimeClient(replicaA, "user_a", 4)
	clientB := testRealtimeClient(replicaB, "user_b", 4)
	inVoice(replicaA, clientA, "spc_1", "ch_1")
	inVoice(replicaB, clientB, "spc_1", "ch_1")

	replicaA.broadcastVoice("spc_1", "user_a")
	replicaB.broadcastVoice("spc_1", "user_b")

	deadline := time.Now().Add(2 * time.Second)
	for {
		replicaA.Mu.RLock()
		mergedA := replicaA.voiceChannelsLocked("spc_1")["ch_1"]
		replicaA.Mu.RUnlock()
		replicaB.Mu.RLock()
		mergedB := replicaB.voiceChannelsLocked("spc_1")["ch_1"]
		replicaB.Mu.RUnlock()
		if len(mergedA) == 2 && len(mergedB) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("voice rosters did not merge: A=%v B=%v", mergedA, mergedB)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Clearing user_b from replicaA (e.g., LiveKit webhook landed on replicaA!) clears clientB on replicaB.
	replicaA.clearVoiceInChannel("spc_1", "ch_1", "user_b")
	deadline = time.Now().Add(2 * time.Second)
	for {
		replicaB.Mu.RLock()
		bChannel := clientB.voiceChannelID
		replicaB.Mu.RUnlock()
		if bChannel == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replicaB clientB stayed in voice channel %q after remote clear", bChannel)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Clearing the whole room from replicaB clears clientA on replicaA.
	replicaB.clearVoiceChannel("spc_1", "ch_1")
	deadline = time.Now().Add(2 * time.Second)
	for {
		replicaA.Mu.RLock()
		aChannel := clientA.voiceChannelID
		replicaA.Mu.RUnlock()
		if aChannel == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replicaA clientA stayed in voice channel %q after remote room clear", aChannel)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRealtimeFanoutDoesNotBlockWhenNotifyStalls(t *testing.T) {
	replica := NewRealtimeService(nil, "")
	defer replica.Close()

	block := make(chan struct{})
	defer close(block)
	replica.notifyControl = func(ctx context.Context, _ []byte) error {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return nil
	}

	started := time.Now()
	for i := 0; i < realtimeFanoutQueueLimit+50; i++ {
		replica.publishFanout(realtimeFanout{Type: realtimeFanoutDeviceRemove, UserID: "u", DeviceID: "d"})
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("publishFanout blocked for %v while PG notify was stalled", elapsed)
	}
}
