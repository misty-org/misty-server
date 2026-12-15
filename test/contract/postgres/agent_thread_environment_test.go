package db

import (
	"errors"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"testing"
)

func TestAgentThreadEnvironmentRequiresExactHostActorAndReviewedDocument(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "")
	f := newAgentThreadFixture(t)
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	db, ctx, space, thread, channel, actor := f.database, f.ctx, f.space.ID, f.main.ID, f.channel.ID, f.bob.ID
	lib := artifactsFixture{rolesFixture: rolesFixture{database: db, ctx: ctx, space: f.space}}
	doc := lib.create(t, f.alice.ID, "brief.md", "Only this version")
	yes, no := true, false
	put := AgentEnvironmentChange{Enabled: &yes, ArtifactID: doc.ID, Version: 1}
	if _, err := db.ThreadEnvironment(ctx, actor, space, channel, thread, &put); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("creator granted scope: %v", err)
	}
	review, err := db.ThreadEnvironment(ctx, f.alice.ID, space, channel, thread, nil)
	if err != nil || review.ReviewDigest == "" {
		t.Fatalf("missing review: %v", err)
	}
	put.ReviewDigest = "stale"
	if _, err = db.ThreadEnvironment(ctx, f.alice.ID, space, channel, thread, &put); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("stale review: %v", err)
	}
	put.ReviewDigest = review.ReviewDigest
	e, err := db.ThreadEnvironment(ctx, f.alice.ID, space, channel, thread, &put)
	if err != nil || e.Revision != 1 || e.State != "enforced" || len(e.Bindings) != 1 {
		t.Fatalf("grant: %+v %v", e, err)
	}
	if _, err = db.ThreadEnvironment(ctx, f.alice.ID, space, channel, thread, &put); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("stale update: %v", err)
	}
	device := "dev_0b6f4f3e-8a35-4c55-9a62-5c8b7e2a1d90"
	if _, err = db.HelloAccountDevice(ctx, actor, "", AccountDevice{ID: device, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.SetDeviceRemoteControl(ctx, actor, device, true); err != nil {
		t.Fatal(err)
	}
	if _, err = db.EnterDevicePresence(ctx, actor, device, "i.host", PresenceHost); err != nil {
		t.Fatal(err)
	}
	conns := fakeAgentConnections{"i.host": actor}
	in := AgentSend{Body: bodyFor("summarize"), ClientNonce: "m", ConnectionID: "i.host"}
	send := func() (AgentSent, error) {
		return db.SendAgentThreadMessage(ctx, actor, space, channel, thread, in, conns)
	}
	if _, err = send(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("legacy direct run: %v", err)
	}
	in.Target, in.HostOnly, in.EnvironmentRevision = device, true, 1
	sent, err := send()
	if err != nil || sent.Queued == nil {
		t.Fatalf("queue %v", err)
	}
	c := AgentClaim{ConnectionID: "i.host", DeviceID: device}
	claim := func() (AgentSent, error) {
		return db.ClaimAgentQueueEntry(ctx, actor, space, channel, thread, sent.Queued.ID, c, conns)
	}
	if _, err = claim(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("legacy host claimed: %v", err)
	}
	c.EnvironmentSchema = 1
	if _, _, err = db.SetDeviceReadiness(ctx, "i.host", actor, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err = claim(); !errors.Is(err, ErrAgentEngineNotReady) {
		t.Fatalf("unsupported claim %v", err)
	}
	if count(t, db, `SELECT count(*) FROM space_agent_queue WHERE id=$1`, sent.Queued.ID) != 1 {
		t.Fatal("unsupported host consumed prompt")
	}
	if _, _, err = db.SetDeviceReadiness(ctx, "i.host", actor, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	run, err := claim()
	if err != nil || run.EnvironmentSchema != 1 || !run.Lease {
		t.Fatalf("claim %+v %v", run, err)
	}
	req := AgentEnvironmentRequest{Scope: run.SessionScope, ConnectionID: c.ConnectionID, DeviceID: c.DeviceID, MessageID: run.Message.ID}
	resolve := func(who string) (AgentRunSnapshot, error) {
		return db.ResolveThreadEnvironment(ctx, who, space, channel, thread, req)
	}
	if _, err = resolve(f.alice.ID); err == nil {
		t.Fatal("admin resolved someone else's grant")
	}
	s, err := resolve(actor)
	if err != nil || s.Document == nil || s.Document.ID != doc.ID || s.ActorID != actor || s.OutputScope != "thread" {
		t.Fatalf("resolve %+v %v", s, err)
	}
	lib.save(t, f.alice.ID, doc.ID, "changed")
	if _, err = resolve(actor); err == nil {
		t.Fatal("stale document delivered")
	}
	if _, err = db.AgentRunReaders(ctx, actor, "i.host", thread); err == nil {
		t.Fatal("stale live output accepted")
	}
	if _, _, err = db.PostAgentTurn(ctx, actor, space, channel, thread, AgentTurn{ConnectionID: "i.host", TurnNonce: "t", ReplyTo: req.MessageID, Body: bodyFor("result")}); err == nil {
		t.Fatal("stale checkpoint accepted")
	}
	revoked, err := db.ThreadEnvironment(ctx, f.alice.ID, space, channel, thread, &AgentEnvironmentChange{Revision: 1, Enabled: &no})
	if err != nil || revoked.State != "revoked" || revoked.CanRun {
		t.Fatalf("revocation %+v %v", revoked, err)
	}
	in.ClientNonce, in.EnvironmentRevision = "next", 0
	if _, err = send(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("revoked grant downgraded %v", err)
	}
}

func TestAgentEnvironmentStopsOldGuestLinksAndDeniesNewOnes(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "")
	f := newAgentThreadFixture(t)
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	d, ctx, user, space, channel, thread := f.database, f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID
	if err := d.SetSpaceGuestLinksEnabled(ctx, user, space, true); err != nil {
		t.Fatal(err)
	}
	create := func() (string, error) {
		_, token, err := d.CreateSpaceGuestLink(ctx, user, space, channel, thread, SpaceGuestLinkCreateInput{Scope: "comment"})
		return token, err
	}
	token, err := create()
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := d.PostGuestThreadComment(ctx, token, "Guest", "Human reply"); err != nil || msg.Kind != "comment" {
		t.Fatalf("comment %+v %v", msg, err)
	}
	if view, err := d.ResolveGuestThreadLink(ctx, token, 0); err != nil || len(view.Messages) != 1 {
		t.Fatalf("guest: %+v %v", view, err)
	}
	for rev, enable := range []bool{true, false} {
		if _, err = d.ThreadEnvironment(ctx, user, space, channel, thread, &AgentEnvironmentChange{Enabled: &enable, Revision: int64(rev)}); err != nil {
			t.Fatal(err)
		}
		if _, err = create(); !errors.Is(err, ErrGuestLinkNotFound) {
			t.Fatalf("created guest link %v", err)
		}
		if _, err = d.ResolveGuestThreadLink(ctx, token, 0); !errors.Is(err, ErrGuestLinkNotFound) {
			t.Fatalf("legacy guest view %v", err)
		}
		if _, err = d.PostGuestThreadComment(ctx, token, "Guest", "new reply"); !errors.Is(err, ErrGuestLinkNotFound) {
			t.Fatalf("legacy guest write %v", err)
		}
	}
}
