package storage

import (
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
