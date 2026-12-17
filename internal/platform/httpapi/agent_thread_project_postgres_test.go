// T3 Code runtimeLayer.test.ts scratch-promotion scenarios, 3230a8a3.
package api

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestPersonalThreadProject(t *testing.T) {
	f := newSpaceRouteFixture(t)
	ctx := t.Context()
	user := f.owner
	const agent = "agent_local"
	personal, err := f.database.TestingCreateSpace(ctx, user, "Personal")
	if err != nil {
		t.Fatal(err)
	}
	space := personal.ID
	change := func(query string, args ...any) {
		t.Helper()
		if err := f.database.SpaceTx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	change("UPDATE spaces SET guest_links_enabled=false,is_personal=true WHERE id=$1", space)
	room := func(s, audience string) string {
		t.Helper()
		item, _, err := f.database.CreateSpaceChannel(ctx, user, s, db.NewSpaceChannel{Title: "Private", Kind: "agent", Audience: audience, AgentID: agent})
		if err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	for _, id := range []string{space, f.space.ID} {
		if _, err = f.database.PutSpaceAgent(ctx, user, id, agent, db.SpaceAgentDefinition{Name: "Local", EngineID: "codex", Instructions: "Review."}); err != nil {
			t.Fatal(err)
		}
	}
	channel := room(space, "single")
	create := func(s, channel string) string {
		t.Helper()
		row, err := f.database.CreateAgentThread(ctx, user, s, channel, db.AgentThreadInput{Open: true})
		if err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	thread := create(space, channel)
	if _, err = f.database.HelloAccountDevice(ctx, user, "", db.AccountDevice{ID: hostTestLaptop, Name: "Local", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	local := testkit.NewDeviceSession(t, f.database, user, "Desktop", hostTestLaptop)
	other := testkit.NewDeviceSession(t, f.database, f.stranger, "Stranger", hostTestPhone)
	phone := testkit.NewDeviceSession(t, f.database, user, "Unknown", hostTestPhone)
	service := NewAgentThreadService(f.database, nil, nil)
	f.router.Post("/spaces/{spaceID}/conversations/{conversationID}/agent-threads/{threadID}/project", service.PromoteThread())
	url := func(s, c, id string) string {
		return "/spaces/" + s + "/conversations/" + c + "/agent-threads/" + id + "/project"
	}
	call := func(session testkit.BoundSession, path string, input any) *httptest.ResponseRecorder {
		return f.do(session.UserID, "POST", path, input, "Authorization", "DPoP "+session.Access, "DPoP", session.Key.Proof("POST", path, session.Access))
	}
	path := url(space, channel, thread)
	input := map[string]any{"agent_id": agent, "last_seq": 0, "session_version": 0, "name": "From managed thread"}
	deny := func(response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code < 400 || response.Code >= 500 {
			t.Fatalf("expected denial, got %d %s", response.Code, response.Body.String())
		}
	}
	deny(call(other, path, input))
	deny(call(phone, path, input))
	deny(call(local, path, map[string]any{"agent_id": agent, "name": "Unexpected path", "folder": "/private", "last_seq": 0, "session_version": 0}))
	for _, entry := range []struct{ space, audience string }{{f.space.ID, "single"}, {space, "space"}} {
		c := room(entry.space, entry.audience)
		deny(call(local, url(entry.space, c, create(entry.space, c)), input))
	}
	for key, value := range map[string]any{"last_seq": 1, "session_version": 1, "agent_id": "other", "name": "misleading\nname"} {
		old := input[key]
		input[key] = value
		deny(call(local, path, input))
		input[key] = old
	}
	change("INSERT INTO space_agent_thread_reads(thread_id,user_id,archived_at) VALUES($1,$2,now()) ON CONFLICT(thread_id,user_id) DO UPDATE SET archived_at=now()", thread, user)
	deny(call(local, path, input))
	change("UPDATE space_agent_thread_reads SET archived_at=NULL WHERE thread_id=$1", thread)
	change("UPDATE space_conversations SET archived_at=now() WHERE id=$1", channel)
	deny(call(local, path, input))
	change("UPDATE space_conversations SET archived_at=NULL WHERE id=$1", channel)
	busy := create(space, channel)
	queued, err := f.database.SendAgentThreadMessage(ctx, user, space, channel, busy, db.AgentSend{ClientNonce: "waiting", Body: json.RawMessage(`{"v":1,"text":"Wait"}`)}, nil)
	if err != nil || queued.Queued == nil {
		t.Fatalf("enqueue: %v", err)
	}
	deny(call(local, url(space, channel, busy), input))
	saved, err := f.database.PostAgentThreadComment(ctx, user, space, channel, thread, "test", "Keep this history")
	if err != nil {
		t.Fatal(err)
	}
	deny(call(local, path, input))
	input["last_seq"] = saved.Seq
	projects, err := f.database.SpaceProjects(ctx, user, space)
	if err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		go func() { responses <- call(local, path, input) }()
	}
	id := ""
	for i := 0; i < 2; i++ {
		response := <-responses
		var result map[string]string
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || result["thread_id"] != thread || result["space_id"] != space || result["project_id"] == "" {
			t.Fatalf("response %d %s", response.Code, response.Body.String())
		}
		if id != "" && id != result["project_id"] {
			t.Fatal("duplicate project")
		}
		id = result["project_id"]
	}
	updated, err := f.database.SpaceProjects(ctx, user, space)
	if err != nil || len(updated) != len(projects)+1 {
		t.Fatalf("project count %d %v", len(updated), err)
	}
	linked := func() string {
		rows, err := f.database.AgentThreads(ctx, user, space, channel)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID != thread {
				if row.PromotedProjectID != nil {
					t.Fatal("also changed a sibling")
				}
				continue
			}
			if row.LastSeq != saved.Seq || row.SessionVersion != 0 {
				t.Fatal("changed original history")
			}
			if row.PromotedProjectID == nil {
				return ""
			}
			return *row.PromotedProjectID
		}
		t.Fatal("lost thread")
		return ""
	}
	if linked() != id {
		t.Fatal("link missing")
	}
	input["name"] = "New name"
	deny(call(local, path, input))
	if err := f.database.DeleteSpaceProject(ctx, user, space, id); err != nil {
		t.Fatal(err)
	}
	if linked() != "" {
		t.Fatal("project deletion did not release association")
	}
	messages, err := f.database.AgentThreadMessages(ctx, user, space, channel, thread, 0, 10)
	if err != nil || len(messages) != 1 || messages[0].ID != saved.ID {
		t.Fatalf("lost history: %v", err)
	}
}
