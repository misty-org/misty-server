package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestLiveKitWebhookRunsTheAloneTimerFromJoinsAndLeaves(t *testing.T) {
	h := newLiveKitHarness(t)
	h.fake.setRoom("space:s1:voice:general", "PA")

	h.send("room_started", "space:s1:voice:general", "")
	h.send("participant_joined", "space:s1:voice:general", "PA")
	h.wantTimers(5 * time.Minute)

	h.send("participant_joined", "space:s1:voice:general", "PB")
	h.wantTimers()

	h.send("participant_left", "space:s1:voice:general", "PB")
	h.wantTimers(5 * time.Minute)

	h.timers.fire()
	if got := h.fake.takeDeleted(); len(got) != 1 || got[0] != "space:s1:voice:general" {
		t.Fatalf("deleted %v, want [space:s1:voice:general]", got)
	}
	h.wantTimers()
	if len(h.watcher.rooms) != 0 {
		t.Fatalf("kept rooms after deleting: %v", h.watcher.rooms)
	}
}

func TestLiveKitWebhookRefusesUnsignedEvents(t *testing.T) {
	h := newLiveKitHarness(t)
	body := []byte(`{"event":"participant_joined","room":{"sid":"RM_general","name":"space:s1:voice:general"},"participant":{"sid":"PA"}}`)

	if code := h.sendRaw(body, ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", code)
	}
	if code := h.sendRaw(body, h.sign(body, "other secret")); code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d, want 401", code)
	}
	if code := h.sendRaw(body, h.sign([]byte(`{}`), "secret")); code != http.StatusUnauthorized {
		t.Fatalf("another body's hash: %d, want 401", code)
	}
	h.wantTimers()
	if code := h.sendRaw(body, h.sign(body, "secret")); code != http.StatusOK {
		t.Fatalf("signed: %d, want 200", code)
	}
	h.wantTimers(5 * time.Minute)
}

func TestLiveKitWebhookIgnoresAJoinArrivingAfterItsLeave(t *testing.T) {
	h := newLiveKitHarness(t)
	h.send("participant_joined", "space:s1:voice:general", "PA")
	h.send("participant_left", "space:s1:voice:general", "PB")
	h.send("participant_joined", "space:s1:voice:general", "PB")
	h.wantTimers(5 * time.Minute)
}

func TestLiveKitWebhookRoomFinishedStopsTheTimer(t *testing.T) {
	h := newLiveKitHarness(t)
	h.send("participant_joined", "space:s1:voice:general", "PA")
	h.send("room_finished", "space:s1:voice:general", "")
	h.wantTimers()
	h.timers.fire()
	if got := h.fake.takeDeleted(); len(got) != 0 {
		t.Fatalf("deleted %v after the room finished", got)
	}
}

func TestLiveKitSweepPicksUpRoomsAfterARestart(t *testing.T) {
	h := newLiveKitHarness(t)
	h.fake.setRoom("space:s1:voice:alone", "PA")
	h.fake.setRoom("space:s1:voice:general", "PB", "PC")

	h.sweep()
	h.wantTimers(5 * time.Minute)
	h.timers.fire()
	if got := h.fake.takeDeleted(); len(got) != 1 || got[0] != "space:s1:voice:alone" {
		t.Fatalf("deleted %v, want [space:s1:voice:alone]", got)
	}

	h.send("participant_left", "space:s1:voice:general", "PC")
	h.wantTimers(5 * time.Minute)
}

func TestLiveKitSweepCorrectsAMissedLeave(t *testing.T) {
	h := newLiveKitHarness(t)
	h.fake.setRoom("space:s1:voice:general", "PA")
	h.send("participant_joined", "space:s1:voice:general", "PA")
	h.send("participant_joined", "space:s1:voice:general", "PB")
	h.sweep()
	h.wantTimers()
	h.sweep()
	h.wantTimers(5 * time.Minute)
}

func TestLiveKitSweepDropsRoomsLiveKitClosed(t *testing.T) {
	h := newLiveKitHarness(t)
	h.send("participant_joined", "space:s1:voice:general", "PA")
	h.wantTimers(5 * time.Minute)

	h.sweep()
	h.wantTimers(5 * time.Minute)

	h.clock = h.clock.Add(time.Minute)
	h.sweep()
	h.wantTimers()
	if len(h.watcher.rooms) != 0 {
		t.Fatalf("kept rooms LiveKit closed: %v", h.watcher.rooms)
	}
}

func TestLiveKitDeleteFailureIsTriedAgain(t *testing.T) {
	h := newLiveKitHarness(t)
	h.fake.setRoom("space:s1:voice:general", "PA")
	h.send("participant_joined", "space:s1:voice:general", "PA")

	h.fake.failDeletes = true
	h.timers.fire()
	h.wantTimers(liveKitDeleteRetry)

	h.fake.failDeletes = false
	h.timers.fire()
	if got := h.fake.takeDeleted(); len(got) != 1 || got[0] != "space:s1:voice:general" {
		t.Fatalf("deleted %v, want [space:s1:voice:general]", got)
	}
}

