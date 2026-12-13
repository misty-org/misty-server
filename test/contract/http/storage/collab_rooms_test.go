package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAMemberChangesARoomOverHTTPAndAnotherReadsIt(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	path := roomPath(space, "board:plan")
	response := collabCall(service, http.MethodPost, path, accessToken(t, ana), "application/octet-stream", textUpdate(t, "content", "hello room"))
	if response.Code != http.StatusNoContent {
		t.Fatalf("change = %d %s", response.Code, response.Body.String())
	}
	if got := roomText(t, service, accessToken(t, ben), space, "board:plan", "content"); got != "hello room" {
		t.Fatalf("ben reads %q", got)
	}
	asJSON := collabCall(service, http.MethodGet, path+"?as=json", accessToken(t, ben), "", nil)
	if asJSON.Code != http.StatusOK || !strings.Contains(asJSON.Body.String(), "hello room") {
		t.Fatalf("as json = %d %s", asJSON.Code, asJSON.Body.String())
	}
	escaped := roomPath(space, url.PathEscape("board plan/two"))
	response = collabCall(service, http.MethodPost, escaped, accessToken(t, ana), "application/octet-stream", textUpdate(t, "content", "spaced"))
	if response.Code != http.StatusNoContent {
		t.Fatalf("change an escaped key = %d %s", response.Code, response.Body.String())
	}
}

func TestARoomRefusesWhoeverMayNotReachIt(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	token := accessToken(t, ana)
	path := roomPath(space, "board:plan")
	update := textUpdate(t, "content", "private")
	if code := collabCall(service, http.MethodPost, path, token, "application/octet-stream", update).Code; code != http.StatusNoContent {
		t.Fatalf("change = %d", code)
	}
	for _, check := range []struct {
		name         string
		method, path string
		token, kind  string
		body         []byte
		want         int
	}{
		{"no token reads", http.MethodGet, path, "", "", nil, http.StatusUnauthorized},
		{"a forged token reads", http.MethodGet, path, "not-a-token", "", nil, http.StatusUnauthorized},
		{"a stranger reads", http.MethodGet, path, accessToken(t, eve), "", nil, http.StatusForbidden},
		{"a stranger changes", http.MethodPost, path, accessToken(t, eve), "application/octet-stream", update, http.StatusForbidden},
		{"a missing Space", http.MethodGet, roomPath("space_00000000-0000-0000-0000-000000000000", "board:plan"), token, "", nil, http.StatusNotFound},
		{"a room never made", http.MethodGet, roomPath(space, "board:none"), token, "", nil, http.StatusNotFound},
		{"an unknown format", http.MethodGet, path + "?as=xml", token, "", nil, http.StatusBadRequest},
		{"a control character", http.MethodGet, roomPath(space, "bad%01key"), token, "", nil, http.StatusBadRequest},
		{"a control character changes", http.MethodPost, roomPath(space, "bad%01key"), token, "application/octet-stream", update, http.StatusBadRequest},
		{"JSON instead of an update", http.MethodPost, path, token, "application/json", update, http.StatusUnsupportedMediaType},
		{"an unreadable update", http.MethodPost, path, token, "application/octet-stream", []byte{0xff, 0xff, 0xff}, http.StatusBadRequest},
		{"unreadable options", http.MethodPost, path + "?options=" + url.QueryEscape("{"), token, "application/octet-stream", update, http.StatusBadRequest},
		{"other options", http.MethodPost, path + "?options=" + url.QueryEscape(`{"history":true}`), token, "application/octet-stream", update, http.StatusConflict},
		{"a file room over no artifact", http.MethodPost, roomPath(space, "file:none") + "?options=" + url.QueryEscape(`{"file":"`+newArtifactID()+`"}`), token, "application/octet-stream", update, http.StatusNotFound},
	} {
		if got := collabCall(service, check.method, check.path, check.token, check.kind, check.body); got.Code != check.want {
			t.Errorf("%s = %d %s, want %d", check.name, got.Code, got.Body.String(), check.want)
		}
	}
}

func TestARoomRefusesAnUpdatePastTheFrameLimit(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	huge := make([]byte, 12*1024*1024+1)
	got := collabCall(service, http.MethodPost, roomPath(space, "board:big"), accessToken(t, ana), "application/octet-stream", huge)
	if got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a huge update = %d", got.Code)
	}
}

func TestCollabAnswersPreflightAndAsksForAnUpgrade(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	preflight := collabCall(service, http.MethodOptions, "/v1/collab/rooms/x/y", "", "", nil)
	if preflight.Code != http.StatusNoContent || preflight.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight = %d %v", preflight.Code, preflight.Header())
	}
	plain := collabCall(service, http.MethodGet, "/v1/collab", "", "", nil)
	if plain.Code != http.StatusUpgradeRequired {
		t.Fatalf("a plain GET = %d", plain.Code)
	}
	health := collabCall(service, http.MethodGet, "/health", "", "", nil)
	if health.Code != http.StatusOK {
		t.Fatalf("health = %d", health.Code)
	}
}

func TestARoomTicketHoldsOnlyWithItsKeyAndALiveSession(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	token := accessToken(t, ana)
	path := roomPath(space, "board:plan")
	if code := collabCall(service, http.MethodPost, path, token, "application/octet-stream", textUpdate(t, "content", "bound")).Code; code != http.StatusNoContent {
		t.Fatalf("change = %d", code)
	}
	proven := func(key *testkit.ProofKey) int {
		request := httptest.NewRequest(http.MethodGet, path, http.NoBody)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("DPoP", key.Proof(http.MethodGet, path, token))
		recorder := httptest.NewRecorder()
		service.Router.ServeHTTP(recorder, request)
		return recorder.Code
	}
	if code := proven(ana.Key); code != http.StatusOK {
		t.Fatalf("the ticket with its own key's proof = %d", code)
	}
	if code := proven(testkit.NewProofKey()); code != http.StatusUnauthorized {
		t.Fatalf("the ticket with another key's proof = %d", code)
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
	if code := collabCall(service, http.MethodGet, path, token, "", nil).Code; code != http.StatusUnauthorized {
		t.Fatalf("a ticket from a session that ended = %d", code)
	}
}
