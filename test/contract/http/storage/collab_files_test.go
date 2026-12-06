package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestALiveFileRoomOverASealedArtifactIsRefusedEvenToItsMaker(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := sealed(0, "first words")
	created := createArtifact(t, ana, space, "notes.md", content)
	key := "file:" + created.ID
	options := "?options=" + url.QueryEscape(`{"file":"`+created.ID+`"}`)
	token := accessToken(t, ana)
	if got := collabCall(service, http.MethodPost, roomPath(space, key)+options, token, "application/octet-stream", fileTextUpdate(t, 1, "changed over HTTP")); got.Code != http.StatusForbidden {
		t.Fatalf("changing a file room over HTTP = %d %s", got.Code, got.Body.String())
	}
	if got := collabCall(service, http.MethodGet, roomPath(space, key), token, "", nil); got.Code != http.StatusNotFound && got.Code != http.StatusForbidden {
		t.Fatalf("reading a file room = %d %s", got.Code, got.Body.String())
	}

	conn := dialRoom(t, server, token)
	raw, _ := json.Marshal(map[string]any{"type": "open", "v": 1, "space": space, "key": key, "options": map[string]any{"file": created.ID}})
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
	for {
		kind, data, err := conn.ReadMessage()
		if err == nil {
			message := map[string]any{}
			if kind == websocket.TextMessage && json.Unmarshal(data, &message) == nil && message["type"] == "opened" {
				t.Fatalf("a file room over an artifact opened: %v", message)
			}
			continue
		}
		var closed *websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != wire.CloseForbidden {
			t.Fatalf("the file room closed with %v", err)
		}
		break
	}

	read := readArtifact(ana, space, created.ID)
	if read.VersionCount != 1 || read.CurrentVersion != 1 {
		t.Fatalf("a refused room changed the artifact: %+v", read)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, content) {
		t.Fatalf("the artifact reads %q", got)
	}
}
