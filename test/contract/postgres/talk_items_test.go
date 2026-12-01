package db

import (
	"database/sql"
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
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.owner.ID, f.space.ID, "talk-agent", "Scout"); err != nil {
		t.Fatal(err)
	}
	note, err := f.database.CreateSpaceNoteWithVisibility(f.ctx, f.crew.ID, f.space.ID, "Crew plan",
		SpaceResourceAudience{Kind: SpaceAudienceConversation, ConversationID: channel.ID}, "", VisibilityPublic)
	if err != nil {
		t.Fatal(err)
	}
	cursor := f.lastEventID(t, f.owner.ID)
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.owner.ID, f.space.ID, "agent", "talk-agent", VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "note", note.ID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	for _, user := range []*User{f.owner, f.crew, f.rest} {
		if !talkSeesEvent(t, f, user, cursor, "item.visibility_changed", "talk-agent") {
			t.Fatalf("%s missed the agent's visibility change", user.Email)
		}
	}
	if !talkSeesEvent(t, f, f.crew, cursor, "item.visibility_changed", note.ID) || !talkSeesEvent(t, f, f.owner, cursor, "item.visibility_changed", note.ID) {
		t.Fatal("a reader of the channel missed its note's visibility change")
	}
	if talkSeesEvent(t, f, f.rest, cursor, "item.visibility_changed", note.ID) {
		t.Fatal("a member who can't read the channel was told about its note")
	}
}

func TestTalkFavoritesStopAtTwoThousand(t *testing.T) {
	f := newRolesFixture(t, "talk-favorites")
	if err := f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(f.ctx, `INSERT INTO space_personal_item_state(user_id,space_id,item_key,favorite)
			SELECT $1,$2,'note:n'||g,true FROM generate_series(1,2000) g`, f.crew.ID, f.space.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	favorite := true
	if _, err := f.database.UpdateSpacePersonalItem(f.ctx, f.crew.ID, f.space.ID, "note:extra", &favorite, false); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a favorite past two thousand: %v", err)
	}
	if again, err := f.database.UpdateSpacePersonalItem(f.ctx, f.crew.ID, f.space.ID, "note:n7", &favorite, true); err != nil || !again.Favorite || again.OpenedAt == nil {
		t.Fatalf("starring a favorite again at the cap = %#v, %v", again, err)
	}
	if opened, err := f.database.UpdateSpacePersonalItem(f.ctx, f.crew.ID, f.space.ID, "note:extra", nil, true); err != nil || opened.Favorite {
		t.Fatalf("opening an item at the cap = %#v, %v", opened, err)
	}
	if _, err := f.database.UpdateSpacePersonalItem(f.ctx, f.owner.ID, f.space.ID, "note:extra", &favorite, false); err != nil {
		t.Fatalf("another member's own favorites are not capped by the crew's: %v", err)
	}
	unstar := false
	if _, err := f.database.UpdateSpacePersonalItem(f.ctx, f.crew.ID, f.space.ID, "note:n1", &unstar, false); err != nil {
		t.Fatal(err)
	}
	if starred, err := f.database.UpdateSpacePersonalItem(f.ctx, f.crew.ID, f.space.ID, "note:extra", &favorite, false); err != nil || !starred.Favorite {
		t.Fatalf("a favorite after making room = %#v, %v", starred, err)
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_personal_item_state WHERE user_id=$1 AND favorite`, f.crew.ID); n != 2000 {
		t.Fatalf("favorites = %d, want 2000", n)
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
