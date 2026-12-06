package api

import (
	"bytes"
	"database/sql"
	"net/http"
	"strings"
	"testing"
)

func TestArtifactVersionsRestoreAndContent(t *testing.T) {
	f := newArtifactFixture(t, "versions")
	made := f.create(f.owner, f.base, "plan.md", "one", nil)
	second := f.save(f.member, made.ID, "two", map[string]any{"agent_id": f.agentID, "thread_id": "thread-2"})
	if second.CurrentVersion != 2 || second.LastVersion != 2 || second.VersionCount != 2 || second.Size != int64(len(sealedText("two"))) || second.UpdatedBy != f.member.id {
		t.Fatalf("second version = %+v", second)
	}
	same := f.save(f.member, made.ID, "two", map[string]any{"version": 2})
	if same.CurrentVersion != 2 || same.VersionCount != 2 {
		t.Fatalf("retrying the current version's save = %+v", same)
	}
	stale := artifactJSON[map[string]any](t, f.call(f.member, http.MethodPost, f.base+"/"+made.ID+"/versions",
		map[string]any{"upload_id": f.upload(f.member, f.base, artifactSealed(0, "two, raced")), "version": 2}), http.StatusConflict)
	if stale["code"] != "version_conflict" || stale["last_version"] != float64(2) {
		t.Fatalf("a save racing another = %v", stale)
	}
	versions := f.versions(f.owner, made.ID)
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 || versions[0].Epoch != 0 ||
		versions[0].SHA256 != artifactSHA(artifactSealed(0, "two")) || versions[0].SavedByUserID != f.member.id || versions[0].SavedByAgentID != f.agentID ||
		versions[1].SHA256 != artifactSHA(artifactSealed(0, "one")) || versions[1].SavedByUserID != f.owner.id || versions[1].SavedByAgentID != "" {
		t.Fatalf("versions = %+v", versions)
	}

	redirect := f.call(f.member, http.MethodGet, f.base+"/"+made.ID+"/content", nil)
	if redirect.Code != http.StatusFound || !strings.Contains(redirect.Header().Get("Location"), "X-Amz-Signature") {
		t.Fatalf("content = %d %q", redirect.Code, redirect.Header().Get("Location"))
	}
	if got := f.content(f.member, made.ID, 0); got != sealedText("two") {
		t.Fatalf("current content = %q", got)
	}
	if got := f.content(f.member, made.ID, 1); got != sealedText("one") {
		t.Fatalf("version 1 = %q", got)
	}
	if code := artifactCode(t, f.call(f.member, http.MethodGet, f.base+"/"+made.ID+"/content?version=9", nil), http.StatusNotFound); code != "not_found" {
		t.Fatalf("a missing version = %q", code)
	}
	if response := f.call(f.member, http.MethodGet, f.base+"/"+made.ID+"/content?version=zero", nil); response.Code != http.StatusBadRequest {
		t.Fatalf("a bad version = %d", response.Code)
	}

	restored := artifactJSON[artifactTestArtifact](t, f.call(f.member, http.MethodPost, f.base+"/"+made.ID+"/versions/1/restore", nil), http.StatusOK)
	if restored.CurrentVersion != 1 || restored.LastVersion != 2 || restored.VersionCount != 2 || restored.Size != int64(len(sealedText("one"))) {
		t.Fatalf("restored = %+v", restored)
	}
	if got := f.content(f.owner, made.ID, 0); got != sealedText("one") {
		t.Fatalf("content after the restore = %q", got)
	}
	forward := artifactJSON[artifactTestArtifact](t, f.call(f.member, http.MethodPost, f.base+"/"+made.ID+"/versions/2/restore", nil), http.StatusOK)
	if forward.CurrentVersion != 2 || forward.VersionCount != 2 {
		t.Fatalf("restored forward = %+v", forward)
	}
	if response := f.call(f.member, http.MethodPost, f.base+"/"+made.ID+"/versions/7/restore", nil); response.Code != http.StatusNotFound {
		t.Fatalf("restoring a missing version = %d", response.Code)
	}
	artifactJSON[artifactTestArtifact](t, f.call(f.owner, http.MethodPost, f.base+"/"+made.ID+"/versions/1/restore", nil), http.StatusOK)
	third := f.save(f.owner, made.ID, "three", nil)
	if third.CurrentVersion != 3 || third.VersionCount != 3 {
		t.Fatalf("a save after a restore = %+v", third)
	}

	if code := artifactCode(t, f.call(f.owner, http.MethodDelete, f.base+"/"+made.ID+"/versions/3", nil), http.StatusConflict); code != "current_version" {
		t.Fatalf("deleting the current version = %q", code)
	}
	if response := f.call(f.member, http.MethodDelete, f.base+"/"+made.ID+"/versions/1", nil); response.Code != http.StatusForbidden {
		t.Fatalf("a member deleting a version of someone else's artifact = %d", response.Code)
	}
	if response := f.call(f.owner, http.MethodDelete, f.base+"/"+made.ID+"/versions/1", nil); response.Code != http.StatusNoContent {
		t.Fatalf("deleting version 1 = %d %s", response.Code, response.Body.String())
	}
	if versions := f.versions(f.owner, made.ID); len(versions) != 2 || versions[0].Version != 3 || versions[1].Version != 2 {
		t.Fatalf("versions after a delete = %+v", versions)
	}
	if response := f.call(f.owner, http.MethodDelete, f.base+"/"+made.ID+"/versions/1", nil); response.Code != http.StatusNotFound {
		t.Fatalf("deleting a deleted version = %d", response.Code)
	}
	fourth := f.save(f.owner, made.ID, "four", nil)
	if fourth.CurrentVersion != 4 {
		t.Fatalf("a deleted version's number is reused: %+v", fourth)
	}

	cleared := artifactJSON[artifactTestArtifact](t, f.call(f.owner, http.MethodPost, f.base+"/"+made.ID+"/versions/clear", nil), http.StatusOK)
	if cleared.CurrentVersion != 4 || cleared.VersionCount != 1 || cleared.Size != int64(len(sealedText("four"))) {
		t.Fatalf("cleared = %+v", cleared)
	}
	if versions := f.versions(f.member, made.ID); len(versions) != 1 || versions[0].Version != 4 {
		t.Fatalf("versions after clearing = %+v", versions)
	}
	if got := f.content(f.member, made.ID, 0); got != sealedText("four") {
		t.Fatalf("content after clearing = %q", got)
	}

	described := artifactSealedMeta(0, "final plan.md")
	renamed := artifactJSON[artifactTestArtifact](t, f.call(f.member, http.MethodPatch, f.base+"/"+made.ID, map[string]any{"meta": described}), http.StatusOK)
	if !bytes.Equal(renamed.Meta, described) || renamed.CurrentVersion != 4 || renamed.VersionCount != 1 || renamed.UpdatedBy != f.member.id {
		t.Fatalf("renamed = %+v", renamed)
	}
	for _, bad := range []map[string]any{{"meta": []byte("final plan.md")}, {"name": "final plan.md"}, {}} {
		if response := f.call(f.member, http.MethodPatch, f.base+"/"+made.ID, bad); response.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %v = %d", bad, response.Code)
		}
	}
	if code := artifactCode(t, f.call(f.member, http.MethodPatch, f.base+"/"+made.ID, map[string]any{"meta": artifactSealedMeta(2, "later.md")}), http.StatusConflict); code != "key_rotation_needed" {
		t.Fatalf("a descriptor under a future epoch = %q", code)
	}
	if got := f.read(f.owner, made.ID); !bytes.Equal(got.Meta, described) {
		t.Fatalf("a refused descriptor changed the artifact: %+v", got)
	}
}

