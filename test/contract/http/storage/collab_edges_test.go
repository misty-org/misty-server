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

func TestARoomHeldByAnotherServerIsRedirectedThere(t *testing.T) {
	s := apitest.Start(t)
	t.Setenv("MISTY_COLLAB_SELF_URL", "wss://collab-a.test")
	first := startCollab(t, s)
	t.Setenv("MISTY_COLLAB_SELF_URL", "ws://collab-b.test")
	second := startCollab(t, s)
	server := httptest.NewServer(first.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	conn := dialRoom(t, server, accessToken(t, ana))
	openRoom(t, conn, map[string]any{"space": space, "key": "board:held"})
	path := roomPath(space, "board:held") + "?as=json"
	read := collabCall(second, http.MethodGet, path, accessToken(t, ana), "", nil)
	if read.Code != http.StatusTemporaryRedirect || read.Header().Get("Location") != "https://collab-a.test"+path {
		t.Fatalf("read on the other server = %d %v", read.Code, read.Header())
	}
	change := collabCall(second, http.MethodPost, roomPath(space, "board:held"), accessToken(t, ana), "application/octet-stream", textUpdate(t, "content", "x"))
	if change.Code != http.StatusTemporaryRedirect || !strings.HasPrefix(change.Header().Get("Location"), "https://collab-a.test/") {
		t.Fatalf("change on the other server = %d %v", change.Code, change.Header())
	}
	closeRoom(conn)
}

func TestAStrangersEventStreamIsClosedWithTheReason(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	open, _ := json.Marshal(map[string]any{"type": "open", "v": 1, "space": space, "key": "board:closed"})
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/collab/stream", strings.NewReader(string(open)))
	request.Header.Set("Authorization", "Bearer "+accessToken(t, eve))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	lines := func() (string, bool) {
		if !scanner.Scan() {
			return "", false
		}
		return scanner.Text(), true
	}
	for {
		event, data := readEvent(t, lines)
		if event != "close" {
			continue
		}
		var closed struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal([]byte(data), &closed)
		if closed.Code != wire.CloseForbidden {
			t.Fatalf("closed with %s", data)
		}
		return
	}
}

func TestAFrameTooLargeForAStreamIsRefused(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	open, _ := json.Marshal(map[string]any{"v": 1, "space": space, "key": "board:big"})
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/collab/stream", strings.NewReader(string(open)))
	request.Header.Set("Authorization", "Bearer "+accessToken(t, ana))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	lines := func() (string, bool) {
		if !scanner.Scan() {
			return "", false
		}
		return scanner.Text(), true
	}
	conn := ""
	for conn == "" {
		if event, data := readEvent(t, lines); event == "opened" {
			var opened struct {
				Conn string `json:"conn"`
			}
			_ = json.Unmarshal([]byte(data), &opened)
			conn = opened.Conn
		}
	}
	huge := make([]byte, wire.MaxFrameBytes+1)
	if got := collabCall(service, http.MethodPost, "/v1/collab/stream/"+conn, accessToken(t, ana), "application/octet-stream", huge); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a huge frame = %d", got.Code)
	}
	cancel()
}

func TestAWebSocketMessagePastTheLimitClosesTheConnection(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	conn := dialRoom(t, server, accessToken(t, ana))
	openRoom(t, conn, map[string]any{"space": space, "key": "board:flood"})
	if err := conn.WriteMessage(websocket.BinaryMessage, make([]byte, wire.MaxFrameBytes+2048)); err != nil {
		t.Fatal(err)
	}
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		closed, ok := err.(*websocket.CloseError)
		if !ok || (closed.Code != wire.CloseTooLarge && closed.Code != websocket.CloseMessageTooBig) {
			t.Fatalf("closed with %v", err)
		}
		return
	}
}