func TestLiveKitRemovesMembersFromTheirSpacesVoiceRooms(t *testing.T) {
	h := newLiveKitHarness(t)
	h.fake.setRoom("space:s1:voice:general", "PA", "PB")
	h.fake.setRoom("space:s1:voice:quiet", "PB")
	h.fake.setRoom("space:s2:voice:general", "PA")
	h.fake.setRoom("space:s3:voice:general", "PA", "PC")

	if err := h.watcher.removeFromRooms(context.Background(), "space:s1:voice:", []string{"user-PA"}); err != nil {
		t.Fatal(err)
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	if len(h.fake.removed) != 1 || h.fake.removed[0] != "space:s1:voice:general/user-PA" {
		t.Fatalf("removed %v, want only user-PA from s1's general", h.fake.removed)
	}
	if len(h.fake.marked) != 1 || h.fake.marked[0] != "space:s1:voice:general/user-PA/space" {
		t.Fatalf("marked %v, want user-PA marked as no longer in the Space", h.fake.marked)
	}
}

func TestLiveKitCallRoomIsCappedAndCounted(t *testing.T) {
	h := newLiveKitHarness(t)
	full, err := h.watcher.prepareCallRoom(context.Background(), "space:s1:voice:general", "user-PA", maxVoicePeople)
	if err != nil || full {
		t.Fatalf("new room full=%v err=%v", full, err)
	}
	h.fake.setRoom("space:s1:voice:general", "P1", "P2", "P3", "P4", "P5", "P6", "P7", "P8")
	full, err = h.watcher.prepareCallRoom(context.Background(), "space:s1:voice:general", "user-P9", maxVoicePeople)
	if err != nil || !full {
		t.Fatalf("eight others full=%v err=%v", full, err)
	}
	full, err = h.watcher.prepareCallRoom(context.Background(), "space:s1:voice:general", "user-P1", maxVoicePeople)
	if err != nil || full {
		t.Fatalf("rejoining member full=%v err=%v", full, err)
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	if len(h.fake.created) != 3 {
		t.Fatalf("created %v, want three CreateRoom calls", h.fake.created)
	}
}

type fakeCallAccess map[string]bool

func (f fakeCallAccess) CallGrant(_ context.Context, userID, room string) (db.CallGrant, error) {
	allow := f[room+"/"+userID]
	return db.CallGrant{Join: allow, Speak: allow, Video: allow, Screen: allow}, nil
}

func TestLiveKitRemovesWhoeverLostTheirWayIntoASpacesVoiceRooms(t *testing.T) {
	h := newLiveKitHarness(t)
	h.fake.setRoom("space:s1:voice:general", "PA", "PB")
	h.fake.setRoom("space:s1:voice:quiet", "PB")
	h.fake.setRoom("space:s2:voice:general", "PA")

	access := fakeCallAccess{
		"space:s1:voice:general/user-PA": true,
		"space:s1:voice:quiet/user-PB":   true,
	}
	removed, err := h.watcher.removeUnallowed(context.Background(), "space:s1:voice:", access)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "user-PB" {
		t.Fatalf("removed %v, want [user-PB]", removed)
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	if len(h.fake.removed) != 1 || h.fake.removed[0] != "space:s1:voice:general/user-PB" {
		t.Fatalf("removed %v, want only user-PB from s1's general", h.fake.removed)
	}
}

type currentCallGrants map[string]db.CallGrant

func (g currentCallGrants) CallGrant(_ context.Context, userID, room string) (db.CallGrant, error) {
	return g[userID], nil
}

func TestLiveKitRechecksPublishingRightsWhileRoomRemainsOpen(t *testing.T) {
	h := newLiveKitHarness(t)
	const room = "space:s1:voice:general"
	h.fake.setRoom(room, "PA", "PB", "PC")
	access := currentCallGrants{
		"user-PA": {Join: true, Video: true},
		"user-PB": {Join: true},
	}
	removed, err := h.watcher.removeUnallowed(context.Background(), "space:s1:voice:", access)
	if err != nil || len(removed) != 1 || removed[0] != "user-PC" {
		t.Fatalf("revoked member: %v %v", removed, err)
	}
	h.fake.mu.Lock()
	a := h.fake.permissions[room+"/user-PA"]
	b := h.fake.permissions[room+"/user-PB"]
	h.fake.failPermissions = true
	h.fake.mu.Unlock()
	sources, _ := a["can_publish_sources"].([]any)
	if a["can_publish"] != true || len(sources) != 1 || sources[0] != "CAMERA" || b["can_publish"] != false || b["can_subscribe"] != true {
		t.Fatalf("room publishing grants: %v %v", a, b)
	}
	removed, err = h.watcher.removeUnallowed(context.Background(), "space:s1:voice:", access)
	if err == nil || len(removed) != 2 {
		t.Fatalf("stale sources survived failed downgrade: %v %v", removed, err)
	}
}

func TestLiveKitRechecksStaleTokensAtJoin(t *testing.T) {
	h := newLiveKitHarness(t)
	const room = "space:s1:voice:general"
	h.fake.setRoom(room, "PA", "PB")
	access := currentCallGrants{"user-PA": {Join: true}}
	old := registeredCallEnders.Swap(&callEnders{rooms: h.watcher, access: access})
	defer registeredCallEnders.Store(old)
	for _, sid := range []string{"PA", "PB"} {
		if status := h.send("participant_joined", room, sid); status != http.StatusOK {
			t.Fatalf("join returned %d", status)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.fake.mu.Lock()
		limited := h.fake.permissions[room+"/user-PA"]["can_publish"] == false
		evicted := len(h.fake.removed) == 1 && h.fake.removed[0] == room+"/user-PB"
		h.fake.mu.Unlock()
		if limited && evicted {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("stale token retained room or publishing access")
}
