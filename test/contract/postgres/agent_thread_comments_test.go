package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentThreadCommentHasNoExecutionSideEffects(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, database, space, channel, thread := f.ctx, f.database, f.space.ID, f.channel.ID, f.main.ID
	comment := func(user, nonce, text string) (*AgentThreadMessage, error) {
		return database.PostAgentThreadComment(ctx, user, space, channel, thread, nonce, text)
	}
	if _, err := comment(f.outsider(t).ID, "x", "hello"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("outsider: %v", err)
	}
	for _, invalid := range []string{"", "  \n", strings.Repeat("a", MaxAgentMessageBytes)} {
		if _, err := comment(f.alice.ID, "invalid", invalid); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("invalid text: %v", err)
		}
	}
	const content = "@Scout please wait"
	first, err := comment(f.carol.ID, "first", content)
	if err != nil || first.Kind != "comment" || first.RunnerUserID != nil || first.SenderUserID != f.carol.ID {
		t.Fatalf("post: %+v %v", first, err)
	}
	again, err := comment(f.carol.ID, "first", content)
	if err != nil || again.ID != first.ID {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if _, err = comment(f.carol.ID, "first", "changed"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("nonce reused with other content: %v", err)
	}
	if count(t, database, "SELECT count(*) FROM space_agent_leases WHERE thread_id=$1", thread) != 0 {
		t.Fatal("comment acquired a lease")
	}
	conns := fakeAgentConnections{"i.bob": f.bob.ID}
	sent := f.send(t, f.bob, thread, "ask", "i.bob", conns)
	if !sent.Lease {
		t.Fatal("missing lease")
	}
	turn := AgentTurn{Body: json.RawMessage(`{"v":2,"invocationId":"run","message":{"content":""},"items":[{"type":"approval_request","status":"waiting","requestId":"r1","answer":null,"prompt":"List files?"}],"liveSeq":1,"done":false}`), TurnNonce: "turn", ConnectionID: "i.bob", ReplyTo: sent.Message.ID}
	saved, released, err := database.PostAgentTurn(ctx, f.bob.ID, space, channel, thread, turn)
	if err != nil || released {
		t.Fatalf("checkpoint: %v", err)
	}
	last, err := comment(f.alice.ID, "observer", "@Scout approve")
	if err != nil || last.Seq <= saved.Seq {
		t.Fatalf("comment during approval: %v", err)
	}
	if _, err := comment(f.bob.ID, "ask", "again"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("comment collides with prompt: %v", err)
	}
	if count(t, database, "SELECT count(*) FROM space_agent_queue WHERE thread_id=$1", thread) != 0 {
		t.Fatal("comment queued work")
	}
	page, err := database.SpaceAgentThreads(ctx, f.bob.ID, space, "", 0)
	row := indexed(page, thread)
	if err != nil || row == nil || !row.CanApprove || row.RunState == nil || *row.RunState != AgentRunApproval || row.CompletedSeq >= saved.Seq {
		t.Fatalf("changed pending approval: %+v %v", row, err)
	}
	history, err := database.AgentThreadMessages(ctx, f.alice.ID, space, channel, thread, 0, 10)
	if err != nil || len(history) != 4 || history[0].ID != last.ID || history[1].ID != saved.ID || history[3].ID != first.ID || string(history[3].Body) != string(first.Body) {
		t.Fatalf("incorrect history: %d, %v", len(history), err)
	}
}

func TestMCPAgentCommentDoesNotRun(t *testing.T) {
	f := newAgentThreadFixture(t)
	d, ctx, space, channel, thread := f.database, f.ctx, f.space.ID, f.channel.ID, f.main.ID
	comment := func(user, client, nonce, text string) (*AgentThreadMessage, error) {
		return d.PostMCPThreadComment(ctx, user, space, channel, thread, client, nonce, text)
	}
	const text = "@Scout please review"
	if _, err := comment(f.outsider(t).ID, "client-a", "1", text); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("outsider: %v", err)
	}
	first, err := comment(f.alice.ID, "client-a", "1", text)
	if err != nil || first.Kind != "comment" || first.RunnerUserID != nil || !strings.Contains(string(first.Body), `"via_mcp_client":"client-a"`) {
		t.Fatalf("comment: %v", err)
	}
	retry, err := comment(f.alice.ID, "client-a", "1", text)
	if err != nil || retry.ID != first.ID {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := comment(f.alice.ID, "client-a", "1", "different"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("changed text: %v", err)
	}
	other, err := comment(f.alice.ID, "client-b", "1", text)
	if err != nil || other.ID == first.ID {
		t.Fatalf("application isolation: %v", err)
	}
	if _, err := comment(f.alice.ID, "client-a", "", text); err != nil {
		t.Fatal(err)
	}
	if count(t, d, "SELECT count(*) FROM space_agent_leases WHERE thread_id=$1", thread) != 0 || count(t, d, "SELECT count(*) FROM space_agent_queue WHERE thread_id=$1", thread) != 0 {
		t.Fatal("comment started agent work")
	}
}
