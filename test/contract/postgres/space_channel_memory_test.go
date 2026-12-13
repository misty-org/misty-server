package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f rolesFixture) putMemory(userID, channelID, owner, content string) (ChannelMemoryFile, error) {
	return f.database.PutChannelMemory(f.ctx, PutChannelMemoryInput{
		SpaceID: f.space.ID, ChannelID: channelID, OwnerHandle: owner, Name: "MEMORY.md", Content: content,
		UserID: userID, UserName: "Member", AgentName: "Scout",
	})
}

func (f rolesFixture) memoryRefused(t *testing.T, userID, channelID string, want error, who string) {
	t.Helper()
	if _, err := f.database.ListChannelMemory(f.ctx, userID, f.space.ID, channelID); !errors.Is(err, want) {
		t.Fatalf("%s listing the channel's memory: %v, want %v", who, err, want)
	}
	if _, err := f.putMemory(userID, channelID, "crew", "overwritten"); !errors.Is(err, want) {
		t.Fatalf("%s writing the channel's memory: %v, want %v", who, err, want)
	}
	if err := f.database.DeleteChannelMemory(f.ctx, userID, f.space.ID, channelID, "crew", "MEMORY.md"); !errors.Is(err, want) {
		t.Fatalf("%s deleting the channel's memory: %v, want %v", who, err, want)
	}
}

func TestASingleChannelsMemoryIsItsMakersAlone(t *testing.T) {
	f := newAgentFixture(t, "memory-single")
	single := f.single(t, f.crew.ID)
	if _, err := f.putMemory(f.crew.ID, single.ID, "crew", "likes short answers"); err != nil {
		t.Fatalf("the maker writing their memory: %v", err)
	}
	files, err := f.database.ListChannelMemory(f.ctx, f.crew.ID, f.space.ID, single.ID)
	if err != nil || len(files) != 1 || files[0].ChannelID != single.ID || files[0].Content != "likes short answers" {
		t.Fatalf("the maker's memory = %#v, %v", files, err)
	}
	f.memoryRefused(t, f.rest.ID, single.ID, ErrSpaceNotFound, "another member")
	f.memoryRefused(t, f.owner.ID, single.ID, ErrSpaceNotFound, "the Space's owner")
	if files, err := f.database.ListChannelMemory(f.ctx, f.crew.ID, f.space.ID, single.ID); err != nil || len(files) != 1 || files[0].Content != "likes short answers" {
		t.Fatalf("the maker's memory after the refusals = %#v, %v", files, err)
	}
}

func TestAMultiChannelsMemoryFollowsItsOverrides(t *testing.T) {
	f := newAgentFixture(t, "memory-multi")
	multi, err := f.database.CreateSpaceChannelInCategory(f.ctx, f.owner.ID, f.space.ID, "Scout", nil, []SpaceConversationOverwrite{
		{UserID: f.rest.ID, Deny: []string{PermissionMessagesRead}},
		{UserID: f.crew.ID, Deny: []string{PermissionMessagesWrite}},
	}, "agent", threadAgentID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.putMemory(f.owner.ID, multi.ID, "owner", "the owner's notes"); err != nil {
		t.Fatalf("a reader who may write: %v", err)
	}
	f.memoryRefused(t, f.rest.ID, multi.ID, ErrSpaceNotFound, "a member denied reading")
	if files, err := f.database.ListChannelMemory(f.ctx, f.crew.ID, f.space.ID, multi.ID); err != nil || len(files) != 1 {
		t.Fatalf("a read-only member's view of the memory = %#v, %v", files, err)
	}
	if _, err := f.putMemory(f.crew.ID, multi.ID, "crew", "mine"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a read-only member writing a folder: %v", err)
	}
	if err := f.database.DeleteChannelMemory(f.ctx, f.crew.ID, f.space.ID, multi.ID, "owner", "MEMORY.md"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a read-only member deleting a folder's file: %v", err)
	}
	if _, err := f.putMemory(f.crew.ID, multi.ID, "", "Space-wide"); err != nil {
		t.Fatalf("the Space-wide memory stays any reader's: %v", err)
	}
}

func TestMemoryGoesWithItsChannel(t *testing.T) {
	f := newAgentFixture(t, "memory-leave")
	single := f.single(t, f.crew.ID)
	if _, err := f.putMemory(f.crew.ID, single.ID, "crew", "private notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.putMemory(f.crew.ID, single.ID, "", "the Space's own"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if left := count(t, f.database, `SELECT count(*) FROM space_memory_files WHERE channel_id=$1`, single.ID); left != 0 {
		t.Fatalf("%d memory files outlived the maker's single channel", left)
	}
	if kept := count(t, f.database, `SELECT count(*) FROM space_memory_files WHERE space_id=$1 AND channel_id IS NULL`, f.space.ID); kept != 1 {
		t.Fatalf("the Space-wide memory = %d files, want 1", kept)
	}
}
