package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestCoreKeepsOnlyItsConversationAndRepliesComeFromTheMemberWhoRanThem(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	owner, err := database.CreateUser("core-owner@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	crew, err := database.CreateUser("core-crew@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := database.CreateUser("core-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space := createTestSpace(t, database, ctx, owner.ID, "Core")
	invite, err := database.TestingInviteToSpace(ctx, owner.ID, space.ID, crew.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, crew.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}

	core, err := database.GetOrInitSpaceOrchestrator(ctx, owner.ID, space.ID)
	if err != nil {
		t.Fatalf("GetOrInitSpaceOrchestrator() error = %v", err)
	}
	if core.Name != "Core" || core.ConversationID == "" {
		t.Fatalf("Core = %+v", core)
	}
	name := "Helper"
	updated, err := database.UpdateSpaceOrchestrator(ctx, crew.ID, space.ID, SpaceOrchestratorPatch{Name: &name})
	if err != nil || updated.Name != name {
		t.Fatalf("UpdateSpaceOrchestrator() = %+v, %v", updated, err)
	}

	asked, err := database.CreateSpaceCoreMessage(ctx, owner.ID, space.ID, "user", "Plan the launch")
	if err != nil {
		t.Fatalf("user message error = %v", err)
	}
	if asked.SenderUserID == nil || *asked.SenderUserID != owner.ID || asked.RunByUserID != nil {
		t.Fatalf("user message = %+v", asked)
	}
	reply, err := database.CreateSpaceCoreMessage(ctx, crew.ID, space.ID, "assistant", "Here is a plan")
	if err != nil {
		t.Fatalf("reply error = %v", err)
	}
	if reply.SenderUserID != nil || reply.RunByUserID == nil || *reply.RunByUserID != crew.ID {
		t.Fatalf("reply = %+v", reply)
	}

	messages, err := database.ListSpaceCoreMessages(ctx, crew.ID, space.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].ID != asked.ID || messages[1].ID != reply.ID {
		t.Fatalf("messages = %+v", messages)
	}
	if messages[1].Role != "assistant" || messages[1].RunByUserID == nil || *messages[1].RunByUserID != crew.ID {
		t.Fatalf("stored reply = %+v", messages[1])
	}

	if _, err := database.CreateSpaceCoreMessage(ctx, stranger.ID, space.ID, "assistant", "Not a member"); err == nil {
		t.Fatal("a stranger appended Core's reply")
	}
	if _, err := database.CreateSpaceCoreMessage(ctx, owner.ID, space.ID, "system", "Nope"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("unknown role error = %v", err)
	}
	if _, err := database.ListSpaceCoreMessages(ctx, stranger.ID, space.ID, 10); err == nil {
		t.Fatal("a stranger read Core's conversation")
	}
}
