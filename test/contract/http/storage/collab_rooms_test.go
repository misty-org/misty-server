package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestCollabAnswersPreflightAndAsksForAnUpgrade(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	preflight := collabCall(service, http.MethodOptions, "/v1/collab/x")
	if preflight.Code != http.StatusNoContent || preflight.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight = %d %v", preflight.Code, preflight.Header())
	}
	plain := collabCall(service, http.MethodGet, "/v1/collab")
	if plain.Code != http.StatusUpgradeRequired {
		t.Fatalf("a plain GET = %d", plain.Code)
	}
	health := collabCall(service, http.MethodGet, "/health")
	if health.Code != http.StatusOK {
		t.Fatalf("health = %d", health.Code)
	}
}

func TestARoomTicketHoldsOnlyWithItsKeyAndALiveSession(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana := s.Person("ana")
	space := ana.Space("Studio")
	token := accessToken(t, ana)
	open := map[string]any{"space": space, "key": "board:plan"}
	proven := func(key *testkit.ProofKey) *websocket.Conn {
		header := http.Header{}
		header.Set("DPoP", key.Proof(http.MethodGet, "/v1/collab", token))
		return dialRoomWith(t, server, token, header)
	}
	conn := proven(ana.Key)
	openRoom(t, conn, open)
	closeRoom(conn)
	if code, _ := refusedRoom(t, proven(testkit.NewProofKey()), open); code != wire.CloseUnauthorized {
		t.Fatalf("the ticket with another key's proof closed with %d", code)
	}
	var listed struct {
		Sessions []db.AccountSession `json:"sessions"`
	}
	ana.Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusOK).Decode(&listed)
	current := ""
	for _, session := range listed.Sessions {
		if session.Current {
			current = session.ID
		}
	}
	if _, err := s.Database.SignOutAccountSession(context.Background(), ana.ID, current); err != nil || current == "" {
		t.Fatalf("sign out %q: %v", current, err)
	}
	if code, _ := refusedRoom(t, dialRoom(t, server, token), open); code != wire.CloseUnauthorized {
		t.Fatalf("a ticket from a session that ended closed with %d", code)
	}
}
