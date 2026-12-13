package realtimeauth

import (
	"net/http"
	"testing"
	"time"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type trio struct {
	l             *live
	ana, bo, cy   *apitest.Person
	shared        string
	anaS, boS, cS *socket
}

func sharedTrio(t *testing.T) *trio {
	t.Helper()
	l := startLive(t)
	ana, bo, cy := l.Person("ana"), l.Person("bo"), l.Person("cy")
	shared := ana.Space("Shared")
	ana.Invite(shared, bo)
	return &trio{l: l, ana: ana, bo: bo, cy: cy, shared: shared, anaS: l.connect(t, ana), boS: l.connect(t, bo), cS: l.connect(t, cy)}
}

func presenceIn(spaceID string) func(message) bool {
	return func(m message) bool { return m.kind() == "presence" && m.text("space_id") == spaceID }
}

func viewers(m message) map[string]map[string]any {
	out := map[string]map[string]any{}
	list, _ := m["viewers"].([]any)
	for _, raw := range list {
		viewer, _ := raw.(map[string]any)
		id, _ := viewer["user_id"].(string)
		out[id] = viewer
	}
	return out
}

func TestPingIsAnsweredWithPong(t *testing.T) {
	l := startLive(t)
	s := l.connect(t, l.Person("ana"))
	s.send(map[string]any{"type": "ping"})
	if got := s.waitType("pong"); got.kind() != "pong" {
		t.Fatalf("got %v", got)
	}
	if err := s.conn.WriteMessage(1, []byte("not json")); err != nil {
		t.Fatal(err)
	}
	s.flush()
}

func TestPresenceIsSharedOnlyAmongTheSpacesViewers(t *testing.T) {
	r := sharedTrio(t)
	r.anaS.send(map[string]any{"type": "viewing", "space_id": r.shared, "active": true, "place": "app", "item_id": "whiteboard"})
	first, _ := r.anaS.until(presenceIn(r.shared))
	if viewer := viewers(first)[r.ana.ID]; viewer == nil || viewer["place"] != "app" || viewer["item_id"] != "whiteboard" {
		t.Fatalf("presence %v", first)
	}

	r.cS.send(map[string]any{"type": "viewing", "space_id": r.shared, "active": true})
	r.boS.send(map[string]any{"type": "viewing", "space_id": r.shared, "active": false, "place": "app", "item_id": "../escape"})
	got, _ := r.anaS.until(func(m message) bool { return presenceIn(r.shared)(m) && len(viewers(m)) == 2 })
	seen := viewers(got)
	if seen[r.cy.ID] != nil {
		t.Fatalf("a stranger joined another Space's presence: %v", got)
	}
	if bo := seen[r.bo.ID]; bo == nil || bo["active"] != false || bo["place"] != "app" || bo["item_id"] != nil {
		t.Fatalf("bo's presence %v", got)
	}
	none(t, r.cS.flush(), presenceIn(r.shared), "a stranger received another Space's presence")

	r.boS.send(map[string]any{"type": "viewing", "space_id": r.shared, "active": true, "place": "nowhere", "item_id": "x"})
	got, _ = r.anaS.until(func(m message) bool {
		bo := viewers(m)[r.bo.ID]
		return presenceIn(r.shared)(m) && bo != nil && bo["active"] == true
	})
	if bo := viewers(got)[r.bo.ID]; bo["place"] != nil {
		t.Fatalf("an unknown place was passed on: %v", got)
	}

	_ = r.boS.conn.Close()
	r.anaS.until(func(m message) bool { return presenceIn(r.shared)(m) && len(viewers(m)) == 1 })

	r.anaS.send(map[string]any{"type": "viewing", "space_id": ""})
	r.anaS.flush()
}

func typingFrom(userID string, active bool) func(message) bool {
	return func(m message) bool {
		return m.kind() == "typing" && m.text("user_id") == userID && m["active"] == active
	}
}

func TestTypingReachesTheSpacesMembersOnly(t *testing.T) {
	r := sharedTrio(t)
	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "active": true})
	r.anaS.flush()
	got := r.boS.waitType("typing")
	if got.text("user_id") != r.ana.ID || got.text("space_id") != r.shared || got["active"] != true {
		t.Fatalf("typing %v", got)
	}
	none(t, r.cS.flush(), func(m message) bool { return m.kind() == "typing" }, "a stranger saw typing")
	none(t, r.anaS.flush(), func(m message) bool { return m.kind() == "typing" }, "typing echoed to its own author")

	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "active": false})
	r.boS.until(typingFrom(r.ana.ID, false))

	r.cS.send(map[string]any{"type": "typing", "space_id": r.shared, "active": true})
	r.cS.flush()
	none(t, r.boS.flush(), typingFrom(r.cy.ID, true), "a stranger's typing reached the Space")

	r.boS.send(map[string]any{"type": "typing", "space_id": r.shared, "conversation_id": "no-such-conversation", "active": true})
	r.boS.flush()
	none(t, r.anaS.flush(), func(m message) bool { return m.kind() == "typing" && m.text("conversation_id") != "" },
		"typing in an unknown conversation was passed on")

	r.anaS.send(map[string]any{"type": "typing", "space_id": "", "active": true})
	r.anaS.flush()
}

