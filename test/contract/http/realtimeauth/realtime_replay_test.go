package realtimeauth

import (
	"net/http"
	"testing"
	"time"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func ticketAfter(t *testing.T, p *apitest.Person, after int64) string {
	t.Helper()
	var out struct {
		Ticket string `json:"ticket"`
	}
	p.Do(http.MethodPost, "/v1/realtime/tickets", map[string]any{"after": after}).Want(http.StatusCreated).Decode(&out)
	return out.Ticket
}

func (l *live) replayFor(t *testing.T, value, query string) message {
	t.Helper()
	conn, _, err := l.dialTicket(t, value, query)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := &socket{t: t, conn: conn}
	replay := s.next(5 * time.Second)
	if replay.kind() != "replay" {
		t.Fatalf("first message %v", replay)
	}
	return replay
}

func eventIDs(m message) []int64 {
	out := []int64{}
	list, _ := m["events"].([]any)
	for _, raw := range list {
		event, _ := raw.(map[string]any)
		id, _ := event["id"].(float64)
		out = append(out, int64(id))
	}
	return out
}

func TestAReconnectResumesAfterItsCursor(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	space := ana.Space("Ana's")
	first := l.replayFor(t, ticket(t, ana), "")
	ids := eventIDs(first)
	if len(ids) == 0 {
		t.Fatal("no events to resume from")
	}
	cursor := ids[len(ids)-1]
	channel(t, ana, space, "later", false)

	resumed := l.replayFor(t, ticketAfter(t, ana, cursor), "")
	if resumed["resync_required"] != false {
		t.Fatalf("resume asked for a resync: %v", resumed)
	}
	newer := false
	for _, id := range eventIDs(resumed) {
		newer = newer || id > cursor
	}
	if !newer {
		t.Fatalf("resume after %d missed the newer event: %v", cursor, eventIDs(resumed))
	}
}

func TestACursorFromTheFutureAsksForAResync(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	ana.Space("Ana's")
	replay := l.replayFor(t, ticketAfter(t, ana, 1<<50), "")
	if replay["resync_required"] != true || replay["newest_event_id"] == nil {
		t.Fatalf("future cursor %v", replay)
	}
	if len(eventIDs(replay)) != 0 {
		t.Fatalf("a resync carried events: %v", replay)
	}
}

func TestTheIrohRelayIsNamedToConnectionsAndDeviceLists(t *testing.T) {
	t.Setenv("IROH_RELAY_URL", "https://relay.misty.example/v1/relay")
	l := startLive(t)
	ana := l.Person("ana")
	replay := l.replayFor(t, ticket(t, ana), "")
	if replay.text("iroh_relay_url") != "https://relay.misty.example/v1/relay/" {
		t.Fatalf("replay %v", replay)
	}
	if listed := ana.Do(http.MethodGet, "/v1/me/devices", nil).Want(http.StatusOK).Map(); listed["iroh_relay_url"] != "https://relay.misty.example/v1/relay/" {
		t.Fatalf("devices %v", listed)
	}
}
