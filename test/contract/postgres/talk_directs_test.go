package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func talkStartUpload(database *Database, user *User, spaceID, conversationID, name string) error {
	_, err := database.CreateLibraryUploadForConversation(context.Background(), user.ID, spaceID, conversationID, UploadPurposeChatAttachment,
		name, "image/png", 64, strings.Repeat("e", 64), "library/talk-"+name, "token-"+name, time.Now().Add(time.Hour))
	return err
}

func TestTalkMigratedPairsWithoutFriendshipTakeNoUploads(t *testing.T) {
	f := newChannelsFixture(t, "talk-upload")
	old, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, old.ID, plainSpans("old news"), nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MigrateSpaceDirectMessages(f.ctx); err != nil {
		t.Fatal(err)
	}
	pair := directWith(t, f.rolesFixture, f.crew.ID, 2)
	if !pair.ReadOnly {
		t.Fatalf("a migrated pair of non-friends = %#v, want read only", pair)
	}
	for _, user := range []*User{f.owner, f.crew} {
		if err := talkStartUpload(f.database, user, pair.ID, "", "before-"+user.ID+".png"); !errors.Is(err, ErrLibraryForbidden) {
			t.Fatalf("an upload into a pair that aren't friends: %v", err)
		}
	}
	if _, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, pair.ID, plainSpans("hello?"), nil, nil, "", ""); !errors.Is(err, ErrNotFriends) {
		t.Fatalf("a message into a pair that aren't friends: %v", err)
	}
	if err := talkStartUpload(f.database, f.stranger, pair.ID, "", "stranger.png"); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("a stranger's upload into the pair: %v", err)
	}
	makeFriends(t, f.database, f.ctx, f.owner, f.crew)
	if err := talkStartUpload(f.database, f.crew, pair.ID, "space_conversation_elsewhere", "aimed.png"); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an upload into a DM aimed at a conversation: %v", err)
	}
	if err := talkStartUpload(f.database, f.crew, pair.ID, "", "after.png"); err != nil {
		t.Fatalf("an upload once they are friends: %v", err)
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_library_uploads WHERE space_id=$1`, pair.ID); n != 1 {
		t.Fatalf("uploads into the pair = %d, want only the one between friends", n)
	}
	if again, err := f.database.Direct(f.ctx, f.owner.ID, pair.ID); err != nil || again.ReadOnly {
		t.Fatalf("the pair once friends = %#v, %v", again, err)
	}
}

func TestTalkMigratedGroupsKeepAtMostTenPeopleWithTheirStarter(t *testing.T) {
	f := newChannelsFixture(t, "talk-migrate-big")
	group, err := f.database.CreateGroupDirectConversation(f.ctx, f.owner.ID, f.space.ID, []string{f.crew.ID, f.rest.ID})
	if err != nil {
		t.Fatal(err)
	}
	extra := []string{}
	for index := 0; index < 9; index++ {
		extra = append(extra, f.talkJoin(t, fmt.Sprintf("talk_big_%d", index)).ID)
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, f.owner.ID, f.space.ID, group.ID, extra[:7]); err != nil {
		t.Fatal(err)
	}
	for _, id := range extra[7:] {
		exec(t, f.database, `INSERT INTO space_conversation_members(conversation_id,user_id,joined_at) VALUES($1,$2,NOW()+interval '1 minute')`, group.ID, id)
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, group.ID, plainSpans("big group"), nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MigrateSpaceDirectMessages(f.ctx); err != nil {
		t.Fatal(err)
	}
	moved := directWith(t, f.rolesFixture, f.owner.ID, 10)
	members := memberIDs(moved)
	if !slices.Contains(members, f.owner.ID) || !slices.Contains(members, f.crew.ID) || slices.Contains(members, extra[7]) || slices.Contains(members, extra[8]) {
		t.Fatalf("migrated group members = %v", members)
	}
	if owner := text(t, f.database, `SELECT owner_user_id FROM spaces WHERE id=$1`, moved.ID); owner != f.owner.ID {
		t.Fatalf("the migrated group belongs to %s, want its starter %s", owner, f.owner.ID)
	}
	if got := spaceTexts(t, f.rolesFixture, f.crew.ID, moved.ID); !slices.Equal(got, []string{"big group"}) {
		t.Fatalf("migrated history = %v", got)
	}
	if hasDirect(t, f.database, f.ctx, extra[8], moved.ID) {
		t.Fatal("someone past the tenth seat came along")
	}
}

func TestTalkResourceAudiencesAreSpaceOrOneConversation(t *testing.T) {
	cases := []struct {
		kind, conversation string
		want               SpaceResourceAudience
		err                error
	}{
		{"", "", SpaceResourceAudience{Kind: SpaceAudienceSpace}, nil},
		{" space ", "", SpaceResourceAudience{Kind: SpaceAudienceSpace}, nil},
		{"space", "space_conversation_x", SpaceResourceAudience{}, ErrSpaceInvalid},
		{"conversation", " space_conversation_x ", SpaceResourceAudience{Kind: SpaceAudienceConversation, ConversationID: "space_conversation_x"}, nil},
		{"conversation", " ", SpaceResourceAudience{}, ErrSpaceInvalid},
		{"channel", "space_conversation_x", SpaceResourceAudience{}, ErrSpaceInvalid},
	}
	for _, c := range cases {
		got, err := NormalizeResourceAudience(c.kind, c.conversation)
		if got != c.want || !errors.Is(err, c.err) {
			t.Fatalf("NormalizeResourceAudience(%q, %q) = %#v, %v; want %#v, %v", c.kind, c.conversation, got, err, c.want, c.err)
		}
	}
}
