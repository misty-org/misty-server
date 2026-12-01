package realtimeauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type live struct {
	*apitest.Server
	http *httptest.Server
}

func startLive(t *testing.T) *live {
	t.Helper()
	s := apitest.Start(t)
	if err := s.StartRealtime(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Router)
	t.Cleanup(func() {
		_ = s.Realtime.Close()
		server.Close()
	})
	return &live{Server: s, http: server}
}

type socket struct {
	t    *testing.T
	conn *websocket.Conn
}

type message map[string]any

func (m message) kind() string { text, _ := m["type"].(string); return text }

func (m message) text(key string) string { text, _ := m[key].(string); return text }

func ticket(t *testing.T, p *apitest.Person) string {
	t.Helper()
	var out struct {
		Ticket string `json:"ticket"`
	}
	p.Do(http.MethodPost, "/v1/realtime/tickets", nil).Want(http.StatusCreated).Decode(&out)
	if out.Ticket == "" {
		t.Fatal("no ticket")
	}
	return out.Ticket
}

func (l *live) dialTicket(t *testing.T, value, query string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	address := "ws" + strings.TrimPrefix(l.http.URL, "http") + "/v1/realtime?ticket=" + value + query
	return websocket.DefaultDialer.Dial(address, nil)
}

func (l *live) connect(t *testing.T, p *apitest.Person) *socket {
	t.Helper()
	return l.connectWith(t, p, "")
}

func (l *live) connectWith(t *testing.T, p *apitest.Person, query string) *socket {
	t.Helper()
	conn, _, err := l.dialTicket(t, ticket(t, p), query)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := &socket{t: t, conn: conn}
	if first := s.next(5 * time.Second); first.kind() != "replay" {
		t.Fatalf("first message %v, want replay", first)
	}
	return s
}

func (s *socket) send(value any) {
	s.t.Helper()
	if err := s.conn.WriteJSON(value); err != nil {
		s.t.Fatalf("send: %v", err)
	}
}

func (s *socket) next(within time.Duration) message {
	s.t.Helper()
	_ = s.conn.SetReadDeadline(time.Now().Add(within))
	_, raw, err := s.conn.ReadMessage()
	if err != nil {
		s.t.Fatalf("read: %v", err)
	}
	out := message{}
	if err := json.Unmarshal(raw, &out); err != nil {
		s.t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func (s *socket) until(match func(message) bool) (message, []message) {
	s.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	seen := []message{}
	for time.Now().Before(deadline) {
		got := s.next(time.Until(deadline))
		if match(got) {
			return got, seen
		}
		seen = append(seen, got)
	}
	s.t.Fatal("no matching message before the deadline")
	return nil, nil
}

func (s *socket) waitType(kind string) message {
	s.t.Helper()
	got, _ := s.until(func(m message) bool { return m.kind() == kind })
	return got
}

func (s *socket) flush() []message {
	s.t.Helper()
	nonce := time.Now().UnixNano()
	s.send(map[string]any{"type": "ping", "nonce": nonce})
	_, seen := s.until(func(m message) bool { return m.kind() == "pong" })
	return seen
}

func (s *socket) closed() bool {
	_ = s.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		if _, _, err := s.conn.ReadMessage(); err != nil {
			var timeout interface{ Timeout() bool }
			return !errors.As(err, &timeout) || !timeout.Timeout()
		}
	}
}

func none(t *testing.T, seen []message, bad func(message) bool, what string) {
	t.Helper()
	for _, m := range seen {
		if bad(m) {
			t.Fatalf("%s: %v", what, m)
		}
	}
}

func bearerFor(t *testing.T, s *apitest.Server, userID string) string {
	t.Helper()
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	access, err := signer.Mint(userID, sid, "access", expires)
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := signer.Mint(userID, sid, "refresh", expires)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Database.CreateNamedRefreshSession(context.Background(), security.HashToken(sid), security.HashToken(refresh), userID, "test", expires); err != nil {
		t.Fatal(err)
	}
	return access
}

func service(t *testing.T, s *apitest.Server, query string, args ...any) {
	t.Helper()
	err := s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), query, args...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
