package storage

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestARoomHeldByAnotherServerIsRedirectedThere(t *testing.T) {
	s := apitest.Start(t)
	first := startCollabAt(t, s, "wss://collab-a.test")
	second := startCollabAt(t, s, "ws://collab-b.test")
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
