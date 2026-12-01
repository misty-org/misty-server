package people

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAFriendRequestCanBeAcceptedAndBothSeeTheFriendship(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	if !listed(friendsOf(ana).Outgoing, ben.ID) || !listed(friendsOf(ben).Incoming, ana.ID) {
		t.Fatal("the request is not pending on both sides")
	}
	ben.Do(http.MethodPost, "/v1/friends/requests/"+ana.ID+"/accept", nil).Want(http.StatusNoContent)
	if !listed(friendsOf(ana).Friends, ben.ID) || !listed(friendsOf(ben).Friends, ana.ID) {
		t.Fatal("accepted friends are not listed as friends")
	}
}

func TestOnlyTheOneAskedCanAcceptAFriendRequest(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	ana.Do(http.MethodPost, "/v1/friends/requests/"+ben.ID+"/accept", nil).Want(http.StatusNotFound)
	if listed(friendsOf(ana).Friends, ben.ID) {
		t.Fatal("the sender accepted their own request")
	}
}

func TestRequestingSomeoneWhoAlreadyAskedMakesYouFriends(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	ben.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ana.Username}).Want(http.StatusAccepted)
	if !listed(friendsOf(ben).Friends, ana.ID) {
		t.Fatal("crossed requests did not become a friendship")
	}
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	if !listed(friendsOf(ana).Friends, ben.ID) {
		t.Fatal("a repeated request undid the friendship")
	}
}

func TestAFriendRequestCanBeCancelledOrDeclined(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	ana.Do(http.MethodDelete, "/v1/friends/requests/"+ben.ID, nil).Want(http.StatusNoContent)
	if listed(friendsOf(ben).Incoming, ana.ID) {
		t.Fatal("a cancelled request still waits")
	}
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	ben.Do(http.MethodDelete, "/v1/friends/requests/"+ana.ID, nil).Want(http.StatusNoContent)
	ben.Do(http.MethodPost, "/v1/friends/requests/"+ana.ID+"/accept", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": cai.Username}).Want(http.StatusAccepted)
	ben.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": cai.Username}).Want(http.StatusAccepted)
	cai.Do(http.MethodDelete, "/v1/friends/requests", nil).Want(http.StatusNoContent)
	if list := friendsOf(cai); len(list.Incoming) != 0 {
		t.Fatalf("clearing requests left %d waiting", len(list.Incoming))
	}
}

func TestAFriendRequestToNobodyLooksTheSameAsOneThatWasSent(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": "nobody_by_this_name"}).Want(http.StatusAccepted)
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ana.Username}).Want(http.StatusAccepted)
	if list := friendsOf(ana); len(list.Outgoing) != 0 || len(list.Friends) != 0 {
		t.Fatal("a request to nobody or to oneself was recorded")
	}
}

func TestAFriendRequestNeedsAValidUsername(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": "  "}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": "a_name_that_is_far_too_long_to_be_real"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/friends/requests", "{not json").Want(http.StatusBadRequest)
}

func TestFriendsAndRequestsNeedASignedInPerson(t *testing.T) {
	s := apitest.Start(t)
	ana, nobody := s.Person("ana"), s.Anonymous()
	nobody.Do(http.MethodGet, "/v1/friends", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ana.Username}).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodDelete, "/v1/friends/requests", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPost, "/v1/friends/requests/"+ana.ID+"/accept", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodDelete, "/v1/friends/"+ana.ID, nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPut, "/v1/blocks/"+ana.ID, nil).Want(http.StatusUnauthorized)
}

func TestAFriendRequestWithoutTheCSRFHeaderIsRefused(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username},
		apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username},
		apitest.Header{"Origin": "https://evil.example"}).Want(http.StatusForbidden)
	if listed(friendsOf(ben).Incoming, ana.ID) {
		t.Fatal("a forged request reached ben")
	}
}

func TestUnfriendingEndsTheFriendshipAndTheirDirectMessage(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	ana.Do(http.MethodDelete, "/v1/friends/"+ben.ID, nil).Want(http.StatusNoContent)
	if listed(friendsOf(ben).Friends, ana.ID) {
		t.Fatal("ben still lists ana as a friend")
	}
	ben.Do(http.MethodGet, "/v1/dms/"+dm.ID, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodDelete, "/v1/friends/"+ben.ID, nil).Want(http.StatusNotFound)
}

func TestFriendRequestsFollowTheirPrivacySetting(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	if got := ben.Do(http.MethodGet, "/v1/me/privacy", nil).Want(http.StatusOK).Map()["friend_requests"]; got != "everyone" {
		t.Fatalf("default privacy %v", got)
	}
	ben.Do(http.MethodPut, "/v1/me/privacy", map[string]string{"friend_requests": "anyone_at_all"}).Want(http.StatusBadRequest)
	if got := ben.Do(http.MethodPut, "/v1/me/privacy", map[string]string{"friend_requests": "shared_spaces"}).Want(http.StatusOK).Map()["friend_requests"]; got != "shared_spaces" {
		t.Fatalf("saved privacy %v", got)
	}
	if got := ben.Do(http.MethodGet, "/v1/me/privacy", nil).Want(http.StatusOK).Map()["friend_requests"]; got != "shared_spaces" {
		t.Fatalf("privacy read back %v", got)
	}
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	if listed(friendsOf(ben).Incoming, ana.ID) {
		t.Fatal("a stranger's request got through shared_spaces privacy")
	}
	space := ben.Space("Harbor")
	ben.Invite(space, cai)
	cai.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	if !listed(friendsOf(ben).Incoming, cai.ID) {
		t.Fatal("someone sharing a Space could not ask")
	}
}
