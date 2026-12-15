package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

// One user, device, socket, installed identity and request ID, in three
// contexts. None of those identifiers is authority to cross a thread boundary.
func TestAgentContextPersonalFrontendDesignAndWaitingRevocation(t *testing.T) {
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	t.Setenv("MISTY_AGENT_INSTALLATIONS", "1")
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	t.Setenv("MISTY_SPACE_LEVELS", "unlimited")
	f := newSpaceAgentFixture(t)
	d, ctx, user, space := f.database, t.Context(), f.alice.ID, f.space.ID
	private, err := d.SavePersonalAgent(ctx, user, "", PersonalAgentInput{Name: "Scout", Instructions: "personal-only instruction", Engine: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	public, err := d.PublishAgent(ctx, user, private.ID, PublishAgentInput{Name: "Scout", Instructions: "published instruction", Revision: private.Revision})
	if err != nil {
		t.Fatal(err)
	}
	installed, err := d.InstallAgent(ctx, user, space, "", InstallAgentInput{PublicationID: public.ID, Revision: public.Revision})
	if err != nil || installed.State != "installed" || installed.AgentID == private.ID {
		t.Fatalf("combined consent: %v %s", err, installed.State)
	}
	device := testDevice(1)
	if _, err = d.HelloAccountDevice(ctx, user, "", device); err != nil {
		t.Fatal(err)
	}
	if _, err = d.SetDeviceRemoteControl(ctx, user, device.ID, true); err != nil {
		t.Fatal(err)
	}
	const conn = "i.host"
	if _, err = d.EnterDevicePresence(ctx, user, device.ID, conn, PresenceHost); err != nil {
		t.Fatal(err)
	}
	if _, _, err = d.SetDeviceReadiness(ctx, conn, user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	conns := fakeAgentConnections{conn: user}
	lib := artifactsFixture{rolesFixture: rolesFixture{database: d, ctx: ctx, space: f.space}}
	type destination struct {
		name, domain, channel, thread, doc, instructions string
		revision                                         int64
		req                                              AgentEnvironmentRequest
	}
	privateDoc, err := d.SavePersonalArtifact(ctx, user, personalInput(newArtifactID(), 1, "personal-only attachment"))
	if err != nil {
		t.Fatal(err)
	}
	places := []destination{{name: "personal", domain: private.DomainID, channel: private.ID, thread: private.ThreadID, revision: private.Revision, instructions: "personal-only instruction"}}
	yes, no := true, false
	for _, name := range []string{"frontend", "design"} {
		ch, err := d.CreateSpaceChannelInCategory(ctx, user, space, name, nil, nil, "agent", installed.AgentID, "")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := d.AgentThreads(ctx, user, space, ch.ID)
		if err != nil || len(rows) != 1 {
			t.Fatal("channel missing thread", err)
		}
		thread := rows[0].ID
		env, err := d.ThreadEnvironment(ctx, user, space, ch.ID, thread, nil)
		if err != nil || env.ReviewDigest == "" {
			t.Fatal("missing review digest", err)
		}
		change := AgentEnvironmentChange{Revision: env.Revision, ReviewDigest: env.ReviewDigest, Enabled: &yes, ArtifactID: privateDoc.ID, Version: 1}
		if _, err = d.ThreadEnvironment(ctx, user, space, ch.ID, thread, &change); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatal("a Space attached a personal file", err)
		}
		doc := lib.create(t, user, name+".md", name+"-only attachment")
		change.ArtifactID = doc.ID
		env, err = d.ThreadEnvironment(ctx, user, space, ch.ID, thread, &change)
		if err != nil || !env.CanRun {
			t.Fatal("cannot bind reviewed document", err)
		}
		places = append(places, destination{name: name, domain: space, channel: ch.ID, thread: thread, doc: doc.ID, revision: env.Revision, instructions: "published instruction"})
	}
	for i := range places {
		p := &places[i]
		sent, err := d.SendAgentThreadMessage(ctx, user, p.domain, p.channel, p.thread, AgentSend{Body: bodyFor(p.name + "-only prompt"), ClientNonce: "prompt", ConnectionID: conn, HostOnly: true, Target: device.ID, EnvironmentRevision: p.revision}, conns)
		if err != nil || sent.Queued == nil {
			t.Fatal("queue", p.name, err)
		}
		run, err := d.ClaimAgentQueueEntry(ctx, user, p.domain, p.channel, p.thread, sent.Queued.ID, AgentClaim{ConnectionID: conn, DeviceID: device.ID, EnvironmentSchema: 1}, conns)
		if err != nil || run.Message == nil || run.SessionScope == "" {
			t.Fatal("claim", p.name, err)
		}
		p.req = AgentEnvironmentRequest{Scope: run.SessionScope, ConnectionID: conn, DeviceID: device.ID, MessageID: run.Message.ID}
		if _, err = d.PutAgentThreadSession(ctx, user, p.domain, p.channel, p.thread, AgentSessionWrite{Version: 1, ConnectionID: conn, Body: bodyFor(p.name + "-only marker")}); err != nil {
			t.Fatal("session", p.name, err)
		}
		request := AgentTurn{ReplyTo: run.Message.ID, ConnectionID: conn, TurnNonce: "review", Body: json.RawMessage(`{"v":2,"invocationId":"run","items":[
		 {"type":"approval_request","requestId":"a","kind":"command","status":"waiting","action":{"type":"command","command":"pwd"}},
		 {"type":"approval_request","requestId":"b","kind":"command","status":"waiting","action":{"type":"command","command":"ls"}}
		]}`)}
		if _, _, err = d.PostAgentTurn(ctx, user, p.domain, p.channel, p.thread, request); err != nil {
			t.Fatal("checkpoint", p.name, err)
		}
	}
	for _, p := range places {
		snapshot, err := d.ResolveThreadEnvironment(ctx, user, p.domain, p.channel, p.thread, p.req)
		if err != nil || snapshot.Instructions != p.instructions || (p.doc == "" && (snapshot.Document != nil || len(snapshot.Bindings) != 0)) || (p.doc != "" && (snapshot.Document == nil || snapshot.Document.ID != p.doc || len(snapshot.Bindings) != 1 || snapshot.Bindings[0].ArtifactID != p.doc)) {
			t.Fatal("cross-scope snapshot", p.name, err)
		}
		history, err := d.AgentThreadMessages(ctx, user, p.domain, p.channel, p.thread, 0, 0)
		if err != nil || len(history) != 2 || history[1].ID != p.req.MessageID || string(history[1].Body) != string(bodyFor(p.name+"-only prompt")) {
			t.Fatal("transcript isolation", p.name, err)
		}
		session, err := d.AgentThreadSession(ctx, user, p.domain, p.channel, p.thread)
		if err != nil || string(session.Body) != string(bodyFor(p.name+"-only marker")) {
			t.Fatal("session isolation", p.name, err)
		}
		if other, err := d.AgentThreadSession(ctx, f.bob.ID, p.domain, p.channel, p.thread); len(other.Body) > 0 || (err == nil && p.name == "personal") {
			t.Fatal("observer saw a session")
		}
		for _, other := range places {
			if other.name == p.name {
				continue
			}
			if p.req.Scope == other.req.Scope {
				t.Fatal("scope reused")
			}
			bad := p.req
			bad.Scope = other.req.Scope
			if _, err = d.ResolveThreadEnvironment(ctx, user, p.domain, p.channel, p.thread, bad); err == nil {
				t.Fatal("scope substitution")
			}
			if _, err = d.AgentThreadMessages(ctx, user, p.domain, p.channel, other.thread, 0, 0); err == nil {
				t.Fatal("thread substitution")
			}
		}
	}
	if hits, err := d.SearchSpaces(ctx, f.bob.ID, "personal-only", space, true, true, 100); err != nil || len(hits) != 0 {
		t.Fatal("personal text in shared search", err)
	}
	if page, err := d.SpaceAgentThreads(ctx, f.bob.ID, space, "", 0); err != nil || indexed(page, private.ThreadID) != nil {
		t.Fatal("private topic in shared index", err)
	}
	front := places[1]
	decide := func(p destination, request string) (AgentDecision, error) {
		return d.DecideAgentRequest(ctx, user, p.thread, "run", request, "", json.RawMessage(`{"decision":"allow_once"}`))
	}
	answer, err := decide(front, "a")
	if err != nil || answer.ID == "" {
		t.Fatal("answer before revocation", err)
	}
	if _, err = d.ThreadEnvironment(ctx, user, space, front.channel, front.thread, &AgentEnvironmentChange{Enabled: &no, Revision: front.revision}); err != nil {
		t.Fatal(err)
	}
	if _, err = decide(front, "b"); err == nil {
		t.Fatal("revoked approval succeeded")
	}
	if got, err := d.TakeAgentAnswer(ctx, answer.ID); err != nil || got.ID != "" {
		t.Fatal("revoked answer replayed", err)
	}
	if _, err = d.ResolveThreadEnvironment(ctx, user, space, front.channel, front.thread, front.req); err == nil {
		t.Fatal("revoked document still resolvable")
	}
	if _, err = d.AgentRunReaders(ctx, user, conn, front.thread); err == nil {
		t.Fatal("revoked stream still live")
	}
	if got, err := d.AgentThreadSession(ctx, user, space, front.channel, front.thread); err == nil && strings.Contains(string(got.Body), "marker") {
		t.Fatal("revoked session still readable")
	}
	if _, err = d.PutAgentThreadSession(ctx, user, space, front.channel, front.thread, AgentSessionWrite{Version: 2, Expected: 1, ConnectionID: conn, Body: bodyFor("late")}); err == nil {
		t.Fatal("late session accepted")
	}
	if got := count(t, d, `SELECT count(*) FROM space_agent_requests WHERE thread_id=$1 AND ((request_id='b' AND state='revoked') OR (request_id='a' AND state='unknown_outcome'))`, front.thread); got != 2 {
		t.Fatal("approval not retired")
	}
	for _, p := range []destination{places[0], places[2]} {
		if _, err = decide(p, "b"); err != nil {
			t.Fatal("unaffected context lost its authorization", p.name, err)
		}
	}
	// Removing a connector from future turns must never relax where a response
	// produced with that connector can travel.
	design := places[2]
	checkpoint, err := d.AgentThreadMessages(ctx, user, space, design.channel, design.thread, 0, 1)
	if err != nil || len(checkpoint) != 1 {
		t.Fatal("missing Design checkpoint", err)
	}
	final := AgentTurn{ConnectionID: conn, Done: true, Outcome: "done", ReplyTo: design.req.MessageID, TurnNonce: "review", Body: json.RawMessage(`{"v":2,"done":true,"message":{"role":"assistant","state":"completed","content":"Design-only result"}}`)}
	response, _, err := d.UpdateAgentTurn(ctx, user, space, design.channel, design.thread, checkpoint[0].ID, final)
	if err != nil {
		t.Fatal("close Design", err)
	}
	copy := LibraryCopy{Source: LibrarySource{Kind: "result", SpaceID: space, ConversationID: design.channel, ID: design.thread, Version: response.Seq}, Destination: "personal", Nonce: uuid.NewString()}
	if _, err = d.ReviewLibraryCopy(ctx, user, copy); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatal("connector result exported", err)
	}
	review, err := d.ThreadEnvironment(ctx, user, space, design.channel, design.thread, nil)
	if err != nil {
		t.Fatal(err)
	}
	detached, err := d.ThreadEnvironment(ctx, user, space, design.channel, design.thread, &AgentEnvironmentChange{ReviewDigest: review.ReviewDigest, Enabled: &yes, Revision: review.Revision})
	if err != nil || !detached.CanRun || len(detached.Bindings) > 0 {
		t.Fatal("detach connector", err)
	}
	if _, err = d.ReviewLibraryCopy(ctx, user, copy); !errors.Is(err, ErrLibraryForbidden) {
		t.Error("detaching connector enabled export of old result", err)
	}
	if count(t, d, `SELECT count(*) FROM space_agent_messages WHERE id=$1 AND space_result_only IS TRUE`, response.ID) != 1 {
		t.Fatal("missing connector provenance")
	}
	// Entries from pre-provenance servers may have used any prior revision.
	exec(t, d, `UPDATE space_agent_messages SET space_result_only=NULL WHERE id=$1`, response.ID)
	if _, err = d.ReviewLibraryCopy(ctx, user, copy); !errors.Is(err, ErrLibraryForbidden) {
		t.Error("old response exported without provenance", err)
	}
	copy.Destination = space
	if _, err = d.ReviewLibraryCopy(ctx, user, copy); err != nil {
		t.Fatal("in-Space save denied", err)
	}

	// This is a per-result boundary, not a permanent restriction on the thread.
	sent, err := d.SendAgentThreadMessage(ctx, user, space, design.channel, design.thread, AgentSend{Body: bodyFor("independent"), ClientNonce: "fresh", ConnectionID: conn, HostOnly: true, Target: device.ID, EnvironmentRevision: detached.Revision}, conns)
	if err != nil || sent.Queued == nil {
		t.Fatal("fresh queue", err)
	}
	run, err := d.ClaimAgentQueueEntry(ctx, user, space, design.channel, design.thread, sent.Queued.ID, AgentClaim{ConnectionID: conn, DeviceID: device.ID, EnvironmentSchema: 1}, conns)
	if err != nil || run.Message == nil || run.SessionScope == design.req.Scope {
		t.Fatal("reused a protected session", err)
	}
	final.ReplyTo, final.TurnNonce = run.Message.ID, "fresh-reply"
	final.Body = json.RawMessage(`{"v":2,"done":true,"message":{"role":"assistant","state":"completed","content":"Without attached file"}}`)
	fresh, _, err := d.PostAgentTurn(ctx, user, space, design.channel, design.thread, final)
	if err != nil {
		t.Fatal("fresh result", err)
	}
	copy.Source.Version, copy.Destination, copy.Nonce = fresh.Seq, "personal", uuid.NewString()
	if reviewed, err := d.ReviewLibraryCopy(ctx, user, copy); err != nil || string(reviewed.Response) != "Without attached file" {
		t.Fatal("fresh manager export denied", err)
	}

}

func TestAgentContextStoppedLeaseCannotWriteNewSessionOrCheckpoints(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, actor, thread, space, channel := f.ctx, f.database, f.bob.ID, f.main.ID, f.space.ID, f.channel.ID
	const conn = "i.actor"
	run := f.send(t, f.bob, thread, "run", conn, fakeAgentConnections{conn: actor})
	if _, _, err := d.ControlAgentRun(ctx, actor, thread, run.Message.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetAgentRunState(ctx, actor, conn, thread, AgentRunWorking); !errors.Is(err, ErrAgentRequestStale) {
		t.Errorf("stop allowed state change: %v", err)
	}
	if _, err := d.PutAgentThreadSession(ctx, actor, space, channel, thread, AgentSessionWrite{Version: 1, ConnectionID: conn, Body: bodyFor("late resume")}); !errors.Is(err, ErrAgentRequestStale) {
		t.Errorf("stop allowed session write: %v", err)
	}
	turn := AgentTurn{ConnectionID: conn, ReplyTo: run.Message.ID, TurnNonce: "checkpoint", Body: bodyFor("late progress")}
	if _, _, err := d.PostAgentTurn(ctx, actor, space, channel, thread, turn); !errors.Is(err, ErrAgentRequestStale) {
		t.Errorf("stop allowed live progress: %v", err)
	}
	turn.Done, turn.Outcome = true, "stopped"
	if msg, released, err := d.PostAgentTurn(ctx, actor, space, channel, thread, turn); err != nil || !released || msg.StoppedBy == nil {
		t.Fatalf("stop failed to close: %v", err)
	}

	// Also cover a stop after the first checkpoint has already been stored.
	run = f.send(t, f.bob, thread, "another", conn, fakeAgentConnections{conn: actor})
	turn = AgentTurn{ConnectionID: conn, ReplyTo: run.Message.ID, TurnNonce: "another-checkpoint", Body: bodyFor("in progress")}
	msg, _, err := d.PostAgentTurn(ctx, actor, space, channel, thread, turn)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = d.ControlAgentRun(ctx, actor, thread, run.Message.ID, true); err != nil {
		t.Fatal(err)
	}
	turn.Body = bodyFor("late update")
	if _, _, err = d.UpdateAgentTurn(ctx, actor, space, channel, thread, msg.ID, turn); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatal("stopped turn updated", err)
	}
	turn.Done = true
	if got, released, err := d.UpdateAgentTurn(ctx, actor, space, channel, thread, msg.ID, turn); err != nil || !released || got.StoppedBy == nil {
		t.Fatal("terminal checkpoint failed", err)
	}
}
