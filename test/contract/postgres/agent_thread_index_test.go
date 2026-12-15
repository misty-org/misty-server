package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func indexed(page SpaceAgentThreadPage, id string) *SpaceAgentThread {
	for i := range page.Threads {
		if page.Threads[i].ID == id {
			return &page.Threads[i]
		}
	}
	return nil
}

func TestTheSpaceThreadIndexListsOnlyWhatEachMemberReads(t *testing.T) {
	f := newAgentThreadFixture(t)
	channels, err := f.database.SpaceConversations(f.ctx, f.bob.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mainChannel string
	for _, ch := range channels {
		if ch.IsOrchestrator {
			mainChannel = ch.ID
		}
	}
	if mainChannel == "" {
		t.Fatal("missing Space orchestrator")
	}
	stranger := f.outsider(t)
	single, _, err := f.database.CreateSpaceChannel(f.ctx, f.bob.ID, f.space.ID, NewSpaceChannel{
		Title: "mine", Audience: ChannelAudienceSingle, AgentID: bobAgentID})
	if err != nil {
		t.Fatal(err)
	}
	title := "Pricing audit"
	audit, err := f.database.CreateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, AgentThreadInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.database.SpaceAgentThreads(f.ctx, stranger.ID, f.space.ID, "", 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone outside the Space read its thread index: %v", err)
	}
	bobs, err := f.database.SpaceAgentThreads(f.ctx, f.bob.ID, f.space.ID, "", 0)
	if err != nil || len(bobs.Threads) != 4 || bobs.Next != "" {
		t.Fatalf("bob's index = %+v, %v; want the channel's two threads and his Single's main thread and the Space orchestrator", bobs, err)
	}
	var singleMain string
	for _, thread := range bobs.Threads {
		if thread.ConversationID == mainChannel && thread.Main && thread.AgentID != nil {
			continue
		}
		if thread.ConversationID == single.ID {
			singleMain = thread.ID
		}
		if thread.AgentID == nil || *thread.AgentID != bobAgentID {
			t.Fatalf("a thread in bob's index lost its agent: %+v", thread)
		}
	}
	if singleMain == "" {
		t.Fatal("bob's index left out his own Single channel")
	}
	for _, user := range []*User{f.alice, f.carol} {
		page, err := f.database.SpaceAgentThreads(f.ctx, user.ID, f.space.ID, "", 0)
		if err != nil || len(page.Threads) != 3 || indexed(page, singleMain) != nil {
			t.Fatalf("%s's index = %+v, %v; want the shared channel's two threads, the orchestrator and nobody's Single", user.Email, page, err)
		}
		if got := indexed(page, audit.ID); got == nil || got.Title == nil || *got.Title != title || got.Main {
			t.Fatalf("%s's index shows the audit as %+v", user.Email, got)
		}
	}
}

func TestTheSpaceThreadIndexPagesByActivityAndKeepsPinsAndRunsOnTheFirstPage(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.bob": f.bob.ID}
	initial, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, "", 0)
	if err != nil || len(initial.Threads) != 2 {
		t.Fatalf("expected channel and orchestrator, %v", err)
	}
	var orchestrator string
	for _, row := range initial.Threads {
		if row.ConversationID != f.channel.ID && row.Main {
			orchestrator = row.ID
		}
	}
	if orchestrator == "" {
		t.Fatal("missing orchestrator thread")
	}
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_agent_threads SET updated_at=now()-interval '2 days',created_at=now()-interval '2 days' WHERE id=$1`, orchestrator); err != nil {
		t.Fatal(err)
	}
	ids := []string{f.main.ID}
	for i := 0; i < 4; i++ {
		thread, err := f.database.CreateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, AgentThreadInput{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, thread.ID)
	}
	for i, id := range ids {
		if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_agent_threads SET updated_at=now()-make_interval(mins => $2),
			created_at=now()-interval '1 day' WHERE id=$1`, id, 10*(len(ids)-i)); err != nil {
			t.Fatal(err)
		}
	}
	oldest := ids[0]

	first, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, "", 2)
	if err != nil || len(first.Threads) != 2 || first.Next == "" || first.Threads[0].ID != ids[4] || first.Threads[1].ID != ids[3] {
		t.Fatalf("the first page = %+v, %v; want the two newest threads and a cursor", first, err)
	}
	second, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, first.Next, 2)
	if err != nil || len(second.Threads) != 2 || second.Threads[0].ID != ids[2] || second.Threads[1].ID != ids[1] || second.Next == "" {
		t.Fatalf("the second page = %+v, %v", second, err)
	}
	last, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, second.Next, 2)
	if err != nil || len(last.Threads) != 2 || last.Threads[0].ID != oldest || last.Threads[1].ID != orchestrator || last.Next != "" {
		t.Fatalf("the last page = %+v, %v", last, err)
	}
	if _, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, "not a cursor", 2); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a made-up cursor = %v", err)
	}

	order := "a0"
	pin, err := f.database.SetAgentThreadPinned(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, ids[1], true, &order)
	if err != nil || pin.PinnedAt == nil || pin.PinOrder == nil || *pin.PinOrder != "a0" {
		t.Fatalf("pinning = %+v, %v", pin, err)
	}
	f.send(t, f.bob, oldest, "bob-1", "i.bob", conns)
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_agent_leases SET granted_at=now()-interval '1 hour' WHERE thread_id=$1`, oldest); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_agent_messages SET created_at=now()-interval '1 hour' WHERE thread_id=$1`, oldest); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_agent_threads SET updated_at=now()-interval '1 hour' WHERE id=$1`, oldest); err != nil {
		t.Fatal(err)
	}
	carols, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, "", 1)
	if err != nil || len(carols.Threads) != 3 || carols.Threads[0].ID != ids[4] {
		t.Fatalf("carol's first page = %+v, %v; want the newest, then her pin and the running thread", carols, err)
	}
	if _, err := f.database.SetAgentThreadPinned(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, ids[3], true, &order); err != nil {
		t.Fatal(err)
	}
	boundary, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, "", 1)
	if err != nil || indexed(boundary, ids[3]) == nil {
		t.Fatalf("the pin at the cursor was omitted: %v", err)
	}
	if pinned := indexed(carols, ids[1]); pinned == nil || pinned.PinnedAt == nil {
		t.Fatalf("carol's pin = %+v", pinned)
	}
	running := indexed(carols, oldest)
	if running == nil || running.LeaseUserID == nil || *running.LeaseUserID != f.bob.ID || running.RunState == nil ||
		*running.RunState != AgentRunWorking || running.RunSenderUserID == nil || *running.RunSenderUserID != f.bob.ID {
		t.Fatalf("the running thread = %+v", running)
	}
	alices, err := f.database.SpaceAgentThreads(f.ctx, f.alice.ID, f.space.ID, "", 0)
	if err != nil || indexed(alices, ids[1]).PinnedAt != nil {
		t.Fatalf("carol's pin showed in alice's index: %+v, %v", indexed(alices, ids[1]), err)
	}

	if events := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='read.agent_thread'
		AND entity_id=$1 AND actor_user_id=$2 AND payload ? 'pinned_at'`, ids[1], f.carol.ID); events != 1 {
		t.Fatalf("pinning recorded %d private read events", events)
	}
	bad := "not allowed!"
	if _, err := f.database.SetAgentThreadPinned(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, ids[2], true, &bad); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a pin order outside the key alphabet = %v", err)
	}
	if unpinned, err := f.database.SetAgentThreadPinned(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, ids[1], false, nil); err != nil ||
		unpinned.PinnedAt != nil || unpinned.PinOrder != nil {
		t.Fatalf("unpinning = %+v, %v", unpinned, err)
	}
	stranger := f.outsider(t)
	if _, err := f.database.SetAgentThreadPinned(f.ctx, stranger.ID, f.space.ID, f.channel.ID, ids[1], true, nil); err == nil {
		t.Fatal("someone outside the Space pinned a thread")
	}
}

