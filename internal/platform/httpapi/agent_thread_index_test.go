package api

import (
	"testing"
	"time"
)

func TestATurnStateFrameNamesOneOfTheRunStates(t *testing.T) {
	for raw, want := range map[string]string{
		`{"type":"agent_turn_state","thread_id":"t1","turn_nonce":"n1","state":"approval"}`: "approval",
		`{"type":"agent_turn_state","thread_id":"t1","state":"input"}`:                      "input",
		`{"type":"agent_turn_state","thread_id":"t1","turn_nonce":"n1","waiting":true}`:     "approval",
		`{"type":"agent_turn_state","thread_id":"t1","turn_nonce":"n1","waiting":false}`:    "working",
	} {
		frame, ok := parseAgentTurnState([]byte(raw))
		if !ok || frame.State != want {
			t.Errorf("%s = %+v, %v; want %s", raw, frame, ok, want)
		}
	}
	for _, raw := range []string{
		`{"type":"agent_turn_state","thread_id":"t1","state":"sleeping"}`,
		`{"type":"agent_turn_state","thread_id":"t1"}`,
		`{"type":"agent_turn_state","state":"working"}`,
		`not json`,
	} {
		if _, ok := parseAgentTurnState([]byte(raw)); ok {
			t.Errorf("%s was taken as a run state", raw)
		}
	}
}

func TestTurnStatesFromOneConnectionAreCappedPerWindow(t *testing.T) {
	s := NewRealtimeService(nil, "")
	runner := testRealtimeClient(s, "ana", 4)
	now := time.Now()
	for i := 0; i < agentTurnStateBurst; i++ {
		if !s.allowTurnState(runner, now) {
			t.Fatalf("state %d within the window was refused", i+1)
		}
	}
	if s.allowTurnState(runner, now.Add(time.Second)) {
		t.Fatal("a connection set more states than a window allows")
	}
	if !s.allowTurnState(runner, now.Add(agentTurnStateWindow)) {
		t.Fatal("a new window still refused the connection")
	}
}

func TestATurnStateFromAConnectionWithoutTheLeaseIsIgnored(t *testing.T) {
	s := NewRealtimeService(nil, "")
	watcher := testRealtimeClient(s, "bo", 4)
	s.HandleClientMessage(watcher, []byte(`{"type":"agent_turn_state","thread_id":"t1","turn_nonce":"n1","state":"approval"}`))
	if events := realtimeEvents(watcher); len(events) != 0 {
		t.Fatalf("a turn state from a connection without the lease answered with %d frames", len(events))
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	if watcher.turnStateCount != 0 {
		t.Fatal("a connection without the lease used up its turn states")
	}
}
