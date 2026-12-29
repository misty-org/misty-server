package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestTheHostConnectionIsNoPresence(t *testing.T) {
	s := NewRealtimeService(nil, "")
	host := &RealtimeClient{sessionClient: db.SessionClientHost, UserID: "ana", Send: make(chan []byte, 4), Done: make(chan struct{}), host: true, eventPrefix: "host."}
	s.Register(host)
	s.Mu.Lock()
	status := s.connectionStatusLocked("ana")
	s.Mu.Unlock()
	if status != "offline" {
		t.Fatalf("status with only the host = %q", status)
	}
	if wantsEvent(host, "message.created") || wantsEvent(host, db.PermissionsEvent) {
		t.Fatal("the host gets no Space events that aren't for it")
	}
	if !wantsEvent(host, db.SharedWorkspaceEvent) {
		t.Fatal("the host hears nothing of shared workspaces")
	}
	app := testRealtimeClient(s, "ana", 4)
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
	s.deliver(host, []byte(`{"type":"presence","space_id":"s1"}`))
	if len(host.Send) != 0 {
		t.Fatalf("the host was sent %d frames that are the person's", len(host.Send))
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
	if len(app.Send) != 1 || len(host.Send) != 0 {
		t.Fatalf("app got %d, host got %d", len(app.Send), len(host.Send))
	}
	s.Mu.RLock()
	connected = s.appConnectedLocked("ana")
	s.Mu.RUnlock()
	if !connected {
		t.Fatal("the app's connection is the person")
	}
}

func TestAComputerHearsOfStoppedRunsAndChangedDocuments(t *testing.T) {
	kinds := func(event db.AccountEvent) (types, ids []string) {
		for _, raw := range hostNews(event) {
			if !forHost(raw) {
				t.Fatalf("a computer doesn't get %s", raw)
			}
			var frame struct {
				Event struct {
					Type     string `json:"type"`
					EntityID string `json:"entity_id"`
				} `json:"event"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatal(err)
			}
			types, ids = append(types, frame.Event.Type), append(ids, frame.Event.EntityID)
		}
		return types, ids
	}
	if types, ids := kinds(db.AccountEvent{Topic: db.AccountTopicRuns, ID: "run_1"}); !slices.Equal(types, []string{"runs"}) || !slices.Equal(ids, []string{"run_1"}) {
		t.Fatalf("a stopped run = %v %v", types, ids)
	}
	if types, _ := kinds(db.AccountEvent{Topic: db.AccountTopicMemory, ID: "x"}); len(types) != 0 {
		t.Fatalf("news of memory = %v", types)
	}
	if types, ids := kinds(db.AccountEvent{Topic: db.AccountTopicBotQuestion, ID: "q_1"}); !slices.Equal(types, []string{"bot_question"}) || !slices.Equal(ids, []string{"q_1"}) {
		t.Fatalf("an answered question = %v %v", types, ids)
	}
	for _, topic := range []string{db.AccountTopicAutomation, db.AccountTopicDeviceConfirmed, db.AccountTopicDeviceRevoked, db.AccountTopicRecoveryCompleted} {
		if types, ids := kinds(db.AccountEvent{Topic: topic, ID: "x"}); !slices.Equal(types, []string{topic}) || !slices.Equal(ids, []string{"x"}) {
			t.Fatalf("news of %s = %v %v", topic, types, ids)
		}
	}
	if types, ids := kinds(db.AccountEvent{Topic: "reset"}); !slices.Equal(types, hostTopics) || strings.Join(ids, "") != "" {
		t.Fatalf("after a gap = %v %v", types, ids)
	}
}