func TestOnlyTheRunsConnectionSetsItsStateAndTheTurnKeepsHowItEnded(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID}
	thread := f.main.ID
	device := "dev_0b6f4f3e-8a35-4c55-9a62-5c8b7e2a1d90"
	if _, err := f.database.HelloAccountDevice(f.ctx, f.bob.ID, "", AccountDevice{ID: device, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetDeviceRemoteControl(f.ctx, f.bob.ID, device, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.EnterDevicePresence(f.ctx, f.bob.ID, device, "i.bob", PresenceHost); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.SetDeviceReadiness(f.ctx, "i.bob", f.bob.ID, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	if got := text(t, f.database, `SELECT COALESCE(device_id,'') FROM space_agent_leases WHERE thread_id=$1`, thread); got != device {
		t.Fatalf("the run's computer = %q, want %q", got, device)
	}
	if told := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.lease'
		AND entity_id=$1 AND payload->>'device_id'=$2`, thread, device); told != 1 {
		t.Fatalf("the lease event named the computer %d times", told)
	}

	if _, err := f.database.SetAgentRunState(f.ctx, f.alice.ID, "i.alice", thread, AgentRunApproval); !errors.Is(err, ErrAgentNotRunner) {
		t.Fatalf("someone without the run set its state: %v", err)
	}
	if _, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob-phone", thread, AgentRunApproval); !errors.Is(err, ErrAgentNotRunner) {
		t.Fatalf("the runner's other connection set the state: %v", err)
	}
	if _, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob", thread, "sleeping"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a state outside the set = %v", err)
	}
	change, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob", thread, AgentRunApproval)
	if err != nil || !change.Changed || change.State != AgentRunApproval || change.ConversationID != f.channel.ID {
		t.Fatalf("asking for an approval = %+v, %v", change, err)
	}
	if again, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob", thread, AgentRunApproval); err != nil || again.Changed {
		t.Fatalf("the same state again = %+v, %v; want no change", again, err)
	}
	if waiting := count(t, f.database, `SELECT count(*) FROM space_agent_leases WHERE thread_id=$1 AND waiting_since IS NOT NULL`, thread); waiting != 1 {
		t.Fatal("waiting for an approval didn't note when the wait began")
	}
	if told := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.state' AND entity_id=$1`, thread); told != 1 {
		t.Fatalf("the state was told %d times, want once", told)
	}
	for _, state := range []string{AgentRunApproval, AgentRunInput} {
		if _, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob", thread, state); err != nil {
			t.Fatal(err)
		}
		// A realtime state hint on its own is not a saved, actionable request.
		for user, can := range map[*User]bool{f.bob: false, f.alice: false, f.carol: false} {
			page, err := f.database.SpaceAgentThreads(f.ctx, user.ID, f.space.ID, "", 0)
			got := indexed(page, thread)
			if err != nil || got == nil || got.RunState == nil || *got.RunState != state || got.CanApprove != can ||
				got.LeaseDeviceID == nil || *got.LeaseDeviceID != device {
				t.Fatalf("%s sees the waiting run as %+v, %v; want %s with can_approve %v", user.Email, got, err, state, can)
			}
		}
	}
	if _, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob", thread, AgentRunWorking); err != nil {
		t.Fatal(err)
	}
	if waiting := count(t, f.database, `SELECT count(*) FROM space_agent_leases WHERE thread_id=$1 AND waiting_since IS NULL AND run_state='working'`, thread); waiting != 1 {
		t.Fatal("working again kept the wait")
	}

	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	turn := AgentTurn{Body: bodyFor("the reply"), TurnNonce: "turn-1", ConnectionID: "i.bob", Outcome: "limited"}
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, turn); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an outcome on a turn that isn't done = %v", err)
	}
	turn.Done = true
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, turn); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("limited with no time = %v", err)
	}
	turn.Outcome = "exploded"
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, turn); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an outcome outside the set = %v", err)
	}
	turn.Outcome, turn.LimitedUntil = "limited", &until
	if _, released, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, turn); err != nil || !released {
		t.Fatalf("storing a limited turn: released %v, %v", released, err)
	}
	page, err := f.database.SpaceAgentThreads(f.ctx, f.carol.ID, f.space.ID, "", 0)
	got := indexed(page, thread)
	if err != nil || got == nil || got.LeaseUserID != nil || got.RunState != nil || got.LastOutcome == nil || *got.LastOutcome != "limited" ||
		got.LastOutcomeAt == nil || got.LimitedUntil == nil || !got.LimitedUntil.Equal(until) ||
		got.LastOutcomeBy == nil || *got.LastOutcomeBy != f.bob.ID {
		t.Fatalf("after the limited turn the thread reads %+v, %v", got, err)
	}

	f.send(t, f.bob, thread, "bob-2", "i.bob", conns)
	if _, err := f.database.StopAgentTurn(f.ctx, f.bob.ID, thread); err != nil {
		t.Fatal(err)
	}
	stopped := AgentTurn{Body: bodyFor("cut short"), TurnNonce: "turn-2", ConnectionID: "i.bob", Done: true, Outcome: "done"}
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, stopped); err != nil {
		t.Fatal(err)
	}
	if outcome := text(t, f.database, `SELECT last_outcome||'/'||(limited_until IS NULL)::text FROM space_agent_threads WHERE id=$1`, thread); outcome != "stopped/true" {
		t.Fatalf("a stopped turn ended as %q", outcome)
	}
	if told := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.outcome' AND entity_id=$1`, thread); told != 2 {
		t.Fatalf("outcomes were told %d times, want 2", told)
	}
}
