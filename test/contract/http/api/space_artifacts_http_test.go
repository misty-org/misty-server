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
	Meta           []byte `json:"meta"`
	MetaEpoch      int64  `json:"meta_epoch"`
	Size           int64  `json:"size"`
	CurrentVersion int64  `json:"current_version"`
	LastVersion    int64  `json:"last_version"`
	VersionCount   int64  `json:"version_count"`
	AgentID        string `json:"agent_id"`
	ThreadID       string `json:"thread_id"`
	ProjectID      string `json:"project_id"`
	CreatedBy      string `json:"created_by"`
	UpdatedBy      string `json:"updated_by"`
}

type artifactTestVersion struct {
	Version        int64  `json:"version"`
	Epoch          int64  `json:"epoch"`
	Size           int64  `json:"size"`
	SHA256         string `json:"sha256"`
	SavedByUserID  string `json:"saved_by_user_id"`
	SavedByAgentID string `json:"saved_by_agent_id"`
}

func artifactSealedPart(magic string, epoch byte, body string) []byte {
	out := append([]byte(magic), 0, 0, 0, 0, 0, 0, 0, epoch)
	return append(out, body...)
}

func artifactSealed(epoch byte, body string) []byte { return artifactSealedPart("MSA1", epoch, body) }

func artifactSealedMeta(epoch byte, body string) []byte {
	return artifactSealedPart("MSD1", epoch, body)
}

type artifactTestPerson struct {
	id, token, device string
}

