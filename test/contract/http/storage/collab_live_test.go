package storage

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func dialRoom(t *testing.T, server *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	return dialRoomWith(t, server, token, http.Header{})
}

func dialRoomWith(t *testing.T, server *httptest.Server, token string, header http.Header) *websocket.Conn {
	t.Helper()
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

func refusedRoom(t *testing.T, conn *websocket.Conn, open map[string]any) (int, map[string]any) {
	t.Helper()
	open["type"], open["v"] = "open", 1
	raw, _ := json.Marshal(open)
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
	last := map[string]any{}
	for {
		kind, data, err := conn.ReadMessage()
		if err == nil {
			if kind == websocket.TextMessage {
				last = map[string]any{}
				_ = json.Unmarshal(data, &last)
			}
			if last["type"] == "opened" {
				t.Fatalf("a refused room opened: %v", last)
			}
			continue
		}
		var closed *websocket.CloseError
		if !errors.As(err, &closed) {
			t.Fatalf("waiting for the refusal: %v", err)
		}
		return closed.Code, last
	}
}

func roomText(t *testing.T, server *httptest.Server, token, space, key, name string) string {
	t.Helper()
	conn := dialRoom(t, server, token)
	openRoom(t, conn, map[string]any{"space": space, "key": key})
	if err := conn.WriteMessage(websocket.BinaryMessage, wire.SyncStep1Frame([]byte{0}).Data); err != nil {
		t.Fatal(err)
	}
	for {
		messageType, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("reading the room: %v", err)
		}
		if messageType != websocket.BinaryMessage {
			continue
		}
		kind, payload, err := wire.Kind(data)
		if err != nil || kind != wire.MessageSync {
			continue
		}
		step, update, err := wire.Sync(payload)
		if err != nil || step != wire.SyncStep2 {
			continue
		}
		closeRoom(conn)
		doc, err := ydoc.Load(update, true)
		if err != nil {
			t.Fatal(err)
		}
		defer doc.Destroy()
		text, err := doc.Text(name)
		if err != nil {
			t.Fatal(err)
		}
		return text.String()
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
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	conn := dialRoom(t, server, accessToken(t, ana))
	opened := openRoom(t, conn, map[string]any{"space": space, "key": "board:live"})
	if opened["role"] != "edit" {
		t.Fatalf("opened %v", opened)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, wire.UpdateFrame(textUpdate(t, "content", "typed live")).Data); err != nil {
		t.Fatal(err)
	}
	closeRoom(conn)
	if got := roomText(t, server, accessToken(t, ben), space, "board:live", "content"); got != "typed live" {
		t.Fatalf("ben reads %q", got)
	}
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
		code, _ := refusedRoom(t, conn, map[string]any{"space": space, "key": "board:shut"})
		if code != wire.CloseUnauthorized && code != wire.CloseForbidden {
			t.Fatalf("%s closed with %d", name, code)
		}
	}
}
