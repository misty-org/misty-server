package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func device() apitest.Header {
	return apitest.Header{"X-Misty-Device": "dev_" + uuid.NewString()}
}

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func newArtifactID() string { return "art_" + uuid.NewString() }

func pathOf(t *testing.T, address string) string {
	t.Helper()
	parsed, err := url.Parse(address)
	if err != nil || parsed.Path == "" {
		t.Fatalf("not a URL: %q", address)
	}
	return parsed.Path
}

func accessToken(t *testing.T, p *apitest.Person) string {
	t.Helper()
	for _, cookie := range p.Cookies {
		if cookie.Name == api.SessionCookieName {
			return cookie.Value
		}
	}
	t.Fatal("the person has no session cookie")
	return ""
}

type artifactUpload struct {
	ID      string `json:"upload_id"`
	Present bool   `json:"present"`
	Single  *struct {
		URL    string `json:"url"`
		Method string `json:"method"`
	} `json:"single"`
}

func startArtifactUpload(p *apitest.Person, spaceID string, content []byte) artifactUpload {
	var started artifactUpload
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/uploads",
		map[string]any{"sha256": digest(content), "size": len(content)}, device()).
		Want(http.StatusOK).Decode(&started)
	return started
}

func uploadArtifactContent(t *testing.T, p *apitest.Person, spaceID string, content []byte) string {
	t.Helper()
	started := startArtifactUpload(p, spaceID, content)
	if started.Present {
		return started.ID
	}
	if started.Single == nil || started.Single.Method != http.MethodPut {
		t.Fatalf("the upload has no single PUT target: %+v", started)
	}
	p.Do(http.MethodPut, pathOf(t, started.Single.URL), content).Want(http.StatusOK)
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/uploads/"+started.ID+"/complete", nil, device()).
		Want(http.StatusOK)
	return started.ID
}

type artifact struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	MIME           string `json:"mime"`
	Size           int64  `json:"size"`
	CurrentVersion int64  `json:"current_version"`
	VersionCount   int64  `json:"version_count"`
	CreatedBy      string `json:"created_by"`
}

func createArtifact(t *testing.T, p *apitest.Person, spaceID, name, mime string, content []byte) artifact {
	t.Helper()
	uploadID := uploadArtifactContent(t, p, spaceID, content)
	var created artifact
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts",
		map[string]string{"id": newArtifactID(), "name": name, "mime": mime, "upload_id": uploadID}, device()).
		Want(http.StatusCreated).Decode(&created)
	return created
}

func addVersion(t *testing.T, p *apitest.Person, spaceID, artifactID string, content []byte) artifact {
	t.Helper()
	uploadID := uploadArtifactContent(t, p, spaceID, content)
	var saved artifact
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/"+artifactID+"/versions",
		map[string]string{"upload_id": uploadID}, device()).Want(http.StatusOK).Decode(&saved)
	return saved
}

func artifactBytes(t *testing.T, p *apitest.Person, spaceID, artifactID, query string) []byte {
	t.Helper()
	response := p.Do(http.MethodGet, "/v1/spaces/"+spaceID+"/artifacts/"+artifactID+"/content"+query, nil).
		Want(http.StatusFound)
	return p.Do(http.MethodGet, pathOf(t, response.Header().Get("Location")), nil).Want(http.StatusOK).Body.Bytes()
}
