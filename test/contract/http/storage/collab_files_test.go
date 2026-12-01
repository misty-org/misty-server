package storage

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestARoomsEditsAreKeptAsAVersionWhenTheFileChangedElsewhere(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "notes.md", "text/markdown", []byte("first words"))
	conn := dialRoom(t, server, accessToken(t, ana))
	openRoom(t, conn, map[string]any{"space": space, "key": "file:" + created.ID, "options": map[string]any{"file": created.ID}})
	addVersion(t, ana, space, created.ID, []byte("moved on elsewhere"))
	if err := conn.WriteMessage(websocket.BinaryMessage, wire.UpdateFrame(fileTextUpdate(t, 1, "edited together")).Data); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the edit to reach the room", func() bool {
		return roomText(t, service, accessToken(t, ana), space, "file:"+created.ID, "text") == "edited together"
	})
	closeRoom(conn)
	eventually(t, "the room's text kept as a version", func() bool {
		var read artifact
		ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID, nil).Want(http.StatusOK).Decode(&read)
		return read.VersionCount == 3
	})
	if got := artifactBytes(t, ana, space, created.ID, ""); string(got) != "moved on elsewhere" {
		t.Fatalf("the current version reads %q", got)
	}
	if got := artifactBytes(t, ana, space, created.ID, "?version=3"); string(got) != "edited together" {
		t.Fatalf("the kept version reads %q", got)
	}
}

func TestAFileRoomTakesChangesFromItsMakerAndRefusesStrangers(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "notes.md", "text/markdown", []byte("first words"))
	key := "file:" + created.ID
	options := "?options=" + `{"file":"` + created.ID + `"}`
	update := fileTextUpdate(t, 1, "changed over HTTP")
	if got := collabCall(service, http.MethodPost, roomPath(space, key)+options, accessToken(t, ana), "application/octet-stream", update); got.Code != http.StatusNoContent {
		t.Fatalf("the maker changes the file room = %d %s", got.Code, got.Body.String())
	}
	if got := collabCall(service, http.MethodGet, roomPath(space, key), accessToken(t, eve), "", nil); got.Code != http.StatusForbidden {
		t.Fatalf("a stranger reads the file room = %d", got.Code)
	}
	if got := roomText(t, service, accessToken(t, ana), space, key, "text"); got != "changed over HTTP" {
		t.Fatalf("the file room reads %q", got)
	}
}
