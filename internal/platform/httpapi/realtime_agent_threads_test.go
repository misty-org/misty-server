package api

import (
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func channelSealedBytes(epoch uint64, body string) []byte {
	out := append([]byte("MSC1"), make([]byte, 8)...)
	binary.BigEndian.PutUint64(out[4:12], epoch)
	return append(out, body...)
}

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
		"epoch": 0, "sealed": channelSealedBytes(0, "a step")})
	s.HandleClientMessage(runner, frame)
	if events := realtimeEvents(watcher); len(events) != 0 {
		t.Fatalf("a connection without the lease relayed %d events", len(events))
	}
}

func TestTurnEventFramesMustBeSealedAndSmall(t *testing.T) {
	good := agentThreadFrame{Type: "agent_turn_event", ThreadID: "thread-1", TurnNonce: "turn-1", Epoch: 2, Sealed: channelSealedBytes(2, "step")}
	if !parseAgentTurnEvent(good) {
		t.Fatal("a sealed frame was refused")
	}
	for name, change := range map[string]func(*agentThreadFrame){
		"no thread":         func(f *agentThreadFrame) { f.ThreadID = "" },
		"no turn nonce":     func(f *agentThreadFrame) { f.TurnNonce = "" },
		"plain text":        func(f *agentThreadFrame) { f.Sealed = []byte("Running npm test in the clear") },
		"a different epoch": func(f *agentThreadFrame) { f.Epoch = 3 },
		"too big":           func(f *agentThreadFrame) { f.Sealed = channelSealedBytes(2, strings.Repeat("x", 17<<10)) },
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
		db.ErrEpochRefused:                    `"code":"key_rotation_needed"`,
		db.ErrSpaceInvalid:                    `"code":"invalid_request"`,
		db.ErrSpaceNotFound:                   `"code":"not_found"`,
	} {
		recorder := httptest.NewRecorder()
		writeAgentThreadError(recorder, err)
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("%v wrote %d %s, want %s", err, recorder.Code, recorder.Body.String(), want)
		}
	}
}
