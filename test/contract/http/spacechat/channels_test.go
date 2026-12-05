package spacechat

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func everyoneRole(t *testing.T, p *apitest.Person, space string) string {
	t.Helper()
	for _, item := range roles(p, space) {
		if item.IsDefault {
			return item.ID
		}
	}
	t.Fatal("no default role")
	return ""
}

func TestAChannelIsCreatedRenamedAndDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	created := newChannel(ana, space, map[string]any{"title": "general"})
	voice := newChannel(ana, space, map[string]any{"title": "lounge", "voice": true, "participants": []map[string]string{{"kind": "user", "user_id": ben.ID}}})
	if !voice.Voice || created.Voice {
		t.Fatalf("voice flags %+v %+v", created, voice)
	}
	list, _ := channels(ben, space)
	if !hasChannel(list, created.ID) || !hasChannel(list, voice.ID) {
		t.Fatalf("a member misses the channels: %+v", list)
	}
	var renamed conversation
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/conversations/"+created.ID, map[string]string{"title": "harbor-talk"}).
		Want(http.StatusOK).Decode(&renamed)
	if renamed.Title != "harbor-talk" {
		t.Fatalf("rename gave %+v", renamed)
	}
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/conversations/"+created.ID, map[string]string{"title": " "}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+created.ID, map[string]string{"title": "x"}).Want(http.StatusMethodNotAllowed)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/conversations/"+voice.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/conversations/"+created.ID, nil).Want(http.StatusNoContent)
	list, _ = channels(ben, space)
	if hasChannel(list, created.ID) || hasChannel(list, voice.ID) {
		t.Fatal("deleted channels are still listed")
	}
}

func TestAChannelNeedsAValidTitleAndKnownRoles(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations", map[string]any{"title": ""}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations", map[string]any{"title": strings.Repeat("c", 81)}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations",
		map[string]any{"title": "general", "overwrites": []map[string]any{{"role_id": "role_missing", "deny": []string{"messages.read"}}}}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations",
		map[string]any{"title": "general", "overwrites": []map[string]any{{"role_id": "x", "allow": []string{"space.delete"}}}}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations", map[string]any{"title": "general", "category_id": "category_missing"}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/dm", map[string]any{"user_id": ana.ID}).Want(http.StatusGone)
}

func TestAMemberWithoutChannelPermissionCannotManageChannels(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	created := newChannel(ana, space, map[string]any{"title": "general"})
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations", nil))
	for _, p := range []*apitest.Person{ben, eve} {
		refused(t, p.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations", map[string]any{"title": "mine"}))
		refused(t, p.Do(http.MethodPatch, "/v1/spaces/"+space+"/conversations/"+created.ID, map[string]string{"title": "mine"}))
		refused(t, p.Do(http.MethodDelete, "/v1/spaces/"+space+"/conversations/"+created.ID, nil))
		refused(t, p.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+created.ID+"/overwrites", map[string]any{"overwrites": []any{}}))
		refused(t, p.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+created.ID+"/place", map[string]any{}))
		refused(t, p.Do(http.MethodPost, "/v1/spaces/"+space+"/categories", map[string]string{"name": "Mine"}))
	}
	managers := role(ana, space, "Channel crew", "channels.manage")
	grant(ana, space, ben, managers)
	newChannel(ben, space, map[string]any{"title": "bens"})
}

