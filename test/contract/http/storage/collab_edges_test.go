package storage

import (
	"net/http/httptest"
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
	other := httptest.NewServer(second.Router)
	defer other.Close()
	code, said := refusedRoom(t, dialRoom(t, other, accessToken(t, ana)), map[string]any{"space": space, "key": "board:held"})
	if code != wire.CloseMoved || said["type"] != "moved" || said["url"] != "wss://collab-a.test" {
		t.Fatalf("opening on the other server closed with %d after %v", code, said)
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
