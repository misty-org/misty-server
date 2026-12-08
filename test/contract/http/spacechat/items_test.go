package spacechat

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestItemVisibilityNeedsAKnownKindAndValue(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	created := newNote(ana, space, map[string]any{"title": "Log"})
	path := "/v1/spaces/" + space + "/items/note/" + created.ID + "/visibility"
	ana.Do(http.MethodPut, path, map[string]string{"visibility": "secret"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/items/spaceship/"+created.ID+"/visibility", map[string]string{"visibility": "public"}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path, "{").Want(http.StatusBadRequest)
	refused(t, eve.Do(http.MethodPut, path, map[string]string{"visibility": "public"}))
	got := ana.Do(http.MethodPut, path, map[string]string{"visibility": "private"}).Want(http.StatusOK).Map()
	if got["visibility"] != "private" || got["kind"] != "note" || got["id"] != created.ID {
		t.Fatalf("visibility gave %v", got)
	}
}

func TestPersonalItemStateIsKeptPerPerson(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	path := "/v1/spaces/" + space + "/item-state"
	favorite := true
	got := ana.Do(http.MethodPatch, path, map[string]any{"item_key": "note:abc", "favorite": favorite}).Want(http.StatusOK).Map()
	if got["item_key"] != "note:abc" || got["favorite"] != true {
		t.Fatalf("item state %v", got)
	}
	ana.Do(http.MethodPatch, path, map[string]any{"item_key": "chat:general", "opened": true}).Want(http.StatusOK)
	var mine, theirs struct {
		Items []map[string]any `json:"items"`
	}
	ana.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&mine)
	ben.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&theirs)
	if len(mine.Items) != 2 || len(theirs.Items) != 0 {
		t.Fatalf("ana has %v, ben has %v", mine.Items, theirs.Items)
	}
	ana.Do(http.MethodPatch, path, map[string]any{"item_key": "spaceship:1", "favorite": true}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, path, map[string]any{"item_key": "note:abc"}).Want(http.StatusBadRequest)
	refused(t, eve.Do(http.MethodGet, path, nil))
	refused(t, eve.Do(http.MethodPatch, path, map[string]any{"item_key": "note:abc", "opened": true}))
}

func TestSearchAcrossSpacesFindsOnlyWhatThePersonCanSee(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	postSpaceMessage(ana, space, "the lantern is lit")
	newNote(ana, space, map[string]any{"title": "Lantern care", "markdown": "Trim the lantern wick."})
	var found struct {
		Results []struct {
			Kind    string `json:"kind"`
			SpaceID string `json:"space_id"`
		} `json:"results"`
	}
	ana.Do(http.MethodGet, "/v1/search?q=lantern", nil).Want(http.StatusOK).Decode(&found)
	kinds := map[string]bool{}
	for _, hit := range found.Results {
		kinds[hit.Kind] = true
	}
	if !kinds["note"] || !kinds["message"] {
		t.Fatalf("search found %+v", found)
	}
	ana.Do(http.MethodGet, "/v1/search?q=lantern&kinds=notes&space_id="+space+"&limit=5", nil).Want(http.StatusOK).Decode(&found)
	for _, hit := range found.Results {
		if hit.Kind != "note" {
			t.Fatalf("a notes-only search returned %q", hit.Kind)
		}
	}
	ana.Do(http.MethodGet, "/v1/search?q=lantern&kinds=messages", nil).Want(http.StatusOK)
	ana.Do(http.MethodGet, "/v1/search?q=lantern&kinds=spaceships", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/search?q=", nil).Want(http.StatusBadRequest)
	eve.Do(http.MethodGet, "/v1/search?q=lantern", nil).Want(http.StatusOK).Decode(&found)
	if len(found.Results) != 0 {
		t.Fatalf("a stranger found %+v", found)
	}
	refused(t, eve.Do(http.MethodGet, "/v1/search?q=lantern&space_id="+space, nil))
	s.Anonymous().Do(http.MethodGet, "/v1/search?q=lantern", nil).Want(http.StatusUnauthorized)
}

func TestSpacePeopleListsWhoSharesASpace(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	var people struct {
		People []struct {
			ID string `json:"user_id"`
		} `json:"people"`
	}
	ana.Do(http.MethodGet, "/v1/me/space-people", nil).Want(http.StatusOK).Decode(&people)
	if len(people.People) != 1 || people.People[0].ID != ben.ID {
		t.Fatalf("ana's people %+v", people)
	}
	eve.Do(http.MethodGet, "/v1/me/space-people", nil).Want(http.StatusOK).Decode(&people)
	if len(people.People) != 0 {
		t.Fatalf("a stranger's people %+v", people)
	}
	s.Anonymous().Do(http.MethodGet, "/v1/me/space-people", nil).Want(http.StatusUnauthorized)
}
