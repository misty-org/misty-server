package spacechat

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type route struct{ method, path string }

func spaceRoutes(space string) []route {
	sp := "/v1/spaces/" + space
	conv := sp + "/conversations/space_conversation_x"
	note := sp + "/notes/note_x"
	integration := sp + "/integrations/int_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	return []route{
		{http.MethodGet, "/v1/spaces"}, {http.MethodPost, "/v1/spaces"},
		{http.MethodGet, sp}, {http.MethodPatch, sp}, {http.MethodDelete, sp},
		{http.MethodGet, sp + "/members"}, {http.MethodDelete, sp + "/members/user_x"},
		{http.MethodPut, sp + "/members/user_x/roles"}, {http.MethodGet, sp + "/members/user_x/avatar"},
		{http.MethodPost, sp + "/leave"}, {http.MethodPost, sp + "/transfer"},
		{http.MethodGet, sp + "/invitations"}, {http.MethodPost, sp + "/invitations"},
		{http.MethodPost, sp + "/invitations/invite_x/resend"}, {http.MethodDelete, sp + "/invitations/invite_x"},
		{http.MethodPost, "/v1/spaces/invitations/invite_x/accept"},
		{http.MethodGet, sp + "/roles"}, {http.MethodPost, sp + "/roles"}, {http.MethodPut, sp + "/roles/order"},
		{http.MethodPatch, sp + "/roles/role_x"}, {http.MethodDelete, sp + "/roles/role_x"},
		{http.MethodGet, sp + "/integrations"}, {http.MethodPost, sp + "/integrations"},
		{http.MethodPatch, integration}, {http.MethodDelete, integration}, {http.MethodPost, integration + "/token"},
		{http.MethodGet, sp + "/conversations"}, {http.MethodPost, sp + "/conversations"},
		{http.MethodPatch, conv}, {http.MethodDelete, conv}, {http.MethodPut, conv + "/overwrites"}, {http.MethodPut, conv + "/place"},
		{http.MethodGet, conv + "/messages"}, {http.MethodPost, conv + "/messages"},
		{http.MethodPut, conv + "/messages/msg_x"}, {http.MethodDelete, conv + "/messages/msg_x"},
		{http.MethodPut, conv + "/messages/msg_x/reactions/x"}, {http.MethodPut, conv + "/messages/msg_x/pin"},
		{http.MethodGet, conv + "/pins"}, {http.MethodPost, conv + "/read"},
		{http.MethodPost, conv + "/members"}, {http.MethodDelete, conv + "/members/me"},
		{http.MethodPut, conv + "/agents/agent_x"}, {http.MethodDelete, conv + "/agents/agent_x"},
		{http.MethodPost, sp + "/categories"}, {http.MethodPatch, sp + "/categories/cat_x"}, {http.MethodDelete, sp + "/categories/cat_x"},
		{http.MethodGet, sp + "/messages"}, {http.MethodPost, sp + "/messages"}, {http.MethodGet, sp + "/messages/search?q=x"},
		{http.MethodPut, sp + "/messages/msg_x"}, {http.MethodDelete, sp + "/messages/msg_x"},
		{http.MethodPut, sp + "/messages/msg_x/reactions/x"}, {http.MethodPut, sp + "/messages/msg_x/pin"},
		{http.MethodGet, sp + "/pins"}, {http.MethodPost, sp + "/read"},
		{http.MethodGet, sp + "/threads"}, {http.MethodGet, sp + "/messages/msg_x/replies"}, {http.MethodPost, sp + "/messages/msg_x/thread/read"},
		{http.MethodGet, sp + "/avatar"}, {http.MethodPut, sp + "/avatar"}, {http.MethodPut, sp + "/avatar/decoration"},
		{http.MethodGet, sp + "/boosts"}, {http.MethodGet, sp + "/nodes"}, {http.MethodDelete, sp + "/nodes/node_x"},
		{http.MethodPost, sp + "/nodes/node_x/resolve"},
		{http.MethodGet, sp + "/notes"}, {http.MethodPost, sp + "/notes"}, {http.MethodGet, note}, {http.MethodPatch, note},
		{http.MethodDelete, note}, {http.MethodPatch, note + "/metadata"}, {http.MethodPut, note + "/content"},
		{http.MethodGet, note + "/backlinks"},
		{http.MethodPut, sp + "/items/note/note_x/visibility"},
		{http.MethodGet, sp + "/item-state"}, {http.MethodPatch, sp + "/item-state"},
		{http.MethodGet, "/v1/me/space-people"}, {http.MethodGet, "/v1/search?q=x"},
		{http.MethodPost, "/v1/space-invitations/some-token"},
	}
}

func TestEverySpaceRouteNeedsASignedInPerson(t *testing.T) {
	s := apitest.Start(t)
	ana, nobody := s.Person("ana"), s.Anonymous()
	space := ana.Space("Harbor")
	for _, r := range spaceRoutes(space) {
		if code := nobody.Do(r.method, r.path, map[string]string{}).Code; code != http.StatusUnauthorized {
			t.Errorf("%s %s signed out gave %d, want 401", r.method, r.path, code)
		}
	}
}

func TestEveryWritingSpaceRouteRefusesAForgedRequest(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	for _, r := range spaceRoutes(space) {
		if r.method == http.MethodGet {
			continue
		}
		if code := ana.Do(r.method, r.path, map[string]string{}, apitest.Header{"Origin": "https://evil.example"}).Code; code != http.StatusForbidden {
			t.Errorf("%s %s from a foreign origin gave %d, want 403", r.method, r.path, code)
		}
		if code := ana.Do(r.method, r.path, map[string]string{}, apitest.Header{"X-Misty-CSRF": ""}).Code; code != http.StatusForbidden {
			t.Errorf("%s %s without the CSRF header gave %d, want 403", r.method, r.path, code)
		}
	}
}

func TestEverySpaceRouteThatReadsABodyRefusesBrokenJSON(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	skip := map[string]bool{"/avatar": true, "/reactions/x": true, "/pin": true, "/leave": true, "/resend": true,
		"/accept": true, "/token": true, "/members/me": true}
	for _, r := range spaceRoutes(space) {
		if r.method == http.MethodGet || (r.method == http.MethodDelete && !strings.HasSuffix(r.path, space)) {
			continue
		}
		skipped := false
		for suffix := range skip {
			skipped = skipped || strings.HasSuffix(r.path, suffix)
		}
		if skipped || strings.Contains(r.path, "/agents/") && r.method == http.MethodDelete {
			continue
		}
		if code := ana.Do(r.method, r.path, "{broken").Code; code != http.StatusBadRequest {
			t.Errorf("%s %s with broken JSON gave %d, want 400", r.method, r.path, code)
		}
	}
}