type artifactFixture struct {
	t                         *testing.T
	ctx                       context.Context
	database                  *db.Database
	store                     *MemoryLibraryObjectStore
	artifacts                 *SpaceArtifactService
	router                    *chi.Mux
	spaceID, otherSpaceID     string
	owner, member, outsider   artifactTestPerson
	base, otherBase, agentID  string
	projectID, otherProjectID string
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
	projectName := "Research"
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.id, space.ID, db.SpaceProjectInput{Name: &projectName})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.PutSpaceAgent(f.ctx, f.owner.id, space.ID, f.agentID, db.SpaceAgentDefinition{
		ProjectID: project.ID, Name: "Researcher", Instructions: "Check the sources.", EngineID: "claude",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddProjectMember(f.ctx, f.owner.id, space.ID, project.ID, f.member.id, ""); err != nil {
		t.Fatal(err)
	}
	otherName := "Elsewhere"
	otherProject, err := f.database.CreateSpaceProject(f.ctx, f.outsider.id, other.ID, db.SpaceProjectInput{Name: &otherName})
	if err != nil {
		t.Fatal(err)
	}
	f.projectID, f.otherProjectID = project.ID, otherProject.ID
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
	body := map[string]any{"id": "art_" + uuid.NewString(), "meta": artifactSealedMeta(0, name), "upload_id": f.upload(from, base, artifactSealed(0, content))}
	body["project_id"] = f.projectID
	if base == f.otherBase {
		body["project_id"] = f.otherProjectID
	}
	for key, value := range extra {
		body[key] = value
	}
	return artifactJSON[artifactTestArtifact](f.t, f.call(from, http.MethodPost, base, body), http.StatusCreated)
}

func (f *artifactFixture) read(from artifactTestPerson, artifactID string) artifactTestArtifact {
	f.t.Helper()
	return artifactJSON[artifactTestArtifact](f.t, f.call(from, http.MethodGet, f.base+"/"+artifactID, nil), http.StatusOK)
}

func (f *artifactFixture) save(from artifactTestPerson, artifactID, content string, extra map[string]any) artifactTestArtifact {
	f.t.Helper()
	body := map[string]any{"upload_id": f.upload(from, f.base, artifactSealed(0, content)), "version": f.read(from, artifactID).LastVersion + 1}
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
	if kind := response.Header().Get("Content-Type"); kind != "application/octet-stream" {
		f.t.Fatalf("content served as %q", kind)
	}
	if named := response.Header().Get("Content-Disposition"); !strings.Contains(named, artifactID) {
		f.t.Fatalf("content named %q", named)
	}
	return response.Body.String()
}

func sealedText(body string) string { return string(artifactSealed(0, body)) }

func TestArtifactUploadCreateAndRepeat(t *testing.T) {
	f := newArtifactFixture(t, "create")
	id := "art_" + uuid.NewString()
	sealed := artifactSealed(0, "# Findings\n")
	meta := artifactSealedMeta(0, `{"name":"findings.md","mime":"text/markdown","path":"reports/findings.md"}`)
	uploadID := f.upload(f.owner, f.base, sealed)
	body := map[string]any{"id": id, "meta": meta, "upload_id": uploadID,
		"agent_id": f.agentID, "thread_id": "thread-1", "project_id": f.projectID}
	made := artifactJSON[artifactTestArtifact](t, f.call(f.owner, http.MethodPost, f.base, body), http.StatusCreated)
	if made.ID != id || made.SpaceID != f.spaceID || !bytes.Equal(made.Meta, meta) || made.MetaEpoch != 0 ||
		made.Size != int64(len(sealed)) || made.CurrentVersion != 1 || made.LastVersion != 1 || made.VersionCount != 1 ||
		made.AgentID != f.agentID || made.ThreadID != "thread-1" || made.ProjectID != f.projectID ||
		made.CreatedBy != f.owner.id || made.UpdatedBy != f.owner.id {
		t.Fatalf("made = %+v", made)
	}
	again := artifactJSON[artifactTestArtifact](t, f.call(f.owner, http.MethodPost, f.base, body), http.StatusOK)
	if again.ID != id || again.CurrentVersion != 1 || again.VersionCount != 1 {
		t.Fatalf("a repeated create = %+v", again)
	}
	got := f.read(f.member, id)
	if got.ID != id || !bytes.Equal(got.Meta, meta) {
		t.Fatalf("GET = %+v", got)
	}
	elsewhere := map[string]any{"id": id, "meta": meta, "project_id": f.otherProjectID,
		"upload_id": f.upload(f.outsider, f.otherBase, sealed)}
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
	plain := f.upload(f.owner, f.base, []byte("# Findings, never sealed\n"))
	for _, bad := range []map[string]any{
		{"id": "not-an-artifact-id", "meta": meta, "upload_id": uploadID, "project_id": f.projectID},
		{"id": "art_" + uuid.NewString(), "meta": meta, "project_id": f.projectID},
		{"id": "art_" + uuid.NewString(), "meta": meta, "upload_id": uploadID},
		{"id": "art_" + uuid.NewString(), "meta": []byte("findings.md"), "upload_id": uploadID, "project_id": f.projectID},
		{"id": "art_" + uuid.NewString(), "upload_id": uploadID, "project_id": f.projectID},
		{"id": "art_" + uuid.NewString(), "meta": meta, "upload_id": plain, "project_id": f.projectID},
		{"id": "art_" + uuid.NewString(), "name": "a.md", "mime": "text/markdown", "upload_id": uploadID, "project_id": f.projectID},
	} {
		if response := f.call(f.owner, http.MethodPost, f.base, bad); response.Code != http.StatusBadRequest {
			t.Fatalf("create %v = %d %s", bad, response.Code, response.Body.String())
		}
	}
	future := map[string]any{"id": "art_" + uuid.NewString(), "meta": artifactSealedMeta(3, "later.md"), "upload_id": uploadID, "project_id": f.projectID}
	if code := artifactCode(t, f.call(f.owner, http.MethodPost, f.base, future), http.StatusConflict); code != "key_rotation_needed" {
		t.Fatalf("a descriptor under a future epoch = %q", code)
	}
	raw := artifactJSON[map[string]any](t, f.call(f.member, http.MethodGet, f.base+"/"+id, nil), http.StatusOK)
	for _, gone := range []string{"name", "mime", "path"} {
		if _, found := raw[gone]; found {
			t.Fatalf("an artifact still says its %s: %v", gone, raw)
		}
	}
}
