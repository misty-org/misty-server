package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestEveryConnectionGetsAnIDNamingItsServer(t *testing.T) {
	s := NewRealtimeService(nil, "")
	first := testRealtimeClient(s, "ana", 4)
	second := testRealtimeClient(s, "ana", 4)
	if first.ConnectionID == "" || first.ConnectionID == second.ConnectionID {
		t.Fatalf("connection ids = %q, %q", first.ConnectionID, second.ConnectionID)
	}
	if db.AgentConnectionInstance(first.ConnectionID) != s.instanceID {
		t.Fatalf("%q doesn't name this server %q", first.ConnectionID, s.instanceID)
	}
	if !s.Live("ana", first.ConnectionID) || s.Live("bo", first.ConnectionID) || s.Live("ana", "elsewhere.x") {
		t.Fatal("Live answered for the wrong person or connection")
	}
	if local, live := s.Holder(first.ConnectionID); !local || !live {
		t.Fatalf("Holder(own live connection) = %v, %v", local, live)
	}
	if local, _ := s.Holder("another-server.abc"); local {
		t.Fatal("another server's connection was taken for this one's")
	}
	s.Unregister(first)
	if local, live := s.Holder(first.ConnectionID); !local || live {
		t.Fatalf("Holder(own closed connection) = %v, %v", local, live)
	}
	if !s.UserLive("ana") || s.UserLive("bo") {
		t.Fatal("UserLive is wrong")
	}
	s.Unregister(second)
	if s.UserLive("ana") {
		t.Fatal("ana has no connection left")
	}
}

func TestALeaseIsHeldByItsConnectionUntilItCloses(t *testing.T) {
	s := NewRealtimeService(nil, "")
	runner := testRealtimeClient(s, "ana", 4)
	s.holdAgentLease(runner.ConnectionID, "thread-1")
	s.Mu.RLock()
	held := runner.agentLeases["thread-1"]
	s.Mu.RUnlock()
	if !held {
		t.Fatal("the lease was not held on the connection")
	}
	s.dropAgentLease(runner.ConnectionID, "thread-1")
	s.Mu.RLock()
	held = runner.agentLeases["thread-1"]
	s.Mu.RUnlock()
	if held {
		t.Fatal("the lease outlived its release")
	}
	s.holdAgentLease(runner.ConnectionID, "thread-2")
	s.Unregister(runner)
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	if runner.agentLeases != nil || s.connections[runner.ConnectionID] != nil {
		t.Fatal("a closed connection kept its lease")
	}
}

func TestOnlyTheRunnersConnectionRelaysTurnEvents(t *testing.T) {
	s := NewRealtimeService(nil, "")
	runner := testRealtimeClient(s, "ana", 4)
	watcher := testRealtimeClient(s, "bo", 4)
	frame, _ := json.Marshal(map[string]any{"type": "agent_turn_event", "thread_id": "thread-1", "turn_nonce": "turn-1",
		"event": map[string]any{"step": "a step"}})
	s.HandleClientMessage(runner, frame)
	if events := realtimeEvents(watcher); len(events) != 0 {
		t.Fatalf("a connection without the lease relayed %d events", len(events))
	}
}