func TestTypingStaysOutOfABlockedDirectChat(t *testing.T) {
	r := sharedTrio(t)
	var direct struct {
		ID string `json:"id"`
	}
	r.ana.Do(http.MethodPost, "/v1/spaces/"+r.shared+"/conversations", map[string]string{"audience": "direct", "user_id": r.bo.ID},
		apitest.Key()).Want(http.StatusCreated).Decode(&direct)
	inDirect := func(active bool) func(message) bool {
		return func(m message) bool { return typingFrom(r.ana.ID, active)(m) && m.text("conversation_id") == direct.ID }
	}
	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "conversation_id": direct.ID, "active": true})
	r.boS.until(inDirect(true))
	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "conversation_id": direct.ID, "active": false})
	r.boS.until(inDirect(false))

	r.bo.Do(http.MethodPut, "/v1/blocks/"+r.ana.ID, nil, apitest.Key()).Want(http.StatusNoContent)
	time.Sleep(300 * time.Millisecond)
	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "conversation_id": direct.ID, "active": true})
	r.anaS.flush()
	none(t, r.boS.flush(), inDirect(true), "typing reached the one who blocked its sender")
}

func TestTypingLeftOpenIsClearedWhenTheConnectionCloses(t *testing.T) {
	r := sharedTrio(t)
	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "active": true})
	r.boS.until(typingFrom(r.ana.ID, true))
	_ = r.anaS.conn.Close()
	r.boS.until(typingFrom(r.ana.ID, false))
}

func agentsFrom(userID string) func(message) bool {
	return func(m message) bool { return m.kind() == "agents" && m.text("user_id") == userID }
}

func TestAgentStatusReachesMembersCleaned(t *testing.T) {
	r := sharedTrio(t)
	r.anaS.send(map[string]any{"type": "agents", "space_id": r.shared, "agents": []map[string]any{
		{"id": "scout", "name": " Scout ", "state": "working", "doing": "shell", "files": []string{"src/main.go", "../etc/passwd", "/abs", "a//b", "c:d"}},
		{"id": "", "name": "No id", "state": "working"},
		{"id": "bad", "name": "Bad", "state": "dancing"},
		{"id": "odd", "name": "Odd", "state": "working", "doing": "hacking"},
	}})
	got, _ := r.boS.until(agentsFrom(r.ana.ID))
	list, _ := got["agents"].([]any)
	if len(list) != 1 {
		t.Fatalf("agents %v", got)
	}
	scout, _ := list[0].(map[string]any)
	files, _ := scout["files"].([]any)
	if scout["name"] != "Scout" || len(files) != 1 || files[0] != "src/main.go" {
		t.Fatalf("scout %v", scout)
	}
	none(t, r.cS.flush(), func(m message) bool { return m.kind() == "agents" }, "a stranger saw another Space's agents")

	var activity struct {
		Activity []map[string]any `json:"activity"`
	}
	r.bo.Do(http.MethodGet, "/v1/spaces/"+r.shared+"/agent-activity", nil).Want(http.StatusOK).Decode(&activity)
	if len(activity.Activity) == 0 {
		t.Fatal("the agent's work left no activity line")
	}
	r.cy.Do(http.MethodGet, "/v1/spaces/"+r.shared+"/agent-activity", nil).Want(http.StatusForbidden)
	r.l.Anonymous().Do(http.MethodGet, "/v1/spaces/"+r.shared+"/agent-activity", nil).Want(http.StatusUnauthorized)

	_ = r.anaS.conn.Close()
	cleared, _ := r.boS.until(agentsFrom(r.ana.ID))
	if list, _ := cleared["agents"].([]any); len(list) != 0 {
		t.Fatalf("closing did not clear the agents: %v", cleared)
	}
}

func TestAStrangersAgentStatusReachesNobody(t *testing.T) {
	r := sharedTrio(t)
	r.cS.send(map[string]any{"type": "agents", "space_id": r.shared, "agents": []map[string]any{{"id": "x", "name": "X", "state": "working"}}})
	r.cS.flush()
	none(t, r.boS.flush(), agentsFrom(r.cy.ID), "a stranger's agents reached the Space")
	r.cS.send(map[string]any{"type": "agents", "space_id": ""})
	r.cS.flush()
}

func TestTypingInAChannelReachesItsReadersAndNoStranger(t *testing.T) {
	r := sharedTrio(t)
	room := channel(t, r.ana, r.shared, "pair", false)
	r.anaS.send(map[string]any{"type": "typing", "space_id": r.shared, "conversation_id": room, "active": true})
	r.anaS.flush()
	got := r.boS.waitType("typing")
	if got.text("conversation_id") != room || got.text("user_id") != r.ana.ID {
		t.Fatalf("typing %v", got)
	}
	none(t, r.cS.flush(), func(m message) bool { return m.kind() == "typing" }, "a stranger saw typing in another Space's channel")
}
