package db

import (
	. "github.com/misty-org/misty-server/internal/platform/db"
	"testing"
)

// The archived client needs a Project for the second Library. Current
// libraries belong to their Space. scripts/test-agent-upgrade.sh supplies
// the legacy adapter only inside its disposable copy of the old checkout.
var prepareUpgradeLibrary = func(*testing.T, *artifactsFixture) {}

func TestSeedUpgradeFixture(t *testing.T) {
	f := newArtifactsFixture(t, "migration")
	ctx, d, owner, space := f.ctx, f.database, f.owner.ID, f.space.ID
	if _, err := addTestSpaceAgent(ctx, d, owner, space, threadAgentID, "Scout"); err != nil {
		t.Fatal(err)
	}
	restricted := f.privateChannel(t)
	f.single(t, f.crew.ID)
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	for _, c := range []*SpaceConversation{direct, restricted} {
		if _, _, err := d.CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx, f.crew.ID, space, c.ID, plainSpans("fixture in "+c.Title), nil, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		device := testDevice(i)
		if _, err := d.HelloAccountDevice(ctx, owner, "", device); err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetDeviceRemoteControl(ctx, owner, device.ID, i == 1); err != nil {
			t.Fatal(err)
		}
	}

	channel, err := d.CreateSpaceChannelInCategory(ctx, owner, space, "scout", nil, nil, "agent", threadAgentID, "")
	if err != nil {
		t.Fatal(err)
	}
	threads, err := d.AgentThreads(ctx, owner, space, channel.ID)
	if err != nil || len(threads) != 1 {
		t.Fatalf("main thread: %v", err)
	}
	thread := threads[0].ID
	connections := fakeAgentConnections{"fixture.desktop": owner}
	sent, err := d.SendAgentThreadMessage(ctx, owner, space, channel.ID, thread, AgentSend{Body: bodyFor("check poster"), ClientNonce: "upgrade-request", ConnectionID: "fixture.desktop"}, connections)
	if err != nil || sent.Message == nil || !sent.Lease {
		t.Fatalf("seed request: %v", err)
	}
	if _, released, err := d.PostAgentTurn(ctx, owner, space, channel.ID, thread, AgentTurn{Body: bodyFor("poster checked"), ReplyTo: sent.Message.ID, TurnNonce: "upgrade-turn", ConnectionID: "fixture.desktop", Done: true}); err != nil || !released {
		t.Fatalf("seed response: %v", err)
	}
	if queued, err := d.SendAgentThreadMessage(ctx, owner, space, channel.ID, thread, AgentSend{Body: bodyFor("next step"), ClientNonce: "upgrade-queue", Target: testDevice(1).ID}, connections); err != nil || queued.Queued == nil {
		t.Fatalf("seed queue: %v", err)
	}

	a := f.create(t, owner, "Poster.md", "first")
	f.save(t, owner, a.ID, "second")
	home, err := d.TestingCreateSpace(ctx, f.crew.ID, "Daybreak")
	if err != nil {
		t.Fatal(err)
	}
	other := artifactsFixture{rolesFixture: rolesFixture{ctx: ctx, database: d, owner: f.crew, space: home, crew: f.owner, rest: f.rest}}
	prepareUpgradeLibrary(t, &other)
	other.create(t, f.crew.ID, "Poster.md", "unrelated")
}
