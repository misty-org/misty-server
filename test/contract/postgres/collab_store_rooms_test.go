package db

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/collab"
	"github.com/misty-org/misty-server/internal/collab/file"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func collabSum(state []byte) string {
	sum := sha256.Sum256(state)
	return hex.EncodeToString(sum[:])
}

func TestCollabRoomsAreOnePerKeyInALiveSpace(t *testing.T) {
	f := newRolesFixture(t, "collab-rooms")
	store := f.database.CollabStore()
	defer store.Close()
	options := collab.Options{File: "art_1", History: true, GC: true}
	room, err := store.CreateRoom(f.ctx, f.space.ID, "artifact:one", options)
	if err != nil || !strings.HasPrefix(room.ID, "rm_") || room.SpaceID != f.space.ID || room.Key != "artifact:one" ||
		room.Options != options || room.Generation != 0 || room.Purged {
		t.Fatalf("CreateRoom() = %#v, %v", room, err)
	}
	again, err := store.CreateRoom(f.ctx, f.space.ID, "artifact:one", collab.Options{GC: false})
	if err != nil || again.ID != room.ID || again.Options != options {
		t.Fatalf("a second create for the same key = %#v, %v, want the first room unchanged", again, err)
	}
	if found, err := store.FindRoom(f.ctx, f.space.ID, "artifact:one"); err != nil || found.ID != room.ID {
		t.Fatalf("FindRoom() = %#v, %v", found, err)
	}
	other := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Other collab")
	if _, err := store.FindRoom(f.ctx, other.ID, "artifact:one"); !errors.Is(err, collab.ErrNoRoom) {
		t.Fatalf("a room's key reached into another Space: %v", err)
	}
	if _, err := store.RoomByID(f.ctx, "rm_missing"); !errors.Is(err, collab.ErrNoRoom) {
		t.Fatalf("RoomByID(missing) = %v", err)
	}
	if err := store.SetRoomOwner(f.ctx, room.ID, "http://10.0.0.7:8080"); err != nil {
		t.Fatal(err)
	}
	if owned, err := store.RoomByID(f.ctx, room.ID); err != nil || owned.Owner != "http://10.0.0.7:8080" {
		t.Fatalf("room owner = %#v, %v", owned, err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, other.ID, other.Name); err != nil {
		t.Fatalf("DeleteSpace() error = %v", err)
	}
	if exists, err := f.database.CollabSpaceExists(f.ctx, other.ID); err != nil || exists {
		t.Fatalf("a deleted Space still hosts rooms: %v, %v", exists, err)
	}
	if _, err := store.CreateRoom(f.ctx, other.ID, "artifact:late", options); !errors.Is(err, collab.ErrNoRoom) {
		t.Fatalf("a room opened in a deleted Space: %v", err)
	}
	if exists, err := f.database.CollabSpaceExists(f.ctx, f.space.ID); err != nil || !exists {
		t.Fatalf("a live Space doesn't host rooms: %v, %v", exists, err)
	}
}

func TestCollabDocumentsRoundTripAndRejectDamage(t *testing.T) {
	f := newRolesFixture(t, "collab-docs")
	store := f.database.CollabStore()
	defer store.Close()
	room, err := store.CreateRoom(f.ctx, f.space.ID, "doc", collab.Options{GC: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadDocument(f.ctx, room.ID); !errors.Is(err, collab.ErrNoDocument) {
		t.Fatalf("a fresh room has a document: %v", err)
	}
	state := []byte("yjs update bytes")
	if err := store.SaveDocument(f.ctx, room.ID, state, collabSum(state)); err != nil {
		t.Fatal(err)
	}
	doc, err := store.LoadDocument(f.ctx, room.ID)
	if err != nil || string(doc.State) != string(state) || doc.Checksum != collabSum(state) || doc.SavedAt.IsZero() {
		t.Fatalf("LoadDocument() = %#v, %v", doc, err)
	}
	next := []byte("a newer state")
	if err := store.SaveDocument(f.ctx, room.ID, next, collabSum(state)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadDocument(f.ctx, room.ID); !errors.Is(err, collab.ErrNoDocument) {
		t.Fatalf("a document whose checksum doesn't match loaded: %v", err)
	}
	if err := store.SaveDocument(f.ctx, room.ID, make([]byte, collab.MaxDocumentBytes+1), ""); !errors.Is(err, collab.ErrTooLarge) {
		t.Fatalf("an oversized document = %v", err)
	}
	if err := store.DeleteDocument(f.ctx, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadDocument(f.ctx, room.ID); !errors.Is(err, collab.ErrNoDocument) {
		t.Fatalf("a deleted document loaded: %v", err)
	}
	if reset, err := store.RoomByID(f.ctx, room.ID); err != nil || reset.Generation != room.Generation+1 {
		t.Fatalf("deleting the document didn't start a new generation: %#v, %v", reset, err)
	}

	if _, found, err := store.LoadFileState(f.ctx, room.ID); err != nil || found {
		t.Fatalf("a fresh room has file state: %v, %v", found, err)
	}
	saved := file.State{SavedFingerprint: "abc", BaseVersion: 3, Generation: "g1", Editors: []string{f.crew.ID}}
	if err := store.SaveFileState(f.ctx, room.ID, saved); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.LoadFileState(f.ctx, room.ID)
	if err != nil || !found || got.BaseVersion != 3 || got.Generation != "g1" || len(got.Editors) != 1 || got.Editors[0] != f.crew.ID {
		t.Fatalf("LoadFileState() = %#v, %v, %v", got, found, err)
	}
	if err := store.DeleteFileState(f.ctx, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.LoadFileState(f.ctx, room.ID); found {
		t.Fatal("deleted file state still loads")
	}
}

func TestCollabRoomClaimsAreExclusiveUntilReleased(t *testing.T) {
	f := newRolesFixture(t, "collab-claims")
	first, second := f.database.CollabStore(), f.database.CollabStore()
	defer second.Close()
	room, err := first.CreateRoom(f.ctx, f.space.ID, "claimed", collab.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := first.ClaimRoom(f.ctx, room.ID); err != nil || !got {
		t.Fatalf("first claim = %v, %v", got, err)
	}
	if got, err := second.ClaimRoom(f.ctx, room.ID); err != nil || got {
		t.Fatalf("a second server claimed a held room: %v, %v", got, err)
	}
	if err := first.ReleaseRoom(f.ctx, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := first.ReleaseRoom(f.ctx, room.ID); err != nil {
		t.Fatalf("releasing an unheld room = %v", err)
	}
	if got, err := second.ClaimRoom(f.ctx, room.ID); err != nil || !got {
		t.Fatalf("claim after release = %v, %v", got, err)
	}
	first.Close()
	third := f.database.CollabStore()
	defer third.Close()
	if got, err := third.ClaimRoom(f.ctx, room.ID); err != nil || got {
		t.Fatalf("a closed store's peer lost its claim: %v, %v", got, err)
	}
	second.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := third.ClaimRoom(f.ctx, room.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("closing a store never let its claims go")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestCollabFileAccessFollowsMembershipAndPermission(t *testing.T) {
	f := newRolesFixture(t, "collab-access")
	state := []byte("draft")
	key, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), collabSum(state), int64(len(state)))
	if err != nil {
		t.Fatal(err)
	}
	artifactID := "art_" + uuid.NewString()
	if _, err := f.database.CreateArtifactFromBlob(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: artifactID,
		Name: "draft.md", MIME: "text/markdown"}, key, collabSum(state), int64(len(state))); err != nil {
		t.Fatalf("CreateArtifactFromBlob() error = %v", err)
	}
	if read, write, err := f.database.CollabFileAccess(f.ctx, f.space.ID, artifactID, f.rest.ID); err != nil || !read || !write {
		t.Fatalf("a member's access = %v, %v, %v", read, write, err)
	}
	readOnly := f.everyone(t)
	permissions := []string{spaces.PermissionMessagesRead}
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, readOnly.ID, SpaceRoleInput{Permissions: &permissions}); err != nil {
		t.Fatal(err)
	}
	if read, write, err := f.database.CollabFileAccess(f.ctx, f.space.ID, artifactID, f.rest.ID); err != nil || !read || write {
		t.Fatalf("a member without artifacts.write = %v, %v, %v", read, write, err)
	}
	if read, write, err := f.database.CollabFileAccess(f.ctx, f.space.ID, artifactID, f.owner.ID); err != nil || !read || !write {
		t.Fatalf("the owner's access = %v, %v, %v", read, write, err)
	}
	if _, _, err := f.database.CollabFileAccess(f.ctx, f.space.ID, "art_"+uuid.NewString(), f.rest.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("a missing artifact = %v", err)
	}
	if member, err := f.database.CollabMember(f.ctx, f.space.ID, f.rest.ID); err != nil || member.Name != f.rest.Username {
		t.Fatalf("CollabMember() = %#v, %v", member, err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if read, write, err := f.database.CollabFileAccess(f.ctx, f.space.ID, artifactID, f.rest.ID); err == nil || read || write {
		t.Fatalf("a removed member's access = %v, %v, %v", read, write, err)
	}
	if _, err := f.database.CollabMember(f.ctx, f.space.ID, f.rest.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a removed member joined a room: %v", err)
	}
	if _, err := f.database.CollabMember(f.ctx, "space_missing", f.owner.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a room in a missing Space = %v", err)
	}
	if _, _, err := f.database.CollabFileAccess(f.ctx, "space_missing", artifactID, f.owner.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("file access in a missing Space = %v", err)
	}
}
