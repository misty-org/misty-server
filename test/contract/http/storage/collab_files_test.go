package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func refusedFileRoom(t *testing.T, server *httptest.Server, p *apitest.Person, space, key string, options map[string]any, want int) {
	t.Helper()
	conn := dialRoom(t, server, accessToken(t, p))
	raw, _ := json.Marshal(map[string]any{"type": "open", "v": 1, "space": space, "key": key, "options": options})
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		kind, data, err := conn.ReadMessage()
		if err == nil {
			message := map[string]any{}
			if kind == websocket.TextMessage && json.Unmarshal(data, &message) == nil && message["type"] == "opened" {
				t.Fatalf("a refused file room opened: %v", message)
			}
			continue
		}
		var closed *websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != want {
			t.Fatalf("the refused file room closed with %v, want %d", err, want)
		}
		return
	}
}

func TestAPlainFileRoomOverAnArtifactOpensOnlyForWhoeverCanReadIt(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	content := []byte("first words")
	created := createArtifact(t, ana, space, "notes.md", content)
	key := "file:" + created.ID
	options := "?options=" + url.QueryEscape(`{"file":"`+created.ID+`"}`)
	token := accessToken(t, ana)
	if got := collabCall(service, http.MethodPost, roomPath(space, key)+options, token, "application/octet-stream", fileTextUpdate(t, 1, "changed over HTTP")); got.Code != http.StatusNoContent {
		t.Fatalf("changing a file room over HTTP = %d %s", got.Code, got.Body.String())
	}
	if got := collabCall(service, http.MethodPost, roomPath(space, key)+options, accessToken(t, eve), "application/octet-stream", fileTextUpdate(t, 2, "a stranger's words")); got.Code != http.StatusForbidden {
		t.Fatalf("a stranger changing a file room = %d %s", got.Code, got.Body.String())
	}

	conn := dialRoom(t, server, token)
	opened := openRoom(t, conn, map[string]any{"space": space, "key": key, "options": map[string]any{"file": created.ID}})
	if roomOptions, _ := opened["options"].(map[string]any); opened["role"] != "edit" || roomOptions["file"] != created.ID || roomOptions["sealed"] == true {
		t.Fatalf("the maker opened %v", opened)
	}
	closeRoom(conn)

	refusedFileRoom(t, server, eve, space, key, map[string]any{"file": created.ID}, wire.CloseForbidden)

	read := readArtifact(ana, space, created.ID)
	if read.VersionCount != 1 || read.CurrentVersion != 1 {
		t.Fatalf("the room saved a version of the artifact itself: %+v", read)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, content) {
		t.Fatalf("the artifact reads %q", got)
	}
}

func TestAFileRoomIsTheProjectsAndNoRoomIsSealed(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	ana.Invite(space, eve)
	project := spaceProject(t, ana, space)
	shareProject(t, ana, space, ben)
	created := createArtifact(t, ana, space, "notes.md", []byte("first words"))
	key := "file:" + created.ID

	member := dialRoom(t, server, accessToken(t, ben))
	opened := openRoom(t, member, map[string]any{"space": space, "key": key, "options": map[string]any{"file": created.ID}})
	if roomOptions, _ := opened["options"].(map[string]any); opened["role"] != "edit" || roomOptions["file"] != created.ID ||
		roomOptions["sealed"] != nil || roomOptions["project"] != nil {
		t.Fatalf("a Project member opened %v", opened)
	}
	closeRoom(member)

	refusedFileRoom(t, server, eve, space, key, map[string]any{"file": created.ID}, wire.CloseNotFound)
	refusedFileRoom(t, server, ana, space, "sealed:"+created.ID,
		map[string]any{"file": created.ID, "project": project, "sealed": true}, wire.CloseBadOpen)
	if got := readArtifact(ana, space, created.ID); got.VersionCount != 1 {
		t.Fatalf("the room saved a version itself: %+v", got)
	}
}
