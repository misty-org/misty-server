package api

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func testRealtimeClient(s *RealtimeService, user string, capacity int) *RealtimeClient {
	c := &RealtimeClient{sessionClient: db.SessionClientDesktop, UserID: user, Send: make(chan []byte, capacity), Done: make(chan struct{})}
	s.Register(c)
	return c
}

func realtimeEvents(c *RealtimeClient) [][]byte {
	var events [][]byte
	for {
		select {
		case message := <-c.Send:
			var envelope struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(message, &envelope) == nil && envelope.Type == "status" {
				continue
			}
			events = append(events, message)
		default:
			return events
		}
	}
}

func TestRealtimeResetAndOverflow(t *testing.T) {
	s := NewRealtimeService(nil, "")
	healthy := testRealtimeClient(s, "a", 2)
	slow := testRealtimeClient(s, "a", 1)
	slow.Send <- []byte(`old`)
	s.broadcastReset()
	if got := string(<-healthy.Send); got != string(realtimeReset) {
		t.Fatalf("reset = %s", got)
	}
	select {
	case <-slow.Done:
	default:
		t.Fatal("full queue must force recovery, not drop reset")
	}
	if s.ConnectionCount() != 1 || len(s.clientsByUser["a"]) != 1 {
		t.Fatal("stale client index")
	}
	s.Unregister(healthy)
	if len(s.clientsByUser) != 0 {
		t.Fatal("empty account retained")
	}
}

func TestRealtimeFanoutPreservesAccountAndResourceBoundaries(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := t.Context()
	user := func(name string) string {
		created, err := database.CreateUser(name+"@example.test", "password123")
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	owner, member, participant, outsider := user("owner"), user("member"), user("participant"), user("outsider")
	space, err := database.TestingCreateSpace(ctx, owner, "Work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.TestingCreateSpace(ctx, outsider, "Elsewhere"); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if err := database.SpaceTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, query, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	event := func(eventType, payload string) int64 {
		t.Helper()
		var id int64
		if err := database.SpaceTx(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `INSERT INTO space_events(space_id,event_type,payload) VALUES($1,$2,$3::jsonb) RETURNING id`,
				space.ID, eventType, payload).Scan(&id)
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	private := "space_conversation_" + uuid.NewString()
	exec(`INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, space.ID, member)
	exec(`INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience) VALUES($1,$2,'Private',$3,FALSE,'direct')`, private, space.ID, owner)
	updated := event("space.updated", `{}`)
	message := event("message.created", `{"conversation_id":"`+private+`"}`)

	s := NewRealtimeService(database, "")
	first := testRealtimeClient(s, member, 4)
	second := testRealtimeClient(s, member, 4)
	away := testRealtimeClient(s, outsider, 4)
	s.BroadcastEvent(updated)
	if len(realtimeEvents(away)) != 0 {
		t.Fatal("event delivered outside its Space")
	}
	firstEvents, secondEvents := realtimeEvents(first), realtimeEvents(second)
	if len(firstEvents) != 1 || len(secondEvents) != 1 {
		t.Fatalf("each device should get the event once: %d %d", len(firstEvents), len(secondEvents))
	}
	one, two := firstEvents[0], secondEvents[0]
	if string(one) != string(two) || &one[0] != &two[0] {
		t.Fatal("devices should share the authorized encoded event")
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(one, &envelope) != nil || envelope.Type != "event" {
		t.Fatalf("not an event: %s", one)
	}
	exec(`INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, space.ID, participant)
	exec(`INSERT INTO space_conversation_members(conversation_id,user_id) VALUES($1,$2)`, private, participant)
	joined := testRealtimeClient(s, participant, 4)
	s.BroadcastEvent(message)
	if len(realtimeEvents(first)) != 0 || len(realtimeEvents(second)) != 0 || len(realtimeEvents(away)) != 0 {
		t.Fatal("unauthorized event delivered")
	}
	if got := realtimeEvents(joined); len(got) != 1 || !strings.Contains(string(got[0]), `"type":"event"`) {
		t.Fatalf("participant did not receive the private event: %q", got)
	}
	exec(`DELETE FROM space_conversation_members WHERE conversation_id=$1`, private)
	exec(`DELETE FROM space_members WHERE space_id=$1 AND user_id IN ($2,$3)`, space.ID, member, participant)
	candidates, err := database.SpaceEventCandidateUsers(ctx, updated)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		if candidate == member || candidate == participant {
			t.Fatal("candidate membership was cached", candidates)
		}
	}
	s.BroadcastEvent(updated)
	if len(realtimeEvents(first)) != 0 || len(realtimeEvents(second)) != 0 || len(realtimeEvents(joined)) != 0 {
		t.Fatal("revoked member received event")
	}
}
