package db

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

// Only the attempt's monitor ends. An actual lease and reply are exercised here,
// without a model, a host process or a provider account.
func TestScheduleCancelPreservesLiveRun(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID
	host := testDevice(2)
	if _, err := db.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, true); err != nil {
		t.Fatal(err)
	}
	const conn = "i.schedule.monitor"
	if _, err := db.EnterDevicePresence(ctx, user, host.ID, conn, PresenceHost); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetDeviceReadiness(ctx, conn, user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}

	schedule, err := db.UpsertSpaceSchedule(ctx, user, space, SpaceScheduleInput{
		ConversationID: channel, Target: host.ID, Name: "Review", Prompt: "Private draft", Schedule: "@daily", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	history := func() []ScheduleAttempt {
		t.Helper()
		entries, err := db.SpaceScheduleHistory(ctx, user, space, schedule.ID, schedule.ConfigVersion)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	start := func() string {
		t.Helper()
		thread, err := db.RunSpaceScheduleNowIfCurrent(ctx, user, space, schedule.ID, schedule.ConfigVersion)
		if err != nil {
			t.Fatal(err)
		}
		return thread
	}
	stop := func(id string) (ScheduleAttempt, error) {
		return db.CancelSpaceScheduleAttempt(ctx, user, space, schedule.ID, id, schedule.ConfigVersion)
	}
	first := start()
	queued := history()[0]
	if _, err = stop(queued.ID); !errors.Is(err, ErrScheduleAttemptNotRunning) {
		t.Fatalf("queued attempt: %v", err)
	}
	queue, err := db.AgentThreadQueue(ctx, user, space, channel, first)
	if err != nil || len(queue) != 1 {
		t.Fatalf("queue: %v %+v", err, queue)
	}
	sent, err := db.ClaimAgentQueueEntry(ctx, user, space, channel, first, queue[0].ID, AgentClaim{ConnectionID: conn}, fakeAgentConnections{conn: user})
	if err != nil || !sent.Lease || sent.Message == nil {
		t.Fatalf("claim: %v", err)
	}
	running := history()[0]
	if running.Status != "running" || running.ID != queued.ID {
		t.Fatalf("wrong run: %+v", running)
	}
	for _, tc := range []struct {
		name, actor, spaceID, scheduleID, id, version string
		want                                          error
	}{
		{"owner", f.alice.ID, space, schedule.ID, running.ID, schedule.ConfigVersion, ErrSpaceNotFound},
		{"space", user, "other", schedule.ID, running.ID, schedule.ConfigVersion, ErrSpaceNotFound},
		{"schedule", user, space, "other", running.ID, schedule.ConfigVersion, ErrSpaceNotFound},
		{"attempt", user, space, schedule.ID, "other", schedule.ConfigVersion, ErrSpaceNotFound},
		{"thread", user, space, schedule.ID, running.ThreadID, schedule.ConfigVersion, ErrSpaceNotFound},
		{"stale", user, space, schedule.ID, running.ID, "old", ErrScheduleChanged},
	} {
		if _, err := db.CancelSpaceScheduleAttempt(ctx, tc.actor, tc.spaceID, tc.scheduleID, tc.id, tc.version); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	before, err := db.ListSpaceSchedules(ctx, user, space)
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := stop(running.ID)
	want := running
	want.Status = "canceled"
	if err != nil || canceled != want || history()[0] != want {
		t.Fatalf("monitor: %+v %v", canceled, err)
	}
	if _, err = stop(running.ID); !errors.Is(err, ErrScheduleAttemptNotRunning) {
		t.Fatalf("duplicate cancellation: %v", err)
	}
	after, err := db.ListSpaceSchedules(ctx, user, space)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("schedule changed: %v", err)
	}
	if _, _, err := db.PostAgentTurn(ctx, user, space, channel, first, AgentTurn{
		ReplyTo: sent.Message.ID, ConnectionID: conn, TurnNonce: "reply", Done: true,
		Body: json.RawMessage(`{"v":2,"done":true,"message":{"state":"completed","content":"reviewed"}}`),
	}); err != nil {
		t.Fatalf("lease was interrupted: %v", err)
	}
	second := start()
	entries := history()
	if len(entries) != 2 || entries[0].ThreadID != second || entries[0].Status != "queued" || entries[1] != want {
		t.Fatalf("later reply or dispatch changed monitored history: %+v", entries)
	}
}
