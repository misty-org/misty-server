package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactStorageLimit(t *testing.T) {
	f := newArtifactFixture(t, "storage")
	made := f.create(f.owner, f.base, "draft.md", "first draft", nil)
	f.save(f.owner, made.ID, "second draft", nil)
	one := int64(1)
	if err := f.database.SetAccountLimits(f.ctx, f.owner.id, db.AccountLimits{StorageBytes: &one}); err != nil {
		t.Fatal(err)
	}
	fresh := []byte("a third draft that does not fit")
	over := artifactJSON[map[string]any](t, f.call(f.owner, http.MethodPost, f.base+"/uploads",
		map[string]any{"sha256": artifactSHA(fresh), "size": len(fresh)}), http.StatusRequestEntityTooLarge)
	if over["error"] != "storage_limit" {
		t.Fatalf("an upload over the limit = %v", over)
	}
	again := f.upload(f.owner, f.base, []byte("first draft"))
	kept := artifactJSON[map[string]any](t, f.call(f.owner, http.MethodPost, f.base+"/"+made.ID+"/versions",
		map[string]any{"upload_id": again, "version": 3}), http.StatusRequestEntityTooLarge)
	if kept["error"] != "storage_limit" {
		t.Fatalf("a version over the limit = %v", kept)
	}
	if versions := f.versions(f.owner, made.ID); len(versions) != 2 {
		t.Fatalf("versions after a refused save = %+v", versions)
	}
	if err := f.database.SetAccountLimits(f.ctx, f.owner.id, db.AccountLimits{}); err != nil {
		t.Fatal(err)
	}
	if third := f.save(f.owner, made.ID, "first draft", nil); third.CurrentVersion != 3 {
		t.Fatalf("a save once the limit is gone = %+v", third)
	}
}

func TestArtifactRoutesNeedADeviceAndMembership(t *testing.T) {
	f := newArtifactFixture(t, "access")
	made := f.create(f.owner, f.base, "notes.md", "notes", nil)
	item := f.base + "/" + made.ID
	noDevice := newArtifactTestPerson(t, f.database, f.owner.id, "")
	for _, write := range []struct {
		method, target string
		body           any
	}{
		{http.MethodPost, f.base + "/uploads", map[string]any{"sha256": artifactSHA([]byte("x")), "size": 1}},
		{http.MethodPost, f.base, map[string]any{"id": "art_" + uuid.NewString(), "name": "x.md", "upload_id": "upload_x", "project_id": f.projectID}},
		{http.MethodPatch, item, map[string]any{"name": "renamed.md"}},
		{http.MethodPost, item + "/versions", map[string]any{"upload_id": "upload_x", "version": 2}},
		{http.MethodPost, item + "/versions/1/restore", nil},
		{http.MethodDelete, item + "/versions/1", nil},
		{http.MethodPost, item + "/versions/clear", nil},
		{http.MethodDelete, item, nil},
	} {
		if code := artifactCode(t, f.call(noDevice, write.method, write.target, write.body), http.StatusForbidden); code != "device_required" {
			t.Fatalf("%s %s without a device = %q", write.method, write.target, code)
		}
		claimed := noDevice
		claimed.device = f.owner.device
		if code := artifactCode(t, f.call(claimed, write.method, write.target, write.body), http.StatusForbidden); code != "device_required" {
			t.Fatalf("%s %s naming a device its session lacks = %q", write.method, write.target, code)
		}
	}
	badDevice := f.owner
	badDevice.device = "laptop"
	if code := artifactCode(t, f.call(badDevice, http.MethodPatch, item, map[string]any{"name": "renamed.md"}), http.StatusForbidden); code != "device_mismatch" {
		t.Fatalf("a malformed device = %q", code)
	}
	for _, read := range []string{f.base, item, item + "/versions", item + "/content"} {
		if response := f.call(noDevice, http.MethodGet, read, nil); response.Code == http.StatusBadRequest {
			t.Fatalf("GET %s needs no device, got %d", read, response.Code)
		}
	}

	for _, read := range []string{f.base, item, item + "/versions", item + "/content"} {
		if response := f.call(f.outsider, http.MethodGet, read, nil); response.Code != http.StatusForbidden {
			t.Fatalf("an outsider GET %s = %d", read, response.Code)
		}
	}
	if response := f.call(f.outsider, http.MethodPost, f.base+"/uploads", map[string]any{"sha256": artifactSHA([]byte("x")), "size": 1}); response.Code != http.StatusForbidden {
		t.Fatalf("an outsider uploading = %d", response.Code)
	}
	if response := f.call(f.outsider, http.MethodDelete, item, nil); response.Code != http.StatusForbidden {
		t.Fatalf("an outsider deleting = %d", response.Code)
	}
	elsewhere := f.otherBase + "/" + made.ID
	for _, read := range []string{elsewhere, elsewhere + "/versions", elsewhere + "/content"} {
		if code := artifactCode(t, f.call(f.outsider, http.MethodGet, read, nil), http.StatusNotFound); code != "not_found" {
			t.Fatalf("an artifact through another Space (%s) = %q", read, code)
		}
	}
	if response := f.call(f.outsider, http.MethodPost, elsewhere+"/versions/1/restore", nil); response.Code != http.StatusNotFound {
		t.Fatalf("restoring through another Space = %d", response.Code)
	}
	if code := artifactCode(t, f.call(f.owner, http.MethodGet, f.base+"/art_"+uuid.NewString(), nil), http.StatusNotFound); code != "not_found" {
		t.Fatalf("an unknown artifact = %q", code)
	}
}

