package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactSavesKeepEveryVersionAndRestoreAny(t *testing.T) {
	f := newArtifactsFixture(t, "versions")
	cursor := f.lastEventID(t, f.crew.ID)
	made := f.create(t, f.crew.ID, "plan.md", "first draft")
	if made.CurrentVersion != 1 || made.VersionCount != 1 || made.Size != int64(len("first draft")) || made.CreatedBy != f.crew.ID {
		t.Fatalf("created = %+v", made)
	}
	second := f.save(t, f.owner.ID, made.ID, "second draft")
	if second.CurrentVersion != 2 || second.VersionCount != 2 || second.UpdatedBy != f.owner.ID || second.CreatedBy != f.crew.ID || second.Revision <= made.Revision {
		t.Fatalf("second save = %+v", second)
	}
	same := f.saveAt(t, f.owner.ID, made.ID, "second draft", 2)
	if same.CurrentVersion != 2 || same.VersionCount != 2 || same.Revision != second.Revision {
		t.Fatalf("saving unchanged content made a version: %+v", same)
	}
	versions := f.versions(t, made.ID)
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 || versions[1].SHA256 != artifactDigest("first draft") || versions[0].SavedByUserID != f.owner.ID {
		t.Fatalf("versions = %+v", versions)
	}
	if _, old, err := f.database.ArtifactContent(f.ctx, f.rest.ID, f.space.ID, made.ID, 1); err != nil || old.SHA256 != artifactDigest("first draft") {
		t.Fatalf("ArtifactContent(v1) = %+v, %v", old, err)
	}
	if _, _, err := f.database.ArtifactContent(f.ctx, f.rest.ID, f.space.ID, made.ID, 9); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("a missing version = %v", err)
	}

	restored, err := f.database.RestoreArtifactVersion(f.ctx, f.rest.ID, f.space.ID, made.ID, 1)
	if err != nil || restored.CurrentVersion != 1 || restored.VersionCount != 2 || restored.SHA256 != artifactDigest("first draft") || restored.UpdatedBy != f.rest.ID {
		t.Fatalf("RestoreArtifactVersion(1) = %+v, %v", restored, err)
	}
	if again, err := f.database.RestoreArtifactVersion(f.ctx, f.rest.ID, f.space.ID, made.ID, 1); err != nil || again.Revision != restored.Revision {
		t.Fatalf("restoring the current version changed it: %+v, %v", again, err)
	}
	if _, err := f.database.RestoreArtifactVersion(f.ctx, f.rest.ID, f.space.ID, made.ID, 7); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("restoring a missing version = %v", err)
	}
	current, content, err := f.database.ArtifactContent(f.ctx, f.crew.ID, f.space.ID, made.ID, 0)
	if err != nil || current.CurrentVersion != 1 || content.Version != 1 {
		t.Fatalf("current content after restore = %+v %+v %v", current, content, err)
	}
	third := f.save(t, f.crew.ID, made.ID, "third draft")
	if third.CurrentVersion != 3 || third.LastVersion != 3 || third.VersionCount != 3 {
		t.Fatalf("a save after a restore = %+v", third)
	}

	changed := f.artifactEvents(t, f.rest.ID, cursor)
	if len(changed) != 4 {
		t.Fatalf("artifact events = %d, want create, save, restore and save", len(changed))
	}
	for _, event := range changed {
		if event.EntityID != made.ID || event.EventType != "artifact.changed" {
			t.Fatalf("event = %+v", event)
		}
	}
}

