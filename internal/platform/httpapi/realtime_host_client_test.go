package api

import (
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestTheAgentsHostConnectionHoldsLeasesButIsNoPresence(t *testing.T) {
	s := NewRealtimeService(nil, "")
	host := &RealtimeClient{sessionClient: db.SessionClientHost, UserID: "ana", Send: make(chan []byte, 4), Done: make(chan struct{}), host: true, eventPrefix: "host."}
	s.Register(host)
	if !s.Live("ana", host.ConnectionID) {
		t.Fatal("the host's connection must count for leases")
	}
	if s.UserLive("ana") {
		t.Fatal("the host's connection alone isn't the person being here")
	}
	s.Mu.Lock()
	status := s.connectionStatusLocked("ana")
	s.Mu.Unlock()
	if status != "offline" {
		t.Fatalf("status with only the host = %q", status)
	}
	if wantsEvent(host, "message.created") {
		t.Fatal("the host gets no Space events")
	}
	app := testRealtimeClient(s, "ana", 4)
	if !s.UserLive("ana") {
		t.Fatal("the app's connection is the person")
	}
	s.Mu.Lock()
	status = s.connectionStatusLocked("ana")
	s.Mu.Unlock()
	if status != "online" {
		t.Fatalf("status with the app = %q", status)
	}
	s.Unregister(app)
	s.Unregister(host)
}

func TestTheAgentsHostConnectionHearsOnlyWhatIsForIt(t *testing.T) {
	s := NewRealtimeService(nil, "")
	host := &RealtimeClient{sessionClient: db.SessionClientHost, UserID: "ana", Send: make(chan []byte, 8), Done: make(chan struct{}), host: true, eventPrefix: "host."}
	s.Register(host)
	defer s.Unregister(host)
	s.SendToUsers([]string{"ana"}, []byte(`{"type":"voice","space_id":"s1"}`))
	s.deliver(host, []byte(`{"type":"agent_turn_event","thread_id":"t1"}`))
	s.deliver(host, []byte(`{"type":"presence","space_id":"s1"}`))
	if len(host.Send) != 0 {
		t.Fatalf("the host was sent %d frames that are the person's", len(host.Send))
	}
	s.deliver(host, []byte(`{"type":"agent_stop","thread_id":"t1"}`))
	if len(host.Send) != 1 {
		t.Fatal("a stop for the turn the host runs must reach it")
	}
	s.Mu.RLock()
	connected := s.appConnectedLocked("ana")
	s.Mu.RUnlock()
	if connected {
		t.Fatal("only the host is connected, so the person isn't")
	}
	app := testRealtimeClient(s, "ana", 4)
	defer s.Unregister(app)
	s.SendToUsers([]string{"ana"}, []byte(`{"type":"voice","space_id":"s1"}`))
	if len(app.Send) != 1 || len(host.Send) != 1 {
		t.Fatalf("app got %d, host got %d", len(app.Send), len(host.Send))
	}
	s.Mu.RLock()
	connected = s.appConnectedLocked("ana")
	s.Mu.RUnlock()
	if !connected {
		t.Fatal("the app's connection is the person")
	}
}
