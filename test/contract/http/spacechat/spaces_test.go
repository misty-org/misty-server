package spacechat

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestASpaceIsCreatedReadRenamedAndListed(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	got := ana.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK).Map()
	if got["name"] != "Harbor" || got["role"] != "owner" {
		t.Fatalf("read back %v", got)
	}
	renamed := ana.Do(http.MethodPatch, "/v1/spaces/"+space, map[string]string{"name": "Lighthouse"}).Want(http.StatusOK).Map()
	if renamed["name"] != "Lighthouse" {
		t.Fatalf("rename gave %v", renamed)
	}
	var list struct {
		Spaces []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"spaces"`
		Invitations  []any          `json:"invitations"`
		OwnerStorage map[string]any `json:"owner_storage"`
	}
	ana.Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusOK).Decode(&list)
	found := false
	for _, item := range list.Spaces {
		found = found || (item.ID == space && item.Name == "Lighthouse")
	}
	if !found || list.OwnerStorage == nil {
		t.Fatalf("the list misses the renamed Space: %+v", list)
	}
}

func TestARepeatedIdempotencyKeyCreatesOneSpace(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	key := apitest.Key()
	first := ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Once"}, key).Want(http.StatusCreated).Map()
	second := ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Once"}, key).Want(http.StatusCreated).Map()
	firstID := first["space"].(map[string]any)["id"]
	if second["space"].(map[string]any)["id"] != firstID {
		t.Fatalf("a repeated key made a second Space: %v then %v", first, second)
	}
	ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Other"}, key).Want(http.StatusConflict)
	ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Long"}, apitest.Header{"Idempotency-Key": strings.Repeat("k", 201)}).
		Want(http.StatusBadRequest)
}

func TestASpaceNeedsAValidName(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "   "}, apitest.Key()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": strings.Repeat("n", 65)}, apitest.Key()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces", "{not json", apitest.Key()).Want(http.StatusBadRequest)
	space := ana.Space("Harbor")
	ana.Do(http.MethodPatch, "/v1/spaces/"+space, map[string]string{"name": ""}).Want(http.StatusBadRequest)
}

func TestSpacesNeedASignedInPersonAndTheCSRFHeader(t *testing.T) {
	s := apitest.Start(t)
	ana, nobody := s.Person("ana"), s.Anonymous()
	space := ana.Space("Harbor")
	nobody.Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Mine"}, apitest.Key()).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Forged"}, apitest.Key(), apitest.Header{"X-Misty-CSRF": ""}).
		Want(http.StatusForbidden)
	ana.Do(http.MethodPatch, "/v1/spaces/"+space, map[string]string{"name": "Forged"}, apitest.Header{"Origin": "https://evil.example"}).
		Want(http.StatusForbidden)
	ana.Do(http.MethodPut, "/v1/spaces", nil).Want(http.StatusMethodNotAllowed)
}

func TestAStrangerCannotReadRenameOrDeleteAnotherPersonsSpace(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space, nil))
	refused(t, eve.Do(http.MethodPatch, "/v1/spaces/"+space, map[string]string{"name": "Mine"}))
	refused(t, eve.Do(http.MethodDelete, "/v1/spaces/"+space, map[string]string{"confirmation": "Harbor"}))
	ana.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK)
}

func TestOnlyTheOwnerDeletesASpaceAfterTypingItsName(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space, map[string]string{"confirmation": "Harbor"}))
	ana.Do(http.MethodDelete, "/v1/spaces/"+space, map[string]string{"confirmation": "harbor"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space, map[string]string{"confirmation": "Harbor"}).Want(http.StatusNoContent)
	refused(t, ana.Do(http.MethodGet, "/v1/spaces/"+space, nil))
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
}

func TestANewAccountHasNoSpaceUntilItMakesOne(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	var list struct {
		Spaces []map[string]any `json:"spaces"`
	}
	ana.Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusOK).Decode(&list)
	if len(list.Spaces) != 0 {
		t.Fatalf("a new account came with Spaces: %+v", list.Spaces)
	}
	space := ana.Space("Harbor")
	ana.Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusOK).Decode(&list)
	if len(list.Spaces) != 1 || list.Spaces[0]["id"] != space {
		t.Fatalf("Spaces after making one = %+v", list.Spaces)
	}
	for _, gone := range []string{"is_default", "kind"} {
		if _, ok := list.Spaces[0][gone]; ok {
			t.Fatalf("a Space still carries %q: %+v", gone, list.Spaces[0])
		}
	}
}
