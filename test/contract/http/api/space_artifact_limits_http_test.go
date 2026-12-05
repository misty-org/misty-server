package api

import (
	"encoding/json"
	"net/http"
	"strings"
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
		map[string]any{"upload_id": again}), http.StatusRequestEntityTooLarge)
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
	noDevice := f.owner
	noDevice.device = ""
	for _, write := range []struct {
		method, target string
		body           any
	}{
		{http.MethodPost, f.base + "/uploads", map[string]any{"sha256": artifactSHA([]byte("x")), "size": 1}},
		{http.MethodPost, f.base, map[string]any{"id": "art_" + uuid.NewString(), "name": "x.md", "mime": "text/markdown", "upload_id": "upload_x"}},
		{http.MethodPatch, item, map[string]any{"name": "renamed.md"}},
		{http.MethodPost, item + "/versions", map[string]any{"upload_id": "upload_x"}},
		{http.MethodPost, item + "/versions/1/restore", nil},
		{http.MethodDelete, item + "/versions/1", nil},
		{http.MethodPost, item + "/versions/clear", nil},
		{http.MethodDelete, item, nil},
		{http.MethodPut, "/spaces/" + f.spaceID + "/agents/" + f.agentID + "/memory/MEMORY.md", map[string]any{"content": "x"}},
		{http.MethodDelete, "/spaces/" + f.spaceID + "/agents/" + f.agentID + "/memory/MEMORY.md", nil},
	} {
		if code := artifactCode(t, f.call(noDevice, write.method, write.target, write.body), http.StatusBadRequest); code != "device_required" {
			t.Fatalf("%s %s without a device = %q", write.method, write.target, code)
		}
	}
	badDevice := f.owner
	badDevice.device = "laptop"
	if code := artifactCode(t, f.call(badDevice, http.MethodPatch, item, map[string]any{"name": "renamed.md"}), http.StatusBadRequest); code != "device_required" {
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

func TestAgentMemoryRoutes(t *testing.T) {
	f := newArtifactFixture(t, "memory")
	memory := "/spaces/" + f.spaceID + "/agents/" + f.agentID + "/memory"
	type memoryFile struct {
		Name      string `json:"name"`
		Content   string `json:"content"`
		UpdatedAt string `json:"updated_at"`
		UpdatedBy string `json:"updated_by"`
	}
	list := func(from artifactTestPerson) []memoryFile {
		t.Helper()
		return artifactJSON[struct {
			Files []memoryFile `json:"files"`
		}](t, f.call(from, http.MethodGet, memory, nil), http.StatusOK).Files
	}
	if files := list(f.member); len(files) != 0 {
		t.Fatalf("a new agent's memory = %+v", files)
	}
	topic := artifactJSON[memoryFile](t, f.call(f.owner, http.MethodPut, memory+"/pricing-2027.md", map[string]any{"content": "# Pricing\n"}), http.StatusOK)
	if topic.Name != "pricing-2027.md" || topic.Content != "# Pricing\n" || topic.UpdatedBy != f.owner.id || topic.UpdatedAt == "" {
		t.Fatalf("PUT a topic = %+v", topic)
	}
	artifactJSON[memoryFile](t, f.call(f.owner, http.MethodPut, memory+"/MEMORY.md", map[string]any{"content": "- [Pricing](pricing-2027.md)\n"}), http.StatusOK)
	overwritten := artifactJSON[memoryFile](t, f.call(f.member, http.MethodPut, memory+"/pricing-2027.md", map[string]any{"content": "# Pricing, revised\n"}), http.StatusOK)
	if overwritten.UpdatedBy != f.member.id || overwritten.Content != "# Pricing, revised\n" {
		t.Fatalf("the last write = %+v", overwritten)
	}
	files := list(f.owner)
	written := map[string]string{}
	for _, file := range files {
		if file.Name == "pricing-2027.md" {
			written[file.UpdatedBy] = file.Content
		}
	}
	if len(files) != 3 || files[0].Name != "MEMORY.md" || written[f.owner.id] != "# Pricing\n" ||
		written[f.member.id] != "# Pricing, revised\n" {
		t.Fatalf("memory = %+v", files)
	}
	empty := artifactJSON[memoryFile](t, f.call(f.member, http.MethodPut, memory+"/empty.md", map[string]any{"content": ""}), http.StatusOK)
	if empty.Content != "" {
		t.Fatalf("an empty topic = %+v", empty)
	}

	for _, name := range []string{"Notes.md", "notes.txt", "-notes.md", "notes_2.md", "MEMORY.MD", strings.Repeat("a", 64) + ".md", "notes"} {
		if code := artifactCode(t, f.call(f.owner, http.MethodPut, memory+"/"+name, map[string]any{"content": "x"}), http.StatusBadRequest); code != "invalid_request" {
			t.Fatalf("PUT %q = %q", name, code)
		}
	}
	if response := f.call(f.owner, http.MethodPut, memory+"/"+strings.Repeat("a", 63)+".md", map[string]any{"content": "x"}); response.Code != http.StatusOK {
		t.Fatalf("PUT the longest name = %d %s", response.Code, response.Body.String())
	}
	if response := f.call(f.owner, http.MethodPut, memory+"/big.md", map[string]any{"content": strings.Repeat("x", db.MaxAgentMemoryBytes+1)}); response.Code != http.StatusBadRequest {
		t.Fatalf("PUT over 256 KiB = %d", response.Code)
	}
	if response := f.call(f.owner, http.MethodPut, memory+"/full.md", map[string]any{"content": strings.Repeat("x", db.MaxAgentMemoryBytes)}); response.Code != http.StatusOK {
		t.Fatalf("PUT exactly 256 KiB = %d %s", response.Code, response.Body.String())
	}
	if response := f.call(f.owner, http.MethodPut, memory+"/missing.md", map[string]any{}); response.Code != http.StatusBadRequest {
		t.Fatalf("PUT without content = %d", response.Code)
	}
	if response := f.call(f.owner, http.MethodDelete, memory+"/Notes.md", nil); response.Code != http.StatusBadRequest {
		t.Fatalf("DELETE a bad name = %d", response.Code)
	}

	if response := f.call(f.member, http.MethodDelete, memory+"/pricing-2027.md", nil); response.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", response.Code, response.Body.String())
	}
	for _, file := range list(f.member) {
		if file.Name == "pricing-2027.md" && file.UpdatedBy == f.member.id {
			t.Fatalf("a deleted topic is still listed: %+v", file)
		}
	}
	if response := f.call(f.member, http.MethodDelete, memory+"/pricing-2027.md", nil); response.Code != http.StatusNoContent {
		t.Fatalf("DELETE a topic that is gone = %d", response.Code)
	}

	if response := f.call(f.outsider, http.MethodGet, memory, nil); response.Code != http.StatusForbidden {
		t.Fatalf("an outsider reading memory = %d", response.Code)
	}
	if response := f.call(f.outsider, http.MethodPut, memory+"/MEMORY.md", map[string]any{"content": "x"}); response.Code != http.StatusForbidden {
		t.Fatalf("an outsider writing memory = %d", response.Code)
	}
	unknown := "/spaces/" + f.spaceID + "/agents/nobody-here/memory"
	if code := artifactCode(t, f.call(f.owner, http.MethodGet, unknown, nil), http.StatusNotFound); code != "not_found" {
		t.Fatalf("an unknown agent's memory = %q", code)
	}
	if code := artifactCode(t, f.call(f.owner, http.MethodPut, unknown+"/MEMORY.md", map[string]any{"content": "x"}), http.StatusNotFound); code != "not_found" {
		t.Fatalf("writing an unknown agent's memory = %q", code)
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
		Name           string `json:"name"`
		MIME           string `json:"mime"`
		Size           int64  `json:"size"`
		CurrentVersion int64  `json:"current_version"`
	}
	if err := json.Unmarshal(sent["artifacts"], &carried); err != nil {
		t.Fatalf("artifacts = %s: %v", sent["artifacts"], err)
	}
	if len(carried) != 2 || carried[0].ID != second.ID || carried[0].Name != "notes.md" || carried[0].MIME != "text/markdown" ||
		carried[0].Size != 5 || carried[0].CurrentVersion != 1 ||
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
