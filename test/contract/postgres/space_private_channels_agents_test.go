package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func agentThreadTitle(title string) *string { return &title }

func TestASingleOutlivesItsAgentBeingRemovedBySomeoneElse(t *testing.T) {
	f := newAgentFixture(t, "single-agent-removed")
	own := f.single(t, f.crew.ID)
	other := f.single(t, f.rest.ID)
	if _, err := f.database.CreateAgentThread(f.ctx, f.rest.ID, f.space.ID, other.ID, AgentThreadInput{Open: true}); !errors.Is(err, ErrAgentProjectMember) {
		t.Fatalf("a thread on a Single whose agent lives in a Project its maker isn't in: %v", err)
	}
	var projectID string
	if err := f.database.Conn.QueryRow(`SELECT project_id FROM space_agents WHERE space_id=$1 AND agent_id=$2`, f.space.ID, threadAgentID).Scan(&projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddProjectMember(f.ctx, f.crew.ID, f.space.ID, projectID, f.rest.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateAgentThread(f.ctx, f.rest.ID, f.space.ID, other.ID, AgentThreadInput{Open: true, Title: agentThreadTitle("Prices")}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.RemoveSpaceAgent(f.ctx, f.crew.ID, f.space.ID, threadAgentID); err != nil {
		t.Fatal(err)
	}
	if count(t, f.database, `SELECT count(*) FROM space_conversations WHERE id=$1`, own.ID) != 0 {
		t.Fatal("the remover's own single channel stayed without its agent")
	}
	kept := listedChannel(t, f, f.rest.ID, other.ID)
	if kept == nil || kept.AgentID != nil || kept.AgentUnavailable != AgentUnavailableRemoved {
		t.Fatalf("someone else's single channel after its agent was removed = %#v", kept)
	}
	threads, err := f.database.AgentThreads(f.ctx, f.rest.ID, f.space.ID, other.ID)
	if err != nil || len(threads) != 2 {
		t.Fatalf("the history its maker keeps = %#v, %v", threads, err)
	}
	if _, err := f.database.CreateAgentThread(f.ctx, f.rest.ID, f.space.ID, other.ID, AgentThreadInput{Open: true}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("starting a thread with no agent to run: %v", err)
	}
	heard := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.updated' AND entity_id=$1
		AND payload->>'viewer_user_id'=$2 AND payload->>'agent_unavailable'='removed'`, other.ID, f.rest.ID)
	if heard != 1 {
		t.Fatalf("the single's maker heard of the removal %d times", heard)
	}
	if _, err := f.database.MakeSpaceChannelMulti(f.ctx, f.rest.ID, f.space.ID, other.ID, nil); err == nil {
		t.Fatal("a single channel with no agent was shared with the Space")
	}
}

func TestDeletingAProjectKeepsSinglesOnItsAgents(t *testing.T) {
	f := newAgentFixture(t, "single-project-deleted")
	other := f.single(t, f.rest.ID)
	var projectID string
	if err := f.database.Conn.QueryRow(`SELECT project_id FROM space_agents WHERE space_id=$1 AND agent_id=$2`, f.space.ID, threadAgentID).Scan(&projectID); err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteSpaceProject(f.ctx, f.crew.ID, f.space.ID, projectID); err != nil {
		t.Fatal(err)
	}
	kept := listedChannel(t, f, f.rest.ID, other.ID)
	if kept == nil || kept.AgentID == nil || kept.ProjectID != nil || kept.AgentUnavailable != "" {
		t.Fatalf("a single channel after its agent's Project was deleted = %#v", kept)
	}
	if _, err := f.database.CreateAgentThread(f.ctx, f.rest.ID, f.space.ID, other.ID, AgentThreadInput{Open: true}); err != nil {
		t.Fatalf("running the agent after it left its Project: %v", err)
	}
	heard := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.updated' AND entity_id=$1
		AND payload->>'viewer_user_id'=$2 AND payload->'project_id' = 'null'::jsonb`, other.ID, f.rest.ID)
	if heard != 1 {
		t.Fatalf("the single's maker heard of the move %d times", heard)
	}
}

func TestAChannelOutlivesItsMakersAccountRow(t *testing.T) {
	f := newAgentFixture(t, "channel-maker-gone")
	direct, _ := f.direct(t, f.rest.ID, f.crew.ID)
	single := f.single(t, f.rest.ID)
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "still here"}}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.Exec(`DELETE FROM users WHERE id=$1`, f.rest.ID); err != nil {
		t.Fatalf("deleting the maker's account row: %v", err)
	}
	if count(t, f.database, `SELECT count(*) FROM space_conversations WHERE id=$1`, single.ID) != 0 {
		t.Fatal("a single channel outlived its maker")
	}
	kept := listedChannel(t, f, f.crew.ID, direct.ID)
	if kept == nil || kept.CreatedByUserID != "" || kept.LeftAt == nil {
		t.Fatalf("the other person's direct chat once its maker's row is gone = %#v", kept)
	}
	if messages, err := f.database.SpaceConversationMessages(f.ctx, f.crew.ID, f.space.ID, direct.ID, 0, 50); err != nil || len(messages) != 1 {
		t.Fatalf("the history the other person keeps = %d messages, %v", len(messages), err)
	}
	if _, err := f.database.Conn.Exec(`DELETE FROM users WHERE id=$1`, f.crew.ID); err == nil {
		t.Fatal("deleting an account row took its messages out of someone else's history")
	}
}

func TestAnAgentsOwnerLeavingKeepsOthersSinglesAndTellsTheirMakers(t *testing.T) {
	for _, departure := range []string{"leaves", "is removed"} {
		t.Run(departure, func(t *testing.T) {
			f := newAgentFixture(t, "single-owner-"+map[string]string{"leaves": "left", "is removed": "removed"}[departure])
			own := f.single(t, f.crew.ID)
			other := f.single(t, f.rest.ID)
			multi, _, err := f.database.CreateSpaceChannel(f.ctx, f.owner.ID, f.space.ID, NewSpaceChannel{
				Title: "Scout for all", Kind: "agent", Audience: "space", AgentID: threadAgentID})
			if err != nil {
				t.Fatal(err)
			}
			if departure == "leaves" {
				err = f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID)
			} else {
				err = f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if count(t, f.database, `SELECT count(*) FROM space_agents WHERE space_id=$1 AND agent_id=$2`, f.space.ID, threadAgentID) != 0 {
				t.Fatal("the agent stayed after its owner left the Space")
			}
			if count(t, f.database, `SELECT count(*) FROM space_conversations WHERE id IN ($1,$2)`, own.ID, multi.ID) != 0 {
				t.Fatal("the owner's single or the agent's multi channel outlived the agent")
			}
			kept := listedChannel(t, f, f.rest.ID, other.ID)
			if kept == nil || kept.AgentID != nil || kept.AgentUnavailable != AgentUnavailableRemoved {
				t.Fatalf("someone else's single channel after its agent's owner left = %#v", kept)
			}
			heard := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.updated' AND entity_id=$1
				AND payload->>'viewer_user_id'=$2 AND payload->>'agent_unavailable'='removed'`, other.ID, f.rest.ID)
			if heard != 1 {
				t.Fatalf("the single's maker heard of the removal %d times", heard)
			}
			if count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.deleted' AND entity_id=$1`, multi.ID) != 1 {
				t.Fatal("the Space wasn't told the agent's multi channel went")
			}
			if count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent.removed' AND entity_id=$1 AND space_id=$2`, threadAgentID, f.space.ID) != 1 {
				t.Fatal("the Space wasn't told the agent went")
			}
		})
	}
}