// Whoever has a file open takes in what an agent saved, so everyone hears which saves were an agent's.
func TestAnAgentsSaveSaysSo(t *testing.T) {
	f := newArtifactsFixture(t, "by-agent")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_saves")
	f.botJob(t, f.crew, "bot_saves", "job_saves", nil)
	job := f.botRun(t, f.crew, "bot_saves", "job_saves", nil)
	chat, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_saves", Kind: "agent", SessionID: "chat_saves", DeviceID: memoryDevice, Given: permit.Open()})
	if err != nil {
		t.Fatal(err)
	}
	cursor := f.lastEventID(t, f.crew.ID)
	made := f.create(t, f.crew.ID, "plan.md", "one")
	f.save(t, f.crew.ID, made.ID, "two")
	for _, by := range []struct {
		run     *OwnerRun
		content string
	}{{chat.Run, "three"}, {job, "four"}} {
		agent := f
		agent.ctx = f.inside(by.run)
		agent.save(t, f.crew.ID, made.ID, by.content)
	}
	f.save(t, f.crew.ID, made.ID, "five")

	// Another member hears the same as the one whose agent it was.
	for _, listener := range []*User{f.crew, f.rest} {
		said := []any{}
		for _, event := range f.artifactEvents(t, listener.ID, cursor) {
			var payload map[string]any
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if saved, _ := payload["artifact"].(map[string]any); saved["id"] != made.ID {
				t.Fatalf("an event of %v, want %s", saved["id"], made.ID)
			}
			said = append(said, payload["by_agent"])
		}
		if !slices.Equal(said, []any{nil, nil, true, true, nil}) {
			t.Fatalf("whose saves they were = %v", said)
		}
	}
}

func TestArtifactHistoryCanBeTrimmedButNeverTheCurrentVersion(t *testing.T) {
	f := newArtifactsFixture(t, "history")
	made := f.create(t, f.crew.ID, "report.md", "one")
	f.save(t, f.crew.ID, made.ID, "two")
	f.save(t, f.crew.ID, made.ID, "three")
	before := f.usage(t).SpaceUsedBytes

	if _, err := f.database.DeleteArtifactVersion(f.ctx, f.crew.ID, f.space.ID, made.ID, 3); !errors.Is(err, ErrArtifactCurrentVersion) {
		t.Fatalf("deleting the current version = %v", err)
	}
	if _, err := f.database.DeleteArtifactVersion(f.ctx, f.crew.ID, f.space.ID, made.ID, 8); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("deleting a missing version = %v", err)
	}
	retire, err := f.database.DeleteArtifactVersion(f.ctx, f.crew.ID, f.space.ID, made.ID, 2)
	if err != nil || len(retire) != 1 {
		t.Fatalf("DeleteArtifactVersion(2) = %v, %v", retire, err)
	}
	if after := f.usage(t).SpaceUsedBytes; after != before-int64(len("two")) {
		t.Fatalf("storage after dropping a version = %d, want %d", after, before-int64(len("two")))
	}
	if got := f.versions(t, made.ID); len(got) != 2 || got[0].Version != 3 || got[1].Version != 1 {
		t.Fatalf("versions after dropping 2 = %+v", got)
	}

	cleared, err := f.database.ClearArtifactVersions(f.ctx, f.crew.ID, f.space.ID, made.ID)
	if err != nil || cleared.Artifact.VersionCount != 1 || cleared.Artifact.CurrentVersion != 3 || len(cleared.RetireKeys) != 1 {
		t.Fatalf("ClearArtifactVersions() = %+v, %v", cleared, err)
	}
	if got := f.versions(t, made.ID); len(got) != 1 || got[0].SHA256 != artifactDigest("three") {
		t.Fatalf("versions after clearing = %+v", got)
	}
	if again, err := f.database.ClearArtifactVersions(f.ctx, f.crew.ID, f.space.ID, made.ID); err != nil || len(again.RetireKeys) != 0 {
		t.Fatalf("clearing a single version = %+v, %v", again, err)
	}
	if f.usage(t).SpaceUsedBytes != before-int64(len("two")+len("one")) {
		t.Fatalf("storage after clearing = %d", f.usage(t).SpaceUsedBytes)
	}
	if next := f.save(t, f.crew.ID, made.ID, "four"); next.CurrentVersion != 4 {
		t.Fatalf("version numbers are reused after clearing: %+v", next)
	}
}

