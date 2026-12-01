package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

type artifactTestArtifact struct {
	ID             string `json:"id"`
	SpaceID        string `json:"space_id"`
	Name           string `json:"name"`
	MIME           string `json:"mime"`
	Size           int64  `json:"size"`
	CurrentVersion int64  `json:"current_version"`
	VersionCount   int64  `json:"version_count"`
	AgentID        string `json:"agent_id"`
	ThreadID       string `json:"thread_id"`
	ProjectID      string `json:"project_id"`
	Path           string `json:"path"`
	CreatedBy      string `json:"created_by"`
	UpdatedBy      string `json:"updated_by"`
}

type artifactTestVersion struct {
	Version        int64  `json:"version"`
	Size           int64  `json:"size"`
	SHA256         string `json:"sha256"`
	SavedByUserID  string `json:"saved_by_user_id"`
	SavedByAgentID string `json:"saved_by_agent_id"`
}

type artifactTestPerson struct {
	id, token, device string
}

type artifactFixture struct {
	t                        *testing.T
	ctx                      context.Context
	database                 *db.Database
	store                    *MemoryLibraryObjectStore
	artifacts                *SpaceArtifactService
	router                   *chi.Mux
	spaceID, otherSpaceID    string
	owner, member, outsider  artifactTestPerson
	base, otherBase, agentID string
}

type artifactPresigner struct{}

func (artifactPresigner) PresignPut(_ context.Context, key string, metadata LibraryObjectMetadata, ttl time.Duration) (PresignedTransfer, error) {
	return PresignedTransfer{
		URL:       "https://account.r2.cloudflarestorage.com/misty/" + key + "?X-Amz-Signature=abc",
		Method:    http.MethodPut,
		Headers:   map[string]string{"Content-Type": metadata.MIMEType},
		ExpiresAt: time.Now().Add(ttl).UTC(),
	}, nil
}

func (artifactPresigner) PresignGet(_ context.Context, key, filename string, ttl time.Duration) (PresignedDownload, error) {
	return PresignedDownload{
		URL:       "https://account.r2.cloudflarestorage.com/misty/" + key + "?X-Amz-Signature=def",
		ExpiresAt: time.Now().Add(ttl).UTC(),
		Filename:  filename,
	}, nil
}

func newArtifactTestRouter(artifacts *SpaceArtifactService, spaces *SpacesService) *chi.Mux {
	router := chi.NewRouter()
	base := "/spaces/{spaceID}/artifacts"
	artifact := base + "/{artifactID}"
	router.MethodFunc(http.MethodGet, base, artifacts.ListArtifacts())
	router.MethodFunc(http.MethodPost, base, artifacts.CreateArtifact())
	router.MethodFunc(http.MethodPost, base+"/uploads", artifacts.StartArtifactUpload())
	router.MethodFunc(http.MethodPost, base+"/uploads/{uploadID}/complete", artifacts.CompleteArtifactUpload())
	router.MethodFunc(http.MethodGet, artifact, artifacts.GetArtifact())
	router.MethodFunc(http.MethodPatch, artifact, artifacts.RenameArtifact())
	router.MethodFunc(http.MethodDelete, artifact, artifacts.DeleteArtifact())
	router.MethodFunc(http.MethodGet, artifact+"/content", artifacts.ArtifactContent())
	router.MethodFunc(http.MethodGet, artifact+"/versions", artifacts.ArtifactVersions())
	router.MethodFunc(http.MethodPost, artifact+"/versions", artifacts.AddArtifactVersion())
	router.MethodFunc(http.MethodPost, artifact+"/versions/clear", artifacts.ClearArtifactVersions())
	router.MethodFunc(http.MethodPost, artifact+"/versions/{version}/restore", artifacts.RestoreArtifactVersion())
	router.MethodFunc(http.MethodDelete, artifact+"/versions/{version}", artifacts.DeleteArtifactVersion())
	memory := "/spaces/{spaceID}/agents/{agentID}/memory"
	router.MethodFunc(http.MethodGet, memory, artifacts.AgentMemory())
	router.MethodFunc(http.MethodPut, memory+"/{name}", artifacts.PutAgentMemory())
	router.MethodFunc(http.MethodDelete, memory+"/{name}", artifacts.DeleteAgentMemory())
	router.MethodFunc(http.MethodGet, "/spaces/{spaceID}/messages", spaces.Messages())
	router.MethodFunc(http.MethodPost, "/spaces/{spaceID}/messages", spaces.Messages())
	return router
}