func TestTurnEventFramesMustBeJSONAndSmall(t *testing.T) {
	good := agentThreadFrame{Type: "agent_turn_event", ThreadID: "thread-1", TurnNonce: "turn-1", Event: json.RawMessage(`{"step":"Running npm test"}`)}
	if !parseAgentTurnEvent(good) {
		t.Fatal("an event was refused")
	}
	for name, change := range map[string]func(*agentThreadFrame){
		"no thread":     func(f *agentThreadFrame) { f.ThreadID = "" },
		"no turn nonce": func(f *agentThreadFrame) { f.TurnNonce = "" },
		"no event":      func(f *agentThreadFrame) { f.Event = nil },
		"a null event":  func(f *agentThreadFrame) { f.Event = json.RawMessage(`null`) },
		"not JSON":      func(f *agentThreadFrame) { f.Event = json.RawMessage(`Running npm test`) },
		"too big":       func(f *agentThreadFrame) { f.Event = json.RawMessage(`"` + strings.Repeat("x", 17<<10) + `"`) },
	} {
		frame := good
		change(&frame)
		if parseAgentTurnEvent(frame) {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAgentThreadErrorsSayWhatHappened(t *testing.T) {
	for err, want := range map[error]string{
		db.ErrAgentNotRunner:                  `"code":"not_runner"`,
		db.ErrAgentTurnStored:                 `"code":"turn_exists"`,
		db.ErrAgentThreadBusy:                 `"code":"busy"`,
		db.ErrAgentNotNext:                    `"code":"not_next"`,
		db.ErrAgentNoConnection:               `"code":"connection_required"`,
		db.ErrAgentSenderOnline:               `"code":"sender_online"`,
		db.ErrAgentMainThread:                 `"code":"main_thread"`,
		db.AgentSessionStaleError{Version: 7}: `"version":7`,
		db.ErrSpaceInvalid:                    `"code":"invalid_request"`,
		db.ErrSpaceNotFound:                   `"code":"not_found"`,
		db.ErrAgentProjectMember:              `"code":"project_member_required"`,
	} {
		recorder := httptest.NewRecorder()
		writeAgentThreadError(recorder, err)
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("%v wrote %d %s, want %s", err, recorder.Code, recorder.Body.String(), want)
		}
	}
}

func TestARunRefusedForProjectMembershipSaysSoWithForbidden(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeSpaceError(recorder, db.ErrAgentProjectMember)
	if recorder.Code != 403 || !strings.Contains(recorder.Body.String(), `"code":"project_member_required"`) {
		t.Fatalf("wrote %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestAnAnswerToAnAgentCardIsCheckedBeforeItIsRelayed(t *testing.T) {
	frame := func(decision string) agentThreadFrame {
		return agentThreadFrame{Type: "agent_answer", ThreadID: "thread", RequestID: "request", Decision: []byte(decision)}
	}
	if got, ok := parseAgentAnswer(frame(`{"decision":"allow_once","note":"dropped"}`)); !ok || got.Decision != "allow_once" || got.Note != "" {
		t.Fatalf("allow once = %+v, %v", got, ok)
	}
	if got, ok := parseAgentAnswer(frame(`{"decision":"deny_with_note","note":"not that folder"}`)); !ok || got.Note != "not that folder" {
		t.Fatalf("deny with note = %+v, %v", got, ok)
	}
	for _, bad := range []string{`{"decision":"deny_with_note"}`, `{"decision":"approve_everything"}`, `"allow_once"`, ``,
		`{"decision":"deny_with_note","note":"` + strings.Repeat("x", agentAnswerNoteLimit+1) + `"}`} {
		if _, ok := parseAgentAnswer(frame(bad)); ok {
			t.Fatalf("%q was accepted", bad)
		}
	}
	missing := frame(`{"decision":"deny"}`)
	missing.RequestID = ""
	if _, ok := parseAgentAnswer(missing); ok {
		t.Fatal("an answer naming no request was accepted")
	}
}

func TestAnAnswerThatCantBeRelayedIsRefusedToItsSender(t *testing.T) {
	s := NewRealtimeService(nil, "")
	answerer := testRealtimeClient(s, "bo", 4)
	for decision, code := range map[string]string{
		`{"decision":"allow_once"}`:         "not_running",
		`{"decision":"approve_everything"}`: "invalid",
	} {
		frame, _ := json.Marshal(map[string]any{"type": "agent_answer", "thread_id": "thread-1",
			"request_id": "request:1", "decision": json.RawMessage(decision)})
		s.HandleClientMessage(answerer, frame)
		events := realtimeEvents(answerer)
		if len(events) != 1 {
			t.Fatalf("%s: %d frames came back, want one refusal", decision, len(events))
		}
		var refused map[string]string
		if err := json.Unmarshal(events[0], &refused); err != nil {
			t.Fatal(err)
		}
		if refused["type"] != "agent_answer_refused" || refused["thread_id"] != "thread-1" ||
			refused["request_id"] != "request:1" || refused["code"] != code {
			t.Fatalf("%s: refusal = %v", decision, refused)
		}
	}
	nameless, _ := json.Marshal(map[string]any{"type": "agent_answer", "thread_id": "thread-1",
		"decision": json.RawMessage(`{"decision":"deny"}`)})
	s.HandleClientMessage(answerer, nameless)
	if events := realtimeEvents(answerer); len(events) != 0 {
		t.Fatalf("an answer naming no request got %d frames back", len(events))
	}
}

func TestAnAnswerGoesOnlyToTheConnectionHoldingTheLease(t *testing.T) {
	s := NewRealtimeService(nil, "")
	host := &RealtimeClient{UserID: "ana", Send: make(chan []byte, 4), Done: make(chan struct{}), host: true, eventPrefix: "host."}
	s.Register(host)
	app := testRealtimeClient(s, "ana", 4)
	phone := testRealtimeClient(s, "ana", 4)
	phone.sessionClient = db.SessionClientPhone
	if s.Live("ana", phone.ConnectionID) {
		t.Fatal("a phone cannot own an engine lease")
	}
	testRealtimeClient(s, "bo", 4)
	targets := s.answerTargets(host.ConnectionID)
	if len(targets) != 1 || targets[0] != host {
		t.Fatalf("answer for a host-held turn went to %d connections, want the host alone", len(targets))
	}
	if got := s.answerTargets(app.ConnectionID); len(got) != 1 || got[0] != app {
		t.Fatal("an answer for a turn Misty holds didn't go to that connection")
	}
	if got := s.answerTargets("gone"); got != nil {
		t.Fatal("an answer for a closed connection found somewhere to go")
	}
}
