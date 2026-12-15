package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func TestAgentChannelsAreTheSpacesAndReadLikeAnyChannel(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	carol, err := f.database.CreateUser("carol-agent-channels@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	addTestSpaceMember(t, f.database, f.space.ID, carol.ID)

	if _, err := f.database.CreateSpaceChannelInCategory(ctx, f.alice.ID, f.space.ID, "scout", nil, nil, "agent", "", ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an agent channel naming no agent: %v", err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(ctx, f.alice.ID, f.space.ID, "scout", nil, nil, "text", bobAgentID, ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a text channel naming an agent: %v", err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(ctx, f.alice.ID, f.space.ID, "scout", nil, nil, "agent", "agent-nobody-made", ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("an agent channel naming an unknown agent: %v", err)
	}

	name := "Stewards"
	permissions := []string{spaces.PermissionChannelsManage}
	role, err := f.database.CreateSpaceRole(ctx, f.alice.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &permissions})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(ctx, f.alice.ID, f.space.ID, carol.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	f.grantAgentManager(t)
	if err := f.database.SetSpaceItemVisibility(ctx, f.bob.ID, f.space.ID, "agent", bobAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(ctx, carol.ID, f.space.ID, "scout", nil, nil, "agent", bobAgentID, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager made a channel for someone else's private agent: %v", err)
	}
	if err := f.database.SetSpaceItemVisibility(ctx, f.bob.ID, f.space.ID, "agent", bobAgentID, VisibilityPublic); err != nil {
		t.Fatal(err)
	}

	channel, err := f.database.CreateSpaceChannelInCategory(ctx, carol.ID, f.space.ID, "scout", nil, nil, "agent", bobAgentID, "")
	if err != nil || channel.Kind != "agent" || channel.AgentID == nil || *channel.AgentID != bobAgentID || !channel.Readable {
		t.Fatalf("the agent channel a manager made = %#v, %v", channel, err)
	}

	listed := func(userID string) *SpaceConversation {
		t.Helper()
		items, err := f.database.SpaceConversations(ctx, userID, f.space.ID)
		if err != nil {
			t.Fatal(err)
		}
		for index := range items {
			if items[index].ID == channel.ID {
				return &items[index]
			}
		}
		return nil
	}
	if seen := listed(carol.ID); seen == nil || !seen.Readable || seen.ProjectName == "" {
		t.Fatalf("a member outside the agent's Project sees %#v; want it readable, with the agent's Project", seen)
	}
	if seen := listed(f.bob.ID); seen == nil || !seen.Readable {
		t.Fatalf("the agent's maker sees %#v; want it readable", seen)
	}

	if _, err := f.database.SpaceConversationMessages(ctx, carol.ID, f.space.ID, channel.ID, 0, 50); err != nil {
		t.Fatalf("a member outside the agent's Project couldn't read the channel: %v", err)
	}
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx, f.bob.ID, f.space.ID, channel.ID,
		[]MessageSpan{{Type: "text", Text: "in the clear"}}, nil, nil, "", ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain message went into an agent channel: %v", err)
	}

	renamed, err := f.database.UpdateSpaceConversation(ctx, carol.ID, f.space.ID, channel.ID, "scout-two")
	if err != nil || renamed.Title != "scout-two" || !renamed.Readable {
		t.Fatalf("a manager renames it = %#v, %v", renamed, err)
	}

	if err := f.database.RemoveSpaceAgent(ctx, f.bob.ID, f.space.ID, bobAgentID); err != nil {
		t.Fatal(err)
	}
	if seen := listed(f.alice.ID); seen == nil || seen.AgentID != nil || seen.AgentUnavailable != AgentUnavailableRemoved {
		t.Fatalf("agent removal should keep the channel readable: %#v", seen)
	}
}