func newArtifactFixture(t *testing.T, label string) *artifactFixture {
	t.Helper()
	f := &artifactFixture{t: t, ctx: context.Background(), database: openPresenceTestDatabase(t), store: NewMemoryLibraryObjectStore()}
	artifacts, err := NewSpaceArtifactService(f.database, f.store)
	if err != nil {
		t.Fatal(err)
	}
	artifacts.Presigner = artifactPresigner{}
	spaces, err := NewSpacesService(f.database, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	f.artifacts, f.router = artifacts, newArtifactTestRouter(artifacts, spaces)
	person := func(name string) artifactTestPerson {
		created, err := f.database.CreateUser(uniqueTestEmail(name), "password123")
		if err != nil {
			t.Fatal(err)
		}
		return artifactTestPerson{id: created.ID, token: newConversationTestBearerToken(t, f.database, created.ID), device: "dev_" + uuid.NewString()}
	}
	f.owner, f.member, f.outsider = person("own"), person("mem"), person("out")
	space, err := f.database.TestingCreateSpace(f.ctx, f.owner.id, "Artifacts "+label)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.database.TestingCreateSpace(f.ctx, f.outsider.id, "Elsewhere "+label)
	if err != nil {
		t.Fatal(err)
	}
	f.spaceID, f.otherSpaceID = space.ID, other.ID
	f.base, f.otherBase = "/spaces/"+space.ID+"/artifacts", "/spaces/"+other.ID+"/artifacts"
	var memberEmail string
	if err := f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(f.ctx, `SELECT email FROM users WHERE id=$1`, f.member.id).Scan(&memberEmail)
	}); err != nil {
		t.Fatal(err)
	}
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.id, space.ID, memberEmail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, f.member.id, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	f.agentID = "researcher-" + uuid.NewString()[:8]
	if _, err := f.database.PutSpaceAgent(f.ctx, f.owner.id, space.ID, f.agentID, db.SpaceAgentDefinition{
		Name: "Researcher", Instructions: "Check the sources.", EngineID: "claude",
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *artifactFixture) call(from artifactTestPerson, method, target string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			f.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if from.device != "" {
		req.Header.Set(DeviceHeader, from.device)
	}
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: from.token})
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func artifactJSON[T any](t *testing.T, response *httptest.ResponseRecorder, want int) T {
	t.Helper()
	var out T
	if response.Code != want {
		t.Fatalf("status = %d, want %d: %s", response.Code, want, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return out
}

func artifactCode(t *testing.T, response *httptest.ResponseRecorder, want int) string {
	t.Helper()
	code, _ := artifactJSON[map[string]any](t, response, want)["code"].(string)
	return code
}

func artifactSHA(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (f *artifactFixture) upload(from artifactTestPerson, base string, content []byte) string {
	f.t.Helper()
	sha := artifactSHA(content)
	answer := artifactJSON[map[string]any](f.t, f.call(from, http.MethodPost, base+"/uploads",
		map[string]any{"sha256": sha, "size": len(content)}), http.StatusOK)
	uploadID, _ := answer["upload_id"].(string)
	if uploadID == "" {
		f.t.Fatalf("upload answer = %v", answer)
	}
	if answer["present"] == true {
		return uploadID
	}
	single, ok := answer["single"].(map[string]any)
	if !ok || single["method"] != http.MethodPut || single["url"] == "" {
		f.t.Fatalf("upload answer = %v", answer)
	}
	spaceID := strings.Split(strings.TrimPrefix(base, "/spaces/"), "/")[0]
	upload, err := f.database.ArtifactUploadByID(f.ctx, from.id, spaceID, uploadID)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.Put(f.ctx, upload.ObjectKey, bytes.NewReader(content), LibraryObjectMetadata{
		ByteSize: int64(len(content)), SHA256: sha, MIMEType: db.ArtifactBlobMIME,
	}); err != nil {
		f.t.Fatal(err)
	}
	artifactJSON[map[string]any](f.t, f.call(from, http.MethodPost, base+"/uploads/"+uploadID+"/complete", map[string]any{}), http.StatusOK)
	return uploadID
}

func (f *artifactFixture) create(from artifactTestPerson, base, name, content string, extra map[string]any) artifactTestArtifact {
	f.t.Helper()
	body := map[string]any{"id": "art_" + uuid.NewString(), "name": name, "mime": "text/markdown", "upload_id": f.upload(from, base, []byte(content))}
	for key, value := range extra {
		body[key] = value
	}
	return artifactJSON[artifactTestArtifact](f.t, f.call(from, http.MethodPost, base, body), http.StatusCreated)
}

func (f *artifactFixture) save(from artifactTestPerson, artifactID, content string, extra map[string]any) artifactTestArtifact {
	f.t.Helper()
	body := map[string]any{"upload_id": f.upload(from, f.base, []byte(content))}
	for key, value := range extra {
		body[key] = value
	}
	return artifactJSON[artifactTestArtifact](f.t, f.call(from, http.MethodPost, f.base+"/"+artifactID+"/versions", body), http.StatusOK)
}

func (f *artifactFixture) versions(from artifactTestPerson, artifactID string) []artifactTestVersion {
	f.t.Helper()
	return artifactJSON[struct {
		Versions []artifactTestVersion `json:"versions"`
	}](f.t, f.call(from, http.MethodGet, f.base+"/"+artifactID+"/versions", nil), http.StatusOK).Versions
}

func (f *artifactFixture) content(from artifactTestPerson, artifactID string, version int64) string {
	f.t.Helper()
	target := f.base + "/" + artifactID + "/content"
	if version > 0 {
		target += "?version=" + strconv.FormatInt(version, 10)
	}
	presigner := f.artifacts.Presigner
	f.artifacts.Presigner = nil
	defer func() { f.artifacts.Presigner = presigner }()
	response := f.call(from, http.MethodGet, target, nil)
	if response.Code != http.StatusOK {
		f.t.Fatalf("content = %d: %s", response.Code, response.Body.String())
	}
	return response.Body.String()
}

func TestArtifactUploadCreateAndRepeat(t *testing.T) {
	f := newArtifactFixture(t, "create")
	id := "art_" + uuid.NewString()
	uploadID := f.upload(f.owner, f.base, []byte("# Findings\n"))
	body := map[string]any{"id": id, "name": "findings.md", "mime": "text/markdown", "upload_id": uploadID,
		"agent_id": f.agentID, "thread_id": "thread-1", "path": "reports/findings.md"}
	made := artifactJSON[artifactTestArtifact](t, f.call(f.owner, http.MethodPost, f.base, body), http.StatusCreated)
	if made.ID != id || made.SpaceID != f.spaceID || made.Name != "findings.md" || made.MIME != "text/markdown" ||
		made.Size != int64(len("# Findings\n")) || made.CurrentVersion != 1 || made.VersionCount != 1 ||
		made.AgentID != f.agentID || made.ThreadID != "thread-1" || made.ProjectID != "" || made.Path != "reports/findings.md" ||
		made.CreatedBy != f.owner.id || made.UpdatedBy != f.owner.id {
		t.Fatalf("made = %+v", made)
	}
	again := artifactJSON[artifactTestArtifact](t, f.call(f.owner, http.MethodPost, f.base, body), http.StatusOK)
	if again.ID != id || again.CurrentVersion != 1 || again.VersionCount != 1 {
		t.Fatalf("a repeated create = %+v", again)
	}
	got := artifactJSON[artifactTestArtifact](t, f.call(f.member, http.MethodGet, f.base+"/"+id, nil), http.StatusOK)
	if got.ID != id || got.Name != "findings.md" {
		t.Fatalf("GET = %+v", got)
	}
	elsewhere := map[string]any{"id": id, "name": "findings.md", "mime": "text/markdown",
		"upload_id": f.upload(f.outsider, f.otherBase, []byte("# Findings\n"))}
	if code := artifactCode(t, f.call(f.outsider, http.MethodPost, f.otherBase, elsewhere), http.StatusConflict); code != "id_taken" {
		t.Fatalf("the same id in another Space = %q", code)
	}
	listed := artifactJSON[struct {
		Artifacts []artifactTestArtifact `json:"artifacts"`
	}](t, f.call(f.member, http.MethodGet, f.base+"?agent_id="+f.agentID, nil), http.StatusOK)
	if len(listed.Artifacts) != 1 || listed.Artifacts[0].ID != id {
		t.Fatalf("listed by agent = %+v", listed.Artifacts)
	}
	none := artifactJSON[struct {
		Artifacts []artifactTestArtifact `json:"artifacts"`
	}](t, f.call(f.member, http.MethodGet, f.base+"?thread_id=another-thread", nil), http.StatusOK)
	if len(none.Artifacts) != 0 {
		t.Fatalf("listed by another thread = %+v", none.Artifacts)
	}
	for _, bad := range []map[string]any{
		{"id": "not-an-artifact-id", "name": "a.md", "mime": "text/markdown", "upload_id": uploadID},
		{"id": "art_" + uuid.NewString(), "name": "a.md", "mime": "text/markdown"},
	} {
		if response := f.call(f.owner, http.MethodPost, f.base, bad); response.Code != http.StatusBadRequest {
			t.Fatalf("create %v = %d %s", bad, response.Code, response.Body.String())
		}
	}
}

func TestArtifactVersionsRestoreAndContent(t *testing.T) {
	f := newArtifactFixture(t, "versions")
	made := f.create(f.owner, f.base, "plan.md", "one", nil)
	second := f.save(f.member, made.ID, "two", map[string]any{"agent_id": f.agentID, "thread_id": "thread-2"})
	if second.CurrentVersion != 2 || second.VersionCount != 2 || second.Size != 3 || second.UpdatedBy != f.member.id {
		t.Fatalf("second version = %+v", second)
	}
	same := f.save(f.member, made.ID, "two", nil)
	if same.CurrentVersion != 2 || same.VersionCount != 2 {
		t.Fatalf("saving the current content again = %+v", same)
	}
	versions := f.versions(f.owner, made.ID)
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 ||
		versions[0].SHA256 != artifactSHA([]byte("two")) || versions[0].SavedByUserID != f.member.id || versions[0].SavedByAgentID != f.agentID ||
		versions[1].SHA256 != artifactSHA([]byte("one")) || versions[1].SavedByUserID != f.owner.id || versions[1].SavedByAgentID != "" {
		t.Fatalf("versions = %+v", versions)
	}

	redirect := f.call(f.member, http.MethodGet, f.base+"/"+made.ID+"/content", nil)
	if redirect.Code != http.StatusFound || !strings.Contains(redirect.Header().Get("Location"), "X-Amz-Signature") {
		t.Fatalf("content = %d %q", redirect.Code, redirect.Header().Get("Location"))
	}
	if got := f.content(f.member, made.ID, 0); got != "two" {
		t.Fatalf("current content = %q", got)
	}
	if got := f.content(f.member, made.ID, 1); got != "one" {
		t.Fatalf("version 1 = %q", got)
	}
	if code := artifactCode(t, f.call(f.member, http.MethodGet, f.base+"/"+made.ID+"/content?version=9", nil), http.StatusNotFound); code != "not_found" {
		t.Fatalf("a missing version = %q", code)
	}
	if response := f.call(f.member, http.MethodGet, f.base+"/"+made.ID+"/content?version=zero", nil); response.Code != http.StatusBadRequest {
		t.Fatalf("a bad version = %d", response.Code)
	}

	restored := artifactJSON[artifactTestArtifact](t, f.call(f.member, http.MethodPost, f.base+"/"+made.ID+"/versions/1/restore", nil), http.StatusOK)
	if restored.CurrentVersion != 1 || restored.VersionCount != 2 || restored.Size != 3 {
		t.Fatalf("restored = %+v", restored)
	}
	if got := f.content(f.owner, made.ID, 0); got != "one" {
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
	if cleared.CurrentVersion != 4 || cleared.VersionCount != 1 || cleared.Size != 4 {
		t.Fatalf("cleared = %+v", cleared)
	}
	if versions := f.versions(f.member, made.ID); len(versions) != 1 || versions[0].Version != 4 {
		t.Fatalf("versions after clearing = %+v", versions)
	}
	if got := f.content(f.member, made.ID, 0); got != "four" {
		t.Fatalf("content after clearing = %q", got)
	}

	renamed := artifactJSON[artifactTestArtifact](t, f.call(f.member, http.MethodPatch, f.base+"/"+made.ID, map[string]any{"name": "final plan.md"}), http.StatusOK)
	if renamed.Name != "final plan.md" || renamed.CurrentVersion != 4 || renamed.VersionCount != 1 {
		t.Fatalf("renamed = %+v", renamed)
	}
	if response := f.call(f.member, http.MethodPatch, f.base+"/"+made.ID, map[string]any{"name": "a/b.md"}); response.Code != http.StatusBadRequest {
		t.Fatalf("a name with a slash = %d", response.Code)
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
