package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func sealedSnapshot(epoch byte, body string) []byte {
	return append(append([]byte("MSS1"), 0, 0, 0, 0, 0, 0, 0, epoch), body...)
}

func snapshotID(fill string) string {
	return strings.Repeat(fill, 32)
}

func TestChatSnapshotsAreSealedAndOnlyForTheProjectsMembers(t *testing.T) {
	f := newRolesFixture(t, "chat-snapshots")
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Shared chats")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	head, body := sealedSnapshot(0, "title"), sealedSnapshot(0, "messages")
	if _, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, snapshotID("a"), []byte("Fix login"), body); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unsealed head was kept: %v", err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, snapshotID("a"), head, []byte("we talked about the login")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unsealed body was kept: %v", err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, "not-an-id", head, body); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a snapshot with a bad id was kept: %v", err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, snapshotID("a"), head, sealedSnapshot(1, "messages")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a snapshot sealed under two keys was kept: %v", err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, snapshotID("a"), head, sealedSnapshot(0, strings.Repeat("x", MaxSnapshotBodyBytes))); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an oversized snapshot was kept: %v", err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.owner.ID, project.ID, snapshotID("a"), head, body); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project shared a chat into it: %v", err)
	}
	theirs, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, snapshotID("a"), head, body)
	if err != nil || theirs.AuthorUserID != f.rest.ID || theirs.Epoch != 0 {
		t.Fatalf("AddChatSnapshot() = %#v, %v", theirs, err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.crew.ID, project.ID, snapshotID("a"), head, body); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("a snapshot replaced another with its id: %v", err)
	}
	mine, err := f.database.AddChatSnapshot(f.ctx, f.crew.ID, project.ID, snapshotID("b"), head, body)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := f.database.ChatSnapshots(f.ctx, f.crew.ID, project.ID)
	if err != nil || len(listed) != 2 {
		t.Fatalf("ChatSnapshots() = %#v, %v", listed, err)
	}
	for _, snapshot := range listed {
		if len(snapshot.Body) != 0 || string(snapshot.Head) != string(head) {
			t.Fatalf("the list carried more than each snapshot's head: %#v", snapshot)
		}
	}
	read, err := f.database.ChatSnapshot(f.ctx, f.crew.ID, project.ID, theirs.ID)
	if err != nil || string(read.Body) != string(body) || read.AuthorUserID != f.rest.ID {
		t.Fatalf("ChatSnapshot() = %#v, %v", read, err)
	}
	if _, err := f.database.ChatSnapshots(f.ctx, f.owner.ID, project.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project listed its shared chats: %v", err)
	}
	if _, err := f.database.ChatSnapshot(f.ctx, f.owner.ID, project.ID, theirs.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project read a shared chat: %v", err)
	}
	other, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Elsewhere")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.ChatSnapshot(f.ctx, f.crew.ID, other.ID, theirs.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a shared chat was read through another Project: %v", err)
	}
	if err := f.database.DeleteChatSnapshot(f.ctx, f.rest.ID, project.ID, mine.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin removed someone else's shared chat: %v", err)
	}
	if err := f.database.DeleteChatSnapshot(f.ctx, f.crew.ID, project.ID, theirs.ID); err != nil {
		t.Fatalf("a Project admin couldn't remove a member's shared chat: %v", err)
	}
	own, err := f.database.AddChatSnapshot(f.ctx, f.rest.ID, project.ID, snapshotID("c"), head, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteChatSnapshot(f.ctx, f.rest.ID, project.ID, own.ID); err != nil {
		t.Fatalf("an author couldn't remove their own shared chat: %v", err)
	}
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddChatSnapshot(f.ctx, f.crew.ID, project.ID, snapshotID("d"), head, body); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a snapshot under the removed member's key was kept: %v", err)
	}
	if _, err := f.database.ChatSnapshots(f.ctx, f.rest.ID, project.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a removed member still lists the shared chats: %v", err)
	}
	if _, err := f.database.ChatSnapshot(f.ctx, f.rest.ID, project.ID, mine.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a removed member still reads a shared chat: %v", err)
	}
}
