package storage

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func dialRoom(t *testing.T, server *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	conn, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/collab", header)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = response.Body.Close()
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	return conn
}

func openRoom(t *testing.T, conn *websocket.Conn, open map[string]any) map[string]any {
	t.Helper()
	open["type"], open["v"] = "open", 1
	raw, _ := json.Marshal(open)
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for opened: %v", err)
		}
		if kind != websocket.TextMessage {
			continue
		}
		message := map[string]any{}
		_ = json.Unmarshal(data, &message)
		if message["type"] == "opened" {
			return message
		}
	}
}

func closeRoom(conn *websocket.Conn) {
	_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func TestAMemberEditsARoomOverAWebSocket(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	conn := dialRoom(t, server, accessToken(t, ana))
	opened := openRoom(t, conn, map[string]any{"space": space, "key": "board:live"})
	if opened["role"] != "edit" {
		t.Fatalf("opened %v", opened)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, wire.UpdateFrame(textUpdate(t, "content", "typed live")).Data); err != nil {
		t.Fatal(err)
	}
	closeRoom(conn)
	eventually(t, "the live edit to be readable", func() bool {
		response := collabCall(service, http.MethodGet, roomPath(space, "board:live")+"?as=json", accessToken(t, ana), "", nil)
		return response.Code == http.StatusOK && strings.Contains(response.Body.String(), "typed live")
	})
}

func TestAWebSocketWithoutAValidTokenIsClosed(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	for name, token := range map[string]string{"no token": "", "a stranger": accessToken(t, eve)} {
		conn := dialRoom(t, server, token)
		raw, _ := json.Marshal(map[string]any{"type": "open", "v": 1, "space": space, "key": "board:shut"})
		if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
			t.Fatal(err)
		}
		var closed *websocket.CloseError
		for {
			_, _, err := conn.ReadMessage()
			if err == nil {
				continue
			}
			var ok bool
			closed, ok = err.(*websocket.CloseError)
			if !ok {
				t.Fatalf("%s: %v", name, err)
			}
			break
		}
		if closed.Code != wire.CloseUnauthorized && closed.Code != wire.CloseForbidden {
			t.Fatalf("%s closed with %d", name, closed.Code)
		}
	}
}

func TestEditingATextArtifactsRoomSavesANewVersion(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "notes.md", "text/markdown", []byte("first words"))
	conn := dialRoom(t, server, accessToken(t, ana))
	openRoom(t, conn, map[string]any{"space": space, "key": "file:" + created.ID, "options": map[string]any{"file": created.ID}})
	if err := conn.WriteMessage(websocket.BinaryMessage, wire.UpdateFrame(fileTextUpdate(t, 1, "edited together")).Data); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the edit to reach the room", func() bool {
		return roomText(t, service, accessToken(t, ana), space, "file:"+created.ID, "text") == "edited together"
	})
	closeRoom(conn)
	eventually(t, "the room's text saved as a version", func() bool {
		var read artifact
		ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID, nil).Want(http.StatusOK).Decode(&read)
		return read.VersionCount == 2
	})
	if got := artifactBytes(t, ana, space, created.ID, ""); string(got) != "edited together" {
		t.Fatalf("the artifact reads %q", got)
	}
}

func TestAMemberEditsARoomOverAnEventStream(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	open, _ := json.Marshal(map[string]any{"v": 1, "space": space, "key": "board:stream", "token": "dropped"})
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/collab/stream", strings.NewReader(string(open)))
	request.Header.Set("Authorization", "Bearer "+accessToken(t, ana))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %v", response.StatusCode, response.Header)
	}
	scanner := bufio.NewScanner(response.Body)
	lines := func() (string, bool) {
		if !scanner.Scan() {
			return "", false
		}
		return scanner.Text(), true
	}
	var conn string
	for conn == "" {
		event, data := readEvent(t, lines)
		if event == "opened" {
			var opened struct {
				Conn string `json:"conn"`
			}
			_ = json.Unmarshal([]byte(data), &opened)
			conn = opened.Conn
		}
	}
	frame := "/v1/collab/stream/" + conn
	update := wire.UpdateFrame(textUpdate(t, "content", "streamed in")).Data
	for _, check := range []struct {
		name, path, token, kind string
		want                    int
	}{
		{"an unknown stream", "/v1/collab/stream/cn_none", accessToken(t, ana), "application/octet-stream", http.StatusNotFound},
		{"no token", frame, "", "application/octet-stream", http.StatusUnauthorized},
		{"someone else", frame, accessToken(t, eve), "application/octet-stream", http.StatusForbidden},
		{"plain text", frame, accessToken(t, ana), "text/plain", http.StatusUnsupportedMediaType},
		{"the update", frame, accessToken(t, ana), "application/octet-stream", http.StatusNoContent},
		{"a JSON frame", frame, accessToken(t, ana), "application/json", http.StatusNoContent},
	} {
		body := update
		if check.kind == "application/json" {
			body = []byte(`{"type":"ping"}`)
		}
		if got := collabCall(service, http.MethodPost, check.path, check.token, check.kind, body); got.Code != check.want {
			t.Errorf("%s = %d %s, want %d", check.name, got.Code, got.Body.String(), check.want)
		}
	}
	eventually(t, "the streamed edit to be readable", func() bool {
		read := collabCall(service, http.MethodGet, roomPath(space, "board:stream")+"?as=json", accessToken(t, ana), "", nil)
		return read.Code == http.StatusOK && strings.Contains(read.Body.String(), "streamed in")
	})
	cancel()
}

func TestAnEventStreamNeedsATokenAndAnOpening(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	for name, check := range map[string]struct {
		token, body string
		want        int
	}{
		"no token":        {"", `{}`, http.StatusUnauthorized},
		"not JSON":        {accessToken(t, ana), `{`, http.StatusBadRequest},
		"too big to open": {accessToken(t, ana), `{"pad":"` + strings.Repeat("x", 70*1024) + `"}`, http.StatusBadRequest},
	} {
		request, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/collab/stream", strings.NewReader(check.body))
		if check.token != "" {
			request.Header.Set("Authorization", "Bearer "+check.token)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != check.want {
			t.Errorf("%s = %d, want %d", name, response.StatusCode, check.want)
		}
	}
}
