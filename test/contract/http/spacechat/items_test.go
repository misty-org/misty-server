package spacechat

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestSearchAcrossSpacesFindsOnlyWhatThePersonCanSee(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	postSpaceMessage(ana, space, "the lantern is lit")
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
	if len(kinds) != 1 || !kinds["message"] {
		t.Fatalf("search found %+v", found)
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
