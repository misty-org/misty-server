package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentRunDecisionsRaceAndRecovery(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, thread, user := f.ctx, f.database, f.main.ID, f.bob.ID
	sent := f.send(t, f.bob, thread, "m", "i.host", fakeAgentConnections{"i.host": user})
	if !sent.Lease || sent.SessionScope == "" {
		t.Fatal("missing lease and scope")
	}
	turn := AgentTurn{ConnectionID: "i.host", ReplyTo: sent.Message.ID, TurnNonce: "t", Body: json.RawMessage(`{"v":2,"invocationId":"run","items":[{"type":"approval_request","requestId":"ask","status":"waiting","prompt":"Review?"}]}`)}
	saved, _, err := d.PostAgentTurn(ctx, user, f.space.ID, f.channel.ID, thread, turn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.PostAgentThreadComment(ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, "note", "@Scout yes"); err != nil {
		t.Fatal(err)
	}
	for _, viewer := range []string{user, f.alice.ID, f.carol.ID} {
		page, err := d.SpaceAgentThreads(ctx, viewer, f.space.ID, "", 0)
		row := indexed(page, thread)
		if err != nil || row == nil || row.CanApprove != (viewer == user) || row.ActiveTurnID == nil || *row.ActiveTurnID != saved.ID || row.ActiveTurnSeq == nil || *row.ActiveTurnSeq != saved.Seq || *row.RunSenderUserID != user || *row.RunMessageID != sent.Message.ID {
			t.Fatalf("incorrect audience: %+v %v", row, err)
		}
	}
	submit := func(actor, run, decision string) (AgentDecision, error) {
		return d.DecideAgentRequest(ctx, actor, thread, run, "ask", "nonce", json.RawMessage(decision))
	}
	const yes = `{"decision":"allow_once"}`
	if _, err = submit(f.alice.ID, "run", yes); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("admin approved: %v", err)
	}
	if _, err = submit(user, "prior", yes); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("stale answer: %v", err)
	}
	if _, err = submit(user, "run", `{"kind":"input","answer":null}`); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("wrong answer type: %v", err)
	}
	if _, _, err = d.ControlAgentRun(ctx, user, thread, "old", true); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("stale stop: %v", err)
	}
	type outcome struct {
		a   AgentDecision
		err error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for _, choice := range []string{yes, `{"decision":"deny"}`} {
		go func() { <-start; a, err := submit(user, "run", choice); results <- outcome{a, err} }()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.a.State != "answered" || !errors.Is(loser.err, ErrAgentAnswered) {
		t.Fatalf("two devices: %+v %+v", winner, loser)
	}
	a := winner.a
	if again, err := submit(user, "run", string(a.Decision)); err != nil || again.ID != a.ID {
		t.Fatalf("retry: %v", err)
	}
	if strings.Contains(text(t, d, `SELECT encode(decision,'escape') FROM space_agent_requests WHERE id=$1`, a.ID), "decision") {
		t.Fatal("decision stored in clear")
	}
	ids, err := d.DueAgentAnswers(ctx, "i")
	if err != nil || len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("interrupted after acceptance: %v %v", ids, err)
	}
	if taken, err := d.TakeAgentAnswer(ctx, a.ID); err != nil || taken.ID != a.ID || string(taken.Decision) != string(a.Decision) {
		t.Fatalf("failed delivery reservation: %v", err)
	}
	if taken, err := d.TakeAgentAnswer(ctx, a.ID); err != nil || taken.ID != "" {
		t.Fatal("duplicate reservation")
	}
	exec(t, d, `UPDATE space_agent_requests SET next_attempt=now() WHERE id=$1`, a.ID)
	if taken, err := d.TakeAgentAnswer(ctx, a.ID); err != nil || taken.ID != a.ID {
		t.Fatalf("missed acknowledgement: %v", err)
	}
	if _, err = d.AcknowledgeAgentAnswer(ctx, user, "i.other", thread, a.MessageID, a.RequestID, a.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("acknowledged from another device: %v", err)
	}
	if delivered, err := d.AcknowledgeAgentAnswer(ctx, user, "i.host", thread, a.MessageID, a.RequestID, a.ID); err != nil || delivered.State != "delivered" {
		t.Fatalf("ack: %v", err)
	}
	if _, err = d.ReleaseAgentLease(ctx, thread, "i.host"); err != nil {
		t.Fatal(err)
	}
	if ids, err := d.DueAgentAnswers(ctx, "i"); len(ids) != 0 || err != nil {
		t.Fatalf("delivered decision replayed: %v", err)
	}
}

func TestAgentRunRevokesChangedActionsAndNeverReplaysAfterLeaseLoss(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, thread, user := f.ctx, f.database, f.main.ID, f.bob.ID
	sent := f.send(t, f.bob, thread, "m", "i.host", fakeAgentConnections{"i.host": user})
	turn := AgentTurn{ConnectionID: "i.host", ReplyTo: sent.Message.ID, TurnNonce: "t", Body: json.RawMessage(`{"v":2,"invocationId":"run","items":[
 {"type":"approval_request","requestId":"ask","status":"waiting","prompt":"review"},
 {"type":"input_request","requestId":"input","status":"waiting","questions":[{"question":"Which?","options":[{"label":"red"}]}]},
 {"type":"proposed_plan","review":{"requestId":"plan","state":"waiting"}}
 ]}`)}
	saved, _, err := d.PostAgentTurn(ctx, user, f.space.ID, f.channel.ID, thread, turn)
	if err != nil {
		t.Fatal(err)
	}
	turn.Body = json.RawMessage(strings.Replace(string(turn.Body), `"prompt":"review"`, `"prompt":"changed"`, 1))
	if _, _, err = d.UpdateAgentTurn(ctx, user, f.space.ID, f.channel.ID, thread, saved.ID, turn); err != nil {
		t.Fatal(err)
	}
	if _, err = d.DecideAgentRequest(ctx, user, thread, "run", "ask", "", json.RawMessage(`{"decision":"allow_once"}`)); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("substituted request: %v", err)
	}
	if _, err = d.DecideAgentRequest(ctx, user, thread, "run", "input", "", json.RawMessage(`{"kind":"input","answer":{"Which?":"green"}}`)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("wrong choice: %v", err)
	}
	a, err := d.DecideAgentRequest(ctx, user, thread, "run", "input", "", json.RawMessage(`{"kind":"input","answer":{"Which?":"red"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.ReleaseAgentLease(ctx, thread, "i.host"); err != nil {
		t.Fatal(err)
	}
	if count(t, d, `SELECT count(*) FROM space_agent_requests WHERE thread_id=$1 AND ((request_id='input' AND state='unknown_outcome') OR (request_id='plan' AND state='expired') OR (request_id='ask' AND state='revoked'))`, thread) != 3 {
		t.Fatal("wrong lease retirement")
	}
	if got, err := d.TakeAgentAnswer(ctx, a.ID); err != nil || got.ID != "" {
		t.Fatalf("replayed abandoned action: %v", err)
	}
}