func TestArtifactDelete(t *testing.T) {
	f := newArtifactFixture(t, "delete")
	owners := f.create(f.owner, f.base, "owners.md", "the owner's", nil)
	f.save(f.owner, owners.ID, "the owner's, again", nil)
	members := f.create(f.member, f.base, "members.md", "the member's", nil)

	if response := f.call(f.member, http.MethodDelete, f.base+"/"+owners.ID, nil); response.Code != http.StatusForbidden {
		t.Fatalf("a member deleting someone else's artifact = %d", response.Code)
	}
	if response := f.call(f.member, http.MethodPost, f.base+"/"+owners.ID+"/versions/clear", nil); response.Code != http.StatusForbidden {
		t.Fatalf("a member clearing someone else's versions = %d", response.Code)
	}
	if response := f.call(f.member, http.MethodDelete, f.base+"/"+members.ID, nil); response.Code != http.StatusNoContent {
		t.Fatalf("deleting one's own artifact = %d %s", response.Code, response.Body.String())
	}
	if response := f.call(f.owner, http.MethodDelete, f.base+"/"+owners.ID, nil); response.Code != http.StatusNoContent {
		t.Fatalf("the owner deleting = %d %s", response.Code, response.Body.String())
	}
	for _, id := range []string{owners.ID, members.ID} {
		if code := artifactCode(t, f.call(f.owner, http.MethodGet, f.base+"/"+id, nil), http.StatusNotFound); code != "not_found" {
			t.Fatalf("GET a deleted artifact = %q", code)
		}
		if response := f.call(f.owner, http.MethodGet, f.base+"/"+id+"/versions", nil); response.Code != http.StatusNotFound {
			t.Fatalf("versions of a deleted artifact = %d", response.Code)
		}
		if response := f.call(f.owner, http.MethodDelete, f.base+"/"+id, nil); response.Code != http.StatusNotFound {
			t.Fatalf("deleting it again = %d", response.Code)
		}
	}
	var left int
	if err := f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(f.ctx, `SELECT count(*) FROM space_artifact_versions WHERE artifact_id = ANY($1)`,
			"{"+owners.ID+","+members.ID+"}").Scan(&left)
	}); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("versions left after the deletes = %d", left)
	}
}