func TestAPrivateChannelIsHiddenFromMembersWithoutAccess(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	everyone := everyoneRole(t, ana, space)
	crew := role(ana, space, "Crew")
	grant(ana, space, ben, crew)
	private := newChannel(ana, space, map[string]any{"title": "crew-only", "overwrites": []map[string]any{
		{"role_id": everyone, "deny": []string{"messages.read"}},
		{"role_id": crew, "allow": []string{"messages.read"}},
	}})
	secret := postIn(ana, space, private.ID, "the crew meets at dawn")
	list, _ := channels(cat, space)
	if hasChannel(list, private.ID) {
		t.Fatal("a member without access sees the private channel")
	}
	list, _ = channels(ben, space)
	if !hasChannel(list, private.ID) {
		t.Fatal("a crew member cannot see the private channel")
	}
	refused(t, cat.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations/"+private.ID+"/messages", nil))
	refused(t, cat.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+private.ID+"/messages", says("let me in")))
	refused(t, cat.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+private.ID+"/messages/"+secret.ID+"/reactions/👍", nil))
	refused(t, cat.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations/"+private.ID+"/pins", nil))
	search := cat.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/search?q=dawn", nil).Want(http.StatusOK)
	if strings.Contains(search.Body.String(), secret.ID) {
		t.Fatal("search shows a private channel's message to a member without access")
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations/"+private.ID+"/messages", nil).Want(http.StatusOK)
	var opened conversation
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+private.ID+"/overwrites", map[string]any{"overwrites": []any{}}).
		Want(http.StatusOK).Decode(&opened)
	list, _ = channels(cat, space)
	if !hasChannel(list, private.ID) {
		t.Fatal("removing the overwrites did not open the channel")
	}
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+private.ID+"/overwrites",
		map[string]any{"overwrites": []map[string]any{{"role_id": "role_missing", "deny": []string{"messages.read"}}}}).
		Want(http.StatusBadRequest)
}

func TestCategoriesHoldChannelsInOrder(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	var first, second map[string]any
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/categories", map[string]string{"name": "Docks"}).Want(http.StatusCreated).Decode(&first)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/categories", map[string]string{"name": "Ships"}).Want(http.StatusCreated).Decode(&second)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/categories", map[string]string{"name": ""}).Want(http.StatusBadRequest)
	docks, ships := first["id"].(string), second["id"].(string)
	renamed := ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/categories/"+docks, map[string]any{"name": "Piers"}).Want(http.StatusOK).Map()
	if renamed["name"] != "Piers" {
		t.Fatalf("rename gave %v", renamed)
	}
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/categories/"+docks, map[string]any{"after_id": ships}).Want(http.StatusOK)
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/categories/"+docks, map[string]any{"name": " "}).Want(http.StatusBadRequest)
	refused(t, ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/categories/category_missing", map[string]any{"name": "Gone"}))
	inDocks := newChannel(ana, space, map[string]any{"title": "pier-one", "category_id": docks})
	loose := newChannel(ana, space, map[string]any{"title": "loose"})
	var placed conversation
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+loose.ID+"/place", map[string]any{"category_id": docks, "after_id": inDocks.ID}).
		Want(http.StatusOK).Decode(&placed)
	if placed.CategoryID == nil || *placed.CategoryID != docks {
		t.Fatalf("placing gave %+v", placed)
	}
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+loose.ID+"/place", map[string]any{"category_id": "category_missing"}).
		Want(http.StatusBadRequest)
	_, categories := channels(ana, space)
	if len(categories) != 3 {
		t.Fatalf("categories %+v", categories)
	}
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/categories/"+docks, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/categories/"+docks, nil).Want(http.StatusNotFound)
	list, categories := channels(ana, space)
	if len(categories) != 2 || !hasChannel(list, loose.ID) || !hasChannel(list, inDocks.ID) {
		t.Fatalf("deleting a category lost its channels: %+v %+v", list, categories)
	}
}

func TestGroupDirectToolsDoNotApplyToAChannel(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	created := newChannel(ana, space, map[string]any{"title": "general"})
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+created.ID+"/members", map[string]any{"user_ids": []string{ben.ID}}).
		Want(http.StatusBadRequest)
	if code := ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/conversations/"+created.ID+"/members/me", nil).Code; code < 400 || code >= 500 {
		t.Fatalf("leaving a channel as if it were a group gave %d", code)
	}
	if code := ana.Do(http.MethodPut, "/v1/spaces/"+space+"/conversations/"+created.ID+"/agents/agent_missing", map[string]string{"name": "Scout"}).Code; code < 400 || code >= 500 {
		t.Fatalf("adding a missing agent gave %d", code)
	}
	if code := ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/conversations/"+created.ID+"/agents/agent_missing", nil).Code; code < 400 || code >= 500 {
		t.Fatalf("removing a missing agent gave %d", code)
	}
}