func TestOnlyTheMakerOrAManagerRemovesAnArtifact(t *testing.T) {
	f := newArtifactsFixture(t, "remove")
	ownerMade := f.create(t, f.owner.ID, "owner.md", "owner's")
	f.save(t, f.owner.ID, ownerMade.ID, "owner's again")
	crewMade := f.create(t, f.crew.ID, "crew.md", "crew's")
	cursor := f.lastEventID(t, f.rest.ID)

	if _, err := f.database.DeleteArtifact(f.ctx, f.rest.ID, f.space.ID, ownerMade.ID); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a member deleted someone else's artifact: %v", err)
	}
	if _, err := f.database.DeleteArtifactVersion(f.ctx, f.rest.ID, f.space.ID, ownerMade.ID, 1); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a member trimmed someone else's history: %v", err)
	}
	if _, err := f.database.ClearArtifactVersions(f.ctx, f.rest.ID, f.space.ID, ownerMade.ID); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a member cleared someone else's history: %v", err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.stranger.ID, f.space.ID, crewMade.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger deleted an artifact: %v", err)
	}
	retire, err := f.database.DeleteArtifact(f.ctx, f.owner.ID, f.space.ID, crewMade.ID)
	if err != nil || len(retire) != 1 {
		t.Fatalf("the owner deleting a member's artifact = %v, %v", retire, err)
	}
	if _, err := f.database.Artifact(f.ctx, f.crew.ID, f.space.ID, crewMade.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("a deleted artifact is still there: %v", err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.crew.ID, f.space.ID, crewMade.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("deleting twice = %v", err)
	}
	mine := f.create(t, f.rest.ID, "mine.md", "mine")
	if _, err := f.database.DeleteArtifact(f.ctx, f.rest.ID, f.space.ID, mine.ID); err != nil {
		t.Fatalf("a member deleting their own artifact = %v", err)
	}
	deleted := []string{}
	for _, event := range f.artifactEvents(t, f.rest.ID, cursor) {
		if event.EventType == "artifact.deleted" {
			deleted = append(deleted, event.EntityID)
		}
	}
	if !slices.Contains(deleted, crewMade.ID) || !slices.Contains(deleted, mine.ID) || len(deleted) != 2 {
		t.Fatalf("deleted events = %v", deleted)
	}
}

func TestStrangersNeitherSeeNorWriteArtifacts(t *testing.T) {
	f := newArtifactsFixture(t, "strangers")
	made := f.create(t, f.crew.ID, "secret.md", "inside")
	if _, err := f.database.Artifacts(f.ctx, f.stranger.ID, f.space.ID, ArtifactFilter{}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger listed artifacts: %v", err)
	}
	if _, err := f.database.Artifact(f.ctx, f.stranger.ID, f.space.ID, made.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read an artifact: %v", err)
	}
	if _, err := f.database.ArtifactVersions(f.ctx, f.stranger.ID, f.space.ID, made.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read versions: %v", err)
	}
	if _, _, err := f.database.ArtifactContent(f.ctx, f.stranger.ID, f.space.ID, made.ID, 1); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read content: %v", err)
	}
	if _, err := f.database.StartArtifactUpload(f.ctx, f.stranger.ID, f.space.ID, artifactDigest("x"), 1, made.CreatedAt.AddDate(1, 0, 0)); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger started an upload: %v", err)
	}
	mine := "mine.md"
	if _, err := f.database.UpdateArtifact(f.ctx, f.stranger.ID, f.space.ID, made.ID, ArtifactPatch{Name: &mine}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger renamed an artifact: %v", err)
	}
	if _, err := f.database.RestoreArtifactVersion(f.ctx, f.stranger.ID, f.space.ID, made.ID, 1); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger restored a version: %v", err)
	}
	if _, err := f.database.Artifact(f.ctx, f.crew.ID, f.space.ID, "art_not-an-id"); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("a malformed id = %v", err)
	}
	other := createTestSpace(t, f.database, f.ctx, f.stranger.ID, "Other")
	if _, err := f.database.Artifact(f.ctx, f.stranger.ID, other.ID, made.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("an artifact read through another Space = %v", err)
	}
}