func TestMessagesCarryArtifacts(t *testing.T) {
	f := newArtifactFixture(t, "messages")
	first := f.create(f.owner, f.base, "chart.md", "chart", nil)
	f.save(f.owner, first.ID, "chart, revised", nil)
	second := f.create(f.member, f.base, "notes.md", "notes", nil)
	elsewhere := f.create(f.outsider, f.otherBase, "theirs.md", "theirs", nil)
	messages := "/spaces/" + f.spaceID + "/messages"
	text := []map[string]any{{"type": "text", "text": "Here they are"}}

	sent := artifactJSON[struct {
		Message map[string]json.RawMessage `json:"message"`
	}](t, f.call(f.member, http.MethodPost, messages, map[string]any{"content": text, "artifact_ids": []string{second.ID, first.ID}}), http.StatusCreated).Message
	var carried []struct {
		ID             string `json:"id"`
		ProjectID      string `json:"project_id"`
		Name           string `json:"name"`
		Size           int64  `json:"size"`
		CurrentVersion int64  `json:"current_version"`
	}
	if err := json.Unmarshal(sent["artifacts"], &carried); err != nil {
		t.Fatalf("artifacts = %s: %v", sent["artifacts"], err)
	}
	if len(carried) != 2 || carried[0].ID != second.ID || carried[0].Name != "notes.md" || carried[0].ProjectID != f.projectID ||
		carried[0].Size != int64(len("notes")) || carried[0].CurrentVersion != 1 ||
		carried[1].ID != first.ID || carried[1].Size != int64(len("chart, revised")) || carried[1].CurrentVersion != 2 {
		t.Fatalf("carried = %+v", carried)
	}
	for _, gone := range []string{"file_node_ids", "artifact_ids"} {
		if _, sent := sent[gone]; sent {
			t.Fatalf("a message still carries %s: %v", gone, sent)
		}
	}

	for _, bad := range [][]string{{elsewhere.ID}, {"art_" + uuid.NewString()}, {"not-an-artifact"}} {
		if response := f.call(f.member, http.MethodPost, messages, map[string]any{"content": text, "artifact_ids": bad}); response.Code != http.StatusBadRequest {
			t.Fatalf("a message with %v = %d %s", bad, response.Code, response.Body.String())
		}
	}
	if response := f.call(f.member, http.MethodPost, messages, map[string]any{"content": text, "file_node_ids": []string{first.ID}}); response.Code != http.StatusBadRequest {
		t.Fatalf("a message with file_node_ids = %d", response.Code)
	}
}
