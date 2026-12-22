package db

import (
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAChannelOutlivesItsMakersAccountRow(t *testing.T) {
	f := newRolesFixture(t, "channel-maker-gone")
	direct, _ := f.direct(t, f.rest.ID, f.crew.ID)
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "still here"}}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.Exec(`DELETE FROM users WHERE id=$1`, f.rest.ID); err != nil {
		t.Fatalf("deleting the maker's account row: %v", err)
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
