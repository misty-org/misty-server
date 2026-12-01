package people

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestADirectMessageOpensOnlyBetweenFriends(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	ana.Do(http.MethodPost, "/v1/dms", map[string]string{"user_id": ben.ID}).Want(http.StatusForbidden)
	befriend(t, ana, ben)
	var first, again direct
	ana.Do(http.MethodPost, "/v1/dms", map[string]string{"user_id": ben.ID}).Want(http.StatusOK).Decode(&first)
	ben.Do(http.MethodPost, "/v1/dms", map[string]any{"user_ids": []string{ana.ID}}).Want(http.StatusOK).Decode(&again)
	if first.ID == "" || first.ID != again.ID {
		t.Fatalf("a pair has two direct messages: %q and %q", first.ID, again.ID)
	}
	if first.Kind == "group" || len(first.Members) != 2 {
		t.Fatalf("pair direct message %+v", first)
	}
	var mine struct {
		DMs []direct `json:"dms"`
	}
	ben.Do(http.MethodGet, "/v1/dms", nil).Want(http.StatusOK).Decode(&mine)
	if len(mine.DMs) != 1 || mine.DMs[0].ID != first.ID {
		t.Fatalf("ben's direct messages %+v", mine.DMs)
	}
	cai.Do(http.MethodGet, "/v1/dms/"+first.ID, nil).Want(http.StatusNotFound)
	refused(t, cai.Do(http.MethodPatch, "/v1/dms/"+first.ID, map[string]string{"name": "Taken"}), "a stranger renaming a DM")
	refused(t, cai.Do(http.MethodDelete, "/v1/dms/"+first.ID, nil), "a stranger deleting a DM")
	refused(t, cai.Do(http.MethodPost, "/v1/dms/"+first.ID+"/members", map[string]any{"user_ids": []string{cai.ID}}), "a stranger joining a DM")
	ana.Do(http.MethodPost, "/v1/dms", map[string]string{"user_id": ana.ID}).Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodGet, "/v1/dms", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/dms", map[string]string{"user_id": ben.ID}).Want(http.StatusUnauthorized)
}

func TestAPairDirectMessageCanBeDeletedButNotRenamedOrLeft(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	ana.Do(http.MethodPatch, "/v1/dms/"+dm.ID, map[string]string{"name": "Us"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodDelete, "/v1/dms/"+dm.ID+"/members/me", nil).Want(http.StatusBadRequest)
	ben.Do(http.MethodDelete, "/v1/dms/"+dm.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, "/v1/dms/"+dm.ID, nil).Want(http.StatusNotFound)
	reopened := openDirect(t, ana, ben)
	if reopened.ID == dm.ID {
		t.Fatal("a deleted direct message came back")
	}
}

func TestAGroupDirectMessageNeedsFriendsAndAtLeastTwoOthers(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	ana.Do(http.MethodPost, "/v1/dms", map[string]any{"user_ids": []string{ben.ID, cai.ID}}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/dms", map[string]any{"user_ids": []string{ben.ID, ana.ID}}).Want(http.StatusBadRequest)
	befriend(t, ana, cai)
	group := openDirect(t, ana, ben, cai)
	if group.Kind != "group" || len(group.Members) != 3 {
		t.Fatalf("group direct message %+v", group)
	}
	ana.Do(http.MethodDelete, "/v1/dms/"+group.ID, nil).Want(http.StatusBadRequest)
}

func TestAGroupDirectMessageCanBeRenamedJoinedAndLeft(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai, dee := s.Person("ana"), s.Person("ben"), s.Person("cai"), s.Person("dee")
	befriend(t, ana, ben)
	befriend(t, ana, cai)
	group := openDirect(t, ana, ben, cai)
	var renamed direct
	ben.Do(http.MethodPatch, "/v1/dms/"+group.ID, map[string]string{"name": "Weekend plans"}).Want(http.StatusOK).Decode(&renamed)
	if renamed.Name != "Weekend plans" {
		t.Fatalf("renamed %+v", renamed)
	}
	ben.Do(http.MethodPost, "/v1/dms/"+group.ID+"/members", map[string]any{"user_ids": []string{dee.ID}}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/dms/"+group.ID+"/members", map[string]any{"user_ids": []string{}}).Want(http.StatusBadRequest)
	befriend(t, ana, dee)
	var grown direct
	ana.Do(http.MethodPost, "/v1/dms/"+group.ID+"/members", map[string]any{"user_ids": []string{dee.ID, ben.ID}}).Want(http.StatusOK).Decode(&grown)
	if grown.ID != group.ID || len(grown.Members) != 4 {
		t.Fatalf("group after adding %+v", grown)
	}
	dee.Do(http.MethodGet, "/v1/dms/"+group.ID, nil).Want(http.StatusOK)
	ana.Do(http.MethodDelete, "/v1/dms/"+group.ID+"/members/me", nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, "/v1/dms/"+group.ID, nil).Want(http.StatusNotFound)
	var left direct
	ben.Do(http.MethodGet, "/v1/dms/"+group.ID, nil).Want(http.StatusOK).Decode(&left)
	if len(left.Members) != 3 || listed(left.Members, ana.ID) {
		t.Fatalf("group after ana left %+v", left)
	}
	ben.Do(http.MethodPatch, "/v1/dms/"+group.ID, map[string]string{"name": "  "}).Want(http.StatusOK)
	ana.Do(http.MethodDelete, "/v1/dms/"+group.ID+"/members/me", nil).Want(http.StatusNotFound)
}

func TestTheLastPersonLeavingAGroupDirectMessageEndsIt(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	befriend(t, ana, cai)
	group := openDirect(t, ana, ben, cai)
	for _, person := range []*apitest.Person{ben, cai, ana} {
		person.Do(http.MethodDelete, "/v1/dms/"+group.ID+"/members/me", nil).Want(http.StatusNoContent)
	}
	ana.Do(http.MethodGet, "/v1/dms/"+group.ID, nil).Want(http.StatusNotFound)
}

func TestAddingSomeoneToAPairDirectMessageStartsANewGroup(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	befriend(t, ana, cai)
	pair := openDirect(t, ana, ben)
	var group direct
	ana.Do(http.MethodPost, "/v1/dms/"+pair.ID+"/members", map[string]any{"user_ids": []string{cai.ID}}).Want(http.StatusOK).Decode(&group)
	if group.ID == pair.ID || group.Kind != "group" || len(group.Members) != 3 {
		t.Fatalf("adding to a pair gave %+v", group)
	}
	ben.Do(http.MethodGet, "/v1/dms/"+pair.ID, nil).Want(http.StatusOK)
	var same direct
	ana.Do(http.MethodPost, "/v1/dms/"+pair.ID+"/members", map[string]any{"user_ids": []string{ben.ID}}).Want(http.StatusOK).Decode(&same)
	if same.ID != pair.ID {
		t.Fatal("adding someone already there started a new conversation")
	}
}

func TestANonMemberCannotReachADirectMessagesAttachments(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	refused(t, cai.Do(http.MethodGet, "/v1/dms/"+dm.ID+"/attachments/00000000-0000-0000-0000-000000000000/download", nil), "a stranger downloading a DM attachment")
	refused(t, cai.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/attachments/uploads", map[string]any{"name": "a.txt", "byte_size": 3, "mime_type": "text/plain"}), "a stranger uploading into a DM")
	s.Anonymous().Do(http.MethodGet, "/v1/dms/"+dm.ID+"/attachments/00000000-0000-0000-0000-000000000000/download", nil).Want(http.StatusUnauthorized)
}
