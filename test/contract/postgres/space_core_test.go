package db

import (
	"context"
	"encoding/json"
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
	if core.Name != "main" || core.ConversationID == "" {
		t.Fatalf("Core = %+v", core)
	}
	name := "Helper"
	updated, err := database.UpdateSpaceOrchestrator(ctx, owner.ID, space.ID, SpaceOrchestratorPatch{Name: &name})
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

func TestAMemberWithoutThePermissionCannotChangeMain(t *testing.T) {
	f := newAgentThreadFixture(t)
	before, err := f.database.GetOrInitSpaceOrchestrator(f.ctx, f.bob.ID, f.space.ID)
	if err != nil || before.CanEdit {
		t.Fatalf("a member's view of main = %+v, %v", before, err)
	}

	text, voice, off, turns := "Taken over", "another-voice", false, 1000
	appearance, skills := json.RawMessage(`{"color":"red"}`), []string{"research"}
	definition := map[string]SpaceOrchestratorPatch{
		"name":         {Name: &text},
		"instructions": {Instructions: &text},
		"context_text": {ContextText: &text},
		"appearance":   {Appearance: &appearance},
		"skills":       {Skills: &skills},
	}
	settings := map[string]SpaceOrchestratorPatch{
		"voice_id":            {VoiceID: &voice},
		"enabled":             {Enabled: &off},
		"voice_turns_per_day": {VoiceTurns: &turns},
	}
	refused := func(userID, field string, patch SpaceOrchestratorPatch) {
		t.Helper()
		if _, err := f.database.UpdateSpaceOrchestrator(f.ctx, userID, f.space.ID, patch); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("changing %s = %v, want ErrSpaceForbidden", field, err)
		}
	}
	for field, patch := range definition {
		refused(f.bob.ID, field, patch)
	}
	for field, patch := range settings {
		refused(f.bob.ID, field, patch)
	}
	after, err := f.database.GetOrInitSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID)
	if err != nil || !after.CanEdit || after.Name != before.Name || after.Instructions != before.Instructions ||
		after.ContextText != before.ContextText || after.VoiceID != before.VoiceID || after.Enabled != before.Enabled {
		t.Fatalf("main after refused changes = %+v, %v", after, err)
	}

	name, permissions := "Channel manager", []string{PermissionChannelsManage}
	role, err := f.database.CreateSpaceRole(f.ctx, f.alice.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &permissions})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.alice.ID, f.space.ID, f.carol.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	for field, patch := range definition {
		if _, err := f.database.UpdateSpaceOrchestrator(f.ctx, f.carol.ID, f.space.ID, patch); err != nil {
			t.Fatalf("a channel manager changing %s = %v", field, err)
		}
	}
	for field, patch := range settings {
		refused(f.carol.ID, field, patch)
	}
	for field, patch := range settings {
		if _, err := f.database.UpdateSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID, patch); err != nil {
			t.Fatalf("the owner changing %s = %v", field, err)
		}
	}
}

func TestCoreMemoriesAreAddedByWhoeverWritesInMainAndDeletedByTheirMakerOrAMainEditor(t *testing.T) {
	f := newAgentThreadFixture(t)
	main, err := f.database.GetOrInitSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	add := func(userID string) *SpaceCoreMemory {
		t.Helper()
		memory, err := f.database.CreateSpaceCoreMemory(f.ctx, userID, f.space.ID, "Launch", "Ships on Friday", "")
		if err != nil {
			t.Fatalf("adding a memory = %v", err)
		}
		return memory
	}
	remove := func(userID, memoryID string) error {
		return f.database.DeleteSpaceCoreMemory(f.ctx, userID, f.space.ID, memoryID)
	}

	bobs, alices := add(f.bob.ID), add(f.alice.ID)
	if err := remove(f.carol.ID, bobs.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleting another's memory = %v, want ErrSpaceForbidden", err)
	}
	if err := remove(f.bob.ID, alices.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleting the owner's memory = %v, want ErrSpaceForbidden", err)
	}
	if err := remove(f.bob.ID, bobs.ID); err != nil {
		t.Fatalf("a member deleting their own memory = %v", err)
	}
	if err := remove(f.alice.ID, add(f.carol.ID).ID); err != nil {
		t.Fatalf("the owner deleting a member's memory = %v", err)
	}

	name, permissions := "Channel manager", []string{PermissionChannelsManage}
	role, err := f.database.CreateSpaceRole(f.ctx, f.alice.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &permissions})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.alice.ID, f.space.ID, f.carol.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	if err := remove(f.carol.ID, alices.ID); err != nil {
		t.Fatalf("a channel manager deleting the owner's memory = %v", err)
	}

	kept := add(f.bob.ID)
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.alice.ID, f.space.ID, main.ConversationID,
		[]SpaceConversationOverwrite{{UserID: f.bob.ID, Deny: []string{PermissionMessagesWrite}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceCoreMemory(f.ctx, f.bob.ID, f.space.ID, "Launch", "Slipped", ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who can't write in main adding a memory = %v, want ErrSpaceForbidden", err)
	}
	if err := remove(f.bob.ID, kept.ID); err != nil {
		t.Fatalf("a member who can't write in main deleting their own memory = %v", err)
	}
}
