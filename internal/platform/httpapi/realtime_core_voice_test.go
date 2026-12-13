package api

import (
	"encoding/json"
	"testing"
)

func TestCoreVoiceTurnHolderQueueAndPromotion(t *testing.T) {
	rt := NewRealtimeService(nil, "")
	ana := &RealtimeClient{UserID: "user_ana", ConnectionID: "inst.c1", voiceSpaceID: "sp1", voiceChannelID: "vc1", Send: make(chan []byte, 16)}
	ben := &RealtimeClient{UserID: "user_ben", ConnectionID: "inst.c2", voiceSpaceID: "sp1", voiceChannelID: "vc1", Send: make(chan []byte, 16)}
	rt.Mu.Lock()
	rt.clients[ana] = struct{}{}
	rt.clients[ben] = struct{}{}
	rt.connections[ana.ConnectionID] = ana
	rt.connections[ben.ConnectionID] = ben
	rt.Mu.Unlock()

	// Ana acquires Core's turn.
	rt.acquireCoreVoiceTurn(ana, "sp1", "vc1")
	var msg map[string]any
	if err := json.Unmarshal(<-ana.Send, &msg); err != nil {
		t.Fatal(err)
	}
	if msg["type"] != "core.voice.state" || msg["state"] != "listening" || msg["holder_user_id"] != "user_ana" {
		t.Fatalf("unexpected state after Ana acquire: %+v", msg)
	}
	<-ben.Send // drain Ben's copy

	// Ben presses hotkey while Ana holds the turn -> busy + queued.
	rt.acquireCoreVoiceTurn(ben, "sp1", "vc1")
	if err := json.Unmarshal(<-ben.Send, &msg); err != nil {
		t.Fatal(err)
	}
	if msg["type"] != "core.voice.busy" || msg["holder_user_id"] != "user_ana" || msg["queued"] != true {
		t.Fatalf("expected core.voice.busy for Ben, got %+v", msg)
	}
	<-ben.Send // drain state update
	<-ana.Send // drain state update

	// Ana updates state to speaking, then releases -> Ben is promoted to listening.
	rt.updateCoreVoiceState(ana, "sp1", "vc1", "speaking")
	if err := json.Unmarshal(<-ana.Send, &msg); err != nil {
		t.Fatal(err)
	}
	if msg["state"] != "speaking" {
		t.Fatalf("expected speaking, got %+v", msg)
	}
	<-ben.Send

	rt.releaseCoreVoiceTurn(ana, "sp1", "vc1")
	if err := json.Unmarshal(<-ben.Send, &msg); err != nil {
		t.Fatal(err)
	}
	if msg["state"] != "listening" || msg["holder_user_id"] != "user_ben" {
		t.Fatalf("expected Ben promoted to listening, got %+v", msg)
	}
	<-ana.Send

	// Ben leaves voice -> Core returns to deafened.
	rt.leaveVoice(ben)
	if err := json.Unmarshal(<-ana.Send, &msg); err != nil {
		t.Fatal(err)
	}
	if msg["state"] != "deafened" || msg["holder_user_id"] != nil {
		t.Fatalf("expected deafened after Ben leaves, got %+v", msg)
	}
}

func TestVoiceTokensNeedTheMemberInACallTheOrchestratorJoined(t *testing.T) {
	rt := NewRealtimeService(nil, "")
	ana := &RealtimeClient{UserID: "user_ana", ConnectionID: "inst.c1", voiceSpaceID: "sp1", voiceChannelID: "vc1", Send: make(chan []byte, 16)}
	rt.Mu.Lock()
	rt.clients[ana] = struct{}{}
	rt.Mu.Unlock()
	if rt.InCoreVoiceCall("user_ana", "sp1") {
		t.Fatal("in a call without the orchestrator")
	}
	rt.Mu.Lock()
	rt.coreVoiceJoined = map[string]bool{coreVoiceKey("sp1", "vc1"): true}
	rt.Mu.Unlock()
	if !rt.InCoreVoiceCall("user_ana", "sp1") {
		t.Fatal("in the orchestrator's call")
	}
	if rt.InCoreVoiceCall("user_ben", "sp1") || rt.InCoreVoiceCall("user_ana", "sp2") {
		t.Fatal("someone else, or another Space")
	}
}

func TestOnlyATaskReportIsCarriedIntoHubsChat(t *testing.T) {
	if id, _, ok := coreReport(json.RawMessage(`{"report":{"taskId":"task_1"}}`)); !ok || id != "task_1" {
		t.Fatalf("a report = %q, %v", id, ok)
	}
	for _, other := range []string{``, `{}`, `{"tasks":[]}`, `{"report":{}}`, `nonsense`} {
		if _, _, ok := coreReport(json.RawMessage(other)); ok {
			t.Fatalf("%q was read as a report", other)
		}
	}
}
