package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func agentProjectOf(t *testing.T, f agentThreadFixture) string {
	t.Helper()
	agents, err := f.database.SpaceAgents(f.ctx, f.bob.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if agent.AgentID == bobAgentID && agent.ProjectID != "" {
			return agent.ProjectID
		}
	}
	t.Fatal("the fixture's agent lives in no Project")
	return ""
}

func channelAsSeenBy(t *testing.T, f agentThreadFixture, user *User) SpaceConversation {
	t.Helper()
	channels, err := f.database.SpaceConversations(f.ctx, user.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range channels {
		if channel.ID == f.channel.ID {
			return channel
		}
	}
	t.Fatalf("%s doesn't see the agent channel", user.Email)
	return SpaceConversation{}
}

func listedAgent(t *testing.T, f agentThreadFixture, user *User) SpaceAgent {
	t.Helper()
	agents, err := f.database.SpaceAgents(f.ctx, user.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if agent.AgentID == bobAgentID {
			return agent
		}
	}
	t.Fatalf("%s doesn't see the agent", user.Email)
	return SpaceAgent{}
}

func TestAMemberOutsideTheAgentsProjectReadsItsChannelButCantRunIt(t *testing.T) {
	f := newAgentThreadFixture(t)
	project := agentProjectOf(t, f)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID, "i.carol": f.carol.ID}
	thread := f.main.ID

	outside := channelAsSeenBy(t, f, f.carol)
	if outside.ProjectMember == nil || *outside.ProjectMember || outside.ProjectName == "" {
		t.Fatalf("the channel as carol sees it = member %v, name %q; want her told which Project she is outside",
			outside.ProjectMember, outside.ProjectName)
	}
	inside := channelAsSeenBy(t, f, f.bob)
	if inside.ProjectMember == nil || !*inside.ProjectMember || inside.ProjectName == "" {
		t.Fatalf("the channel as bob sees it = member %v, name %q", inside.ProjectMember, inside.ProjectName)
	}
	if agent := listedAgent(t, f, f.carol); agent.ProjectMember {
		t.Fatal("the agent's listing told carol she may run it")
	}
	if agent := listedAgent(t, f, f.bob); !agent.ProjectMember {
		t.Fatal("the agent's listing told bob, in its Project, he may not run it")
	}

	if listed, err := f.database.AgentThreads(f.ctx, f.carol.ID, f.space.ID, f.channel.ID); err != nil || len(listed) != 1 {
		t.Fatalf("carol listing the channel's threads = %+v, %v", listed, err)
	}
	if _, err := f.database.AgentThreadMessages(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread, 0, 0); err != nil {
		t.Fatalf("carol reading the main thread: %v", err)
	}
	if _, err := f.database.SendAgentThreadMessage(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread,
		AgentSend{Body: bodyFor("carol-1"), ClientNonce: "carol-1", ConnectionID: "i.carol"}, conns); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("carol starting a run of an agent outside her Projects: %v", err)
	}
	if _, err := f.database.CreateAgentThread(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, AgentThreadInput{Open: true}); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("carol making a thread with the agent: %v", err)
	}
	if held := count(t, f.database, `SELECT count(*) FROM space_agent_leases WHERE thread_id=$1`, thread); held != 0 {
		t.Fatal("a refused send left a run behind")
	}

	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	waiting := f.send(t, f.alice, thread, "alice-1", "i.alice", conns)
	if waiting.Queued == nil {
		t.Fatalf("alice's message during bob's turn = %+v", waiting)
	}
	if released, err := f.database.ReleaseAgentLease(f.ctx, thread, "i.bob"); err != nil || !released {
		t.Fatalf("ending bob's run released %v, %v", released, err)
	}
	delete(conns, "i.alice")
	if _, err := f.database.ClaimAgentQueueEntry(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID,
		AgentClaim{ConnectionID: "i.carol"}, conns); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("carol taking over a queued message with Run it here: %v", err)
	}

	if _, err := f.database.AddProjectMember(f.ctx, f.alice.ID, f.space.ID, project, f.carol.ID, ""); err != nil {
		t.Fatal(err)
	}
	if joined := channelAsSeenBy(t, f, f.carol); joined.ProjectMember == nil || !*joined.ProjectMember || joined.ProjectName == "" {
		t.Fatalf("the channel once carol is in the Project = member %v, name %q", joined.ProjectMember, joined.ProjectName)
	}
	if _, err := f.database.ClaimAgentQueueEntry(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID,
		AgentClaim{ConnectionID: "i.carol"}, conns); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("project membership permitted takeover: %v", err)
	}
	if err := f.database.WithdrawAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID, conns); err != nil {
		t.Fatal(err)
	}
	if !f.send(t, f.carol, thread, "carol-1", "i.carol", conns).Lease {
		t.Fatal("carol could not start her own run")
	}

	if err := f.database.RemoveProjectMember(f.ctx, f.alice.ID, f.space.ID, project, f.carol.ID); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("cd", 32)
	if _, err := f.database.PrepareAgentChunk(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread, hash, "i.carol", 1); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("a removed member uploading her run's folder: %v", err)
	}
	if _, err := f.database.PutAgentThreadSession(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread,
		AgentSessionWrite{Body: bodyFor("session"), Version: 1, Expected: 0, ConnectionID: "i.carol"}); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("a removed member writing her run's session: %v", err)
	}
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread,
		AgentTurn{Body: bodyFor("the reply"), TurnNonce: "turn-carol", ConnectionID: "i.carol"}); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("a removed member storing her run's turn: %v", err)
	}
}
