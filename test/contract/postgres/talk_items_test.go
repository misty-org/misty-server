package db

import (
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func talkSeesEvent(t *testing.T, f rolesFixture, user *User, after int64, eventType, entityID string) bool {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, user.ID, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.EventType == eventType && event.EntityID == entityID {
			return true
		}
	}
	return false
}

func TestTalkVisibilityEventsFollowTheItemsAudience(t *testing.T) {
	f := newRolesFixture(t, "talk-visibility-events")
	channel := f.privateChannel(t)
	note, err := f.database.CreateSpaceNoteWithVisibility(f.ctx, f.crew.ID, f.space.ID, "Crew plan",
		SpaceResourceAudience{Kind: SpaceAudienceConversation, ConversationID: channel.ID}, "", VisibilityPublic)
	if err != nil {
		t.Fatal(err)
	}
	cursor := f.lastEventID(t, f.owner.ID)
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "note", note.ID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if !talkSeesEvent(t, f, f.crew, cursor, "item.visibility_changed", note.ID) || !talkSeesEvent(t, f, f.owner, cursor, "item.visibility_changed", note.ID) {
		t.Fatal("a reader of the channel missed its note's visibility change")
	}
	if talkSeesEvent(t, f, f.rest, cursor, "item.visibility_changed", note.ID) {
		t.Fatal("a member who can't read the channel was told about its note")
	}
}

func TestTalkMessagesShareOnlyArtifactsOfTheirSpace(t *testing.T) {
	f := newArtifactsFixture(t, "tma")
	report := f.create(t, f.crew.ID, "report.md", "# report")
	chart := f.create(t, f.owner.ID, "chart.md", "# chart")
	send := func(ids ...string) (*SpaceMessage, error) {
		message, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.rest.ID, f.space.ID, plainSpans("see"), ids, nil, "", "")
		return message, err
	}
	if _, err := send(report.ID, newArtifactID()); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sharing an artifact that doesn't exist: %v", err)
	}
	if _, err := send("not an artifact"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sharing a malformed artifact id: %v", err)
	}
	if _, err := send(report.ID, chart.ID); err != nil {
		t.Fatal(err)
	}
	messages, err := f.database.SpaceMessages(f.ctx, f.crew.ID, f.space.ID, 0, 10)
	if err != nil || len(messages) != 1 {
		t.Fatalf("SpaceMessages = %#v, %v", messages, err)
	}
	ids := []string{}
	for _, artifact := range messages[0].Artifacts {
		ids = append(ids, artifact.ID)
	}
	if !slices.Equal(messages[0].ArtifactIDs, []string{report.ID, chart.ID}) || !slices.Equal(ids, []string{report.ID, chart.ID}) {
		t.Fatalf("shared artifacts = %v / %v", messages[0].ArtifactIDs, ids)
	}
	if _, err := f.database.SpaceMessages(f.ctx, f.stranger.ID, f.space.ID, 0, 10); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger reading the Space chat: %v", err)
	}
}
