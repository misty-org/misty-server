package realtimeauth

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestARealtimeTicketNeedsALiveSession(t *testing.T) {
	l := startLive(t)
	l.Anonymous().Do(http.MethodPost, "/v1/realtime/tickets", nil).Want(http.StatusUnauthorized)
	ana := l.Person("ana")
	ana.Do(http.MethodPost, "/v1/realtime/tickets", map[string]any{"after": 0}).Want(http.StatusCreated)
	ana.Do(http.MethodPost, "/v1/realtime/tickets", "{not json").Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/logout", nil).Want(http.StatusOK)
	ana.Do(http.MethodPost, "/v1/realtime/tickets", nil).Want(http.StatusUnauthorized)
}

func TestTheRealtimeAddressRefusesAPlainRequest(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	response := ana.Do(http.MethodGet, "/v1/realtime?ticket="+ticket(t, ana), nil)
	response.Want(http.StatusUpgradeRequired)
	if response.Header().Get("Upgrade") != "websocket" {
		t.Fatalf("upgrade header %q", response.Header().Get("Upgrade"))
	}
}

func TestARealtimeConnectionNeedsAValidTicketUsedOnce(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")

	if _, response, err := l.dialTicket(t, "", ""); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no ticket: %v %v", err, response)
	}
	if _, response, err := l.dialTicket(t, "made-up-ticket", ""); err == nil || response == nil || response.StatusCode < 400 {
		t.Fatalf("made-up ticket: %v %v", err, response)
	}

	value := ticket(t, ana)
	conn, _, err := l.dialTicket(t, value, "")
	if err != nil {
		t.Fatalf("first use: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, response, err := l.dialTicket(t, value, ""); err == nil || response == nil || response.StatusCode < 400 {
		t.Fatalf("second use was accepted: %v %v", err, response)
	}
}

func TestAnExpiredTicketIsRefused(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	value := ticket(t, ana)
	service(t, l.Server, `UPDATE realtime_tickets SET expires_at=now()-interval '1 second' WHERE user_id=$1`, ana.ID)
	if _, response, err := l.dialTicket(t, value, ""); err == nil || response == nil || response.StatusCode < 400 {
		t.Fatalf("expired ticket was accepted: %v %v", err, response)
	}
}

func TestTheFirstMessageReplaysOnlyTheReadersOwnSpaces(t *testing.T) {
	l := startLive(t)
	ana, bo := l.Person("ana"), l.Person("bo")
	mine := ana.Space("Ana's")
	theirs := bo.Space("Bo's")

	conn, _, err := l.dialTicket(t, ticket(t, ana), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := &socket{t: t, conn: conn}
	replay := s.next(5e9)
	if replay.kind() != "replay" {
		t.Fatalf("first message %v", replay)
	}
	events, _ := replay["events"].([]any)
	sawMine := false
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		switch event["space_id"] {
		case theirs:
			t.Fatalf("replay carried another account's Space: %v", event)
		case mine:
			sawMine = true
		}
	}
	if !sawMine {
		t.Fatalf("replay missed the reader's own Space: %v", replay)
	}
}

func TestLiveOnlyConnectionsSkipTheReplay(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	ana.Space("Ana's")
	conn, _, err := l.dialTicket(t, ticket(t, ana), "&live=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := &socket{t: t, conn: conn}
	replay := s.next(5e9)
	if events, _ := replay["events"].([]any); replay.kind() != "replay" || len(events) != 0 {
		t.Fatalf("live connection got a replay: %v", replay)
	}
}

func spaceEvent(spaceID string) func(message) bool {
	return func(m message) bool {
		event, _ := m["event"].(map[string]any)
		return m.kind() == "event" && event["space_id"] == spaceID
	}
}

func channel(t *testing.T, owner *apitest.Person, spaceID, title string, voice bool) string {
	t.Helper()
	kind := "text"
	if voice {
		kind = "voice"
	}
	var created struct {
		ID string `json:"id"`
	}
	owner.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/conversations", map[string]any{"title": title, "kind": kind}, apitest.Key()).
		Want(http.StatusCreated).Decode(&created)
	if created.ID == "" {
		t.Fatal("the channel has no id")
	}
	return created.ID
}

func TestSpaceEventsReachMembersAndNeverAStranger(t *testing.T) {
	l := startLive(t)
	ana, bo, cy := l.Person("ana"), l.Person("bo"), l.Person("cy")
	shared := ana.Space("Shared")
	ana.Invite(shared, bo)
	own := cy.Space("Cy's")

	boSocket := l.connect(t, bo)
	cySocket := l.connect(t, cy)

	channel(t, ana, shared, "plans", false)
	boSocket.until(spaceEvent(shared))

	channel(t, cy, own, "mine", false)
	_, seen := cySocket.until(spaceEvent(own))
	none(t, seen, spaceEvent(shared), "a stranger received another Space's event")
}

func TestAnArtifactOnlyConnectionGetsNoOtherEvents(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	space := ana.Space("Ana's")
	socket := l.connectWith(t, ana, "&only=artifact.")
	channel(t, ana, space, "plans", false)
	none(t, socket.flush(), spaceEvent(space), "an artifact-only connection got a channel event")
}

func TestARemovedMemberIsToldAndHearsNoMoreOfTheSpace(t *testing.T) {
	l := startLive(t)
	ana, bo := l.Person("ana"), l.Person("bo")
	shared := ana.Space("Shared")
	ana.Invite(shared, bo)
	boSocket := l.connect(t, bo)

	ana.Do(http.MethodDelete, "/v1/spaces/"+shared+"/members/"+bo.ID, nil, apitest.Key()).Want(http.StatusNoContent)
	control, _ := boSocket.until(func(m message) bool { return m.kind() == "control" })
	if control.text("action") != "member.removed" || control.text("space_id") != shared {
		t.Fatalf("control message %v", control)
	}

	// The connection is the person's, not the Space's, so it stays open for everything else.
	own := bo.Space("Bo's")
	channel(t, ana, shared, "after", false)
	channel(t, bo, own, "mine", false)
	_, seen := boSocket.until(spaceEvent(own))
	none(t, append(seen, boSocket.flush()...), spaceEvent(shared), "a removed member still received the Space's events")
}

func TestSigningOutClosesThatSessionsConnection(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	socket := l.connect(t, ana)
	ana.Do(http.MethodPost, "/v1/logout", nil).Want(http.StatusOK)
	if !socket.closed() {
		t.Fatal("the connection outlived its session")
	}
}
