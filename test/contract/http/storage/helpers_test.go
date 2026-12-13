package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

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
	var out struct {
		Ticket    string `json:"ticket"`
		ExpiresIn int    `json:"expires_in"`
	}
	p.Do(http.MethodPost, "/v1/rooms/tickets", nil).Want(http.StatusCreated).Decode(&out)
	if out.Ticket == "" || out.ExpiresIn != 60 {
		t.Fatalf("room ticket = %#v", out)
	}
	return out.Ticket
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
		map[string]any{"sha256": digest(content), "size": len(content)}).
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
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/uploads/"+started.ID+"/complete", nil).
		Want(http.StatusOK)
	return started.ID
}

type artifact struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	MIME           string `json:"mime"`
	Path           string `json:"path"`
	ProjectID      string `json:"project_id"`
	Size           int64  `json:"size"`
	CurrentVersion int64  `json:"current_version"`
	LastVersion    int64  `json:"last_version"`
	VersionCount   int64  `json:"version_count"`
	CreatedBy      string `json:"created_by"`
}

func spaceProject(t *testing.T, p *apitest.Person, spaceID string) string {
	t.Helper()
	var listed struct {
		Projects []struct {
			ID string `json:"id"`
		} `json:"projects"`
	}
	p.Do(http.MethodGet, "/v1/spaces/"+spaceID+"/projects", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Projects) > 0 {
		return listed.Projects[0].ID
	}
	var made struct {
		ID string `json:"id"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/projects", map[string]string{"name": "Work"}).
		Want(http.StatusCreated).Decode(&made)
	if made.ID == "" {
		t.Fatal("the new Project has no id")
	}
	return made.ID
}

func shareProject(t *testing.T, p *apitest.Person, spaceID string, other *apitest.Person) {
	t.Helper()
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/projects/"+spaceProject(t, p, spaceID)+"/members",
		map[string]string{"user_id": other.ID}).Want(http.StatusOK)
}

func newArtifactBody(t *testing.T, p *apitest.Person, spaceID, name, uploadID string) map[string]any {
	t.Helper()
	return map[string]any{"id": newArtifactID(), "name": name, "mime": "text/plain", "upload_id": uploadID, "project_id": spaceProject(t, p, spaceID)}
}

func createArtifact(t *testing.T, p *apitest.Person, spaceID, name string, content []byte) artifact {
	t.Helper()
	uploadID := uploadArtifactContent(t, p, spaceID, content)
	var created artifact
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts",
		newArtifactBody(t, p, spaceID, name, uploadID)).
		Want(http.StatusCreated).Decode(&created)
	return created
}

func readArtifact(p *apitest.Person, spaceID, artifactID string) artifact {
	var read artifact
	p.Do(http.MethodGet, "/v1/spaces/"+spaceID+"/artifacts/"+artifactID, nil).Want(http.StatusOK).Decode(&read)
	return read
}

func addVersion(t *testing.T, p *apitest.Person, spaceID, artifactID string, content []byte) artifact {
	t.Helper()
	next := readArtifact(p, spaceID, artifactID).LastVersion + 1
	uploadID := uploadArtifactContent(t, p, spaceID, content)
	var saved artifact
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/"+artifactID+"/versions",
		map[string]any{"upload_id": uploadID, "version": next}).Want(http.StatusOK).Decode(&saved)
	return saved
}

func artifactBytes(t *testing.T, p *apitest.Person, spaceID, artifactID, query string) []byte {
	t.Helper()
	response := p.Do(http.MethodGet, "/v1/spaces/"+spaceID+"/artifacts/"+artifactID+"/content"+query, nil).
		Want(http.StatusFound)
	return p.Do(http.MethodGet, pathOf(t, response.Header().Get("Location")), nil).Want(http.StatusOK).Body.Bytes()
}
