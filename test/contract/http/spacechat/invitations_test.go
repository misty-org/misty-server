package spacechat

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type invitation struct {
	ID           string `json:"id"`
	Link         string `json:"link"`
	InvitedEmail string `json:"invited_email"`
	ByAccount    bool   `json:"by_account"`
}

func invite(owner *apitest.Person, space, email string) invitation {
	var out invitation
	owner.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": email}).
		Want(http.StatusCreated).Decode(&out)
	return out
}

func linkToken(t *testing.T, link string) string {
	t.Helper()
	token, err := url.PathUnescape(strings.TrimPrefix(link, "misty://open/invite/"))
	if err != nil || token == "" || token == link {
		t.Fatalf("the invitation has no link token: %q", link)
	}
	return token
}

func TestAnInvitationByEmailIsListedAcceptedAndMakesAMember(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	sent := invite(ana, space, ben.Email)
	if sent.Link == "" || sent.InvitedEmail != ben.Email {
		t.Fatalf("the invitation came back as %+v", sent)
	}
	var pending struct {
		Invitations []invitation `json:"invitations"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/invitations", nil).Want(http.StatusOK).Decode(&pending)
	if len(pending.Invitations) != 1 || pending.Invitations[0].ID != sent.ID {
		t.Fatalf("pending invitations %+v", pending)
	}
	var incoming struct {
		Invitations []invitation `json:"invitations"`
	}
	ben.Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusOK).Decode(&incoming)
	if len(incoming.Invitations) != 1 || incoming.Invitations[0].ID != sent.ID {
		t.Fatalf("ben does not see the invitation: %+v", incoming)
	}
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
	ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil).Want(http.StatusOK)
	ben.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": ben.Email}).Want(http.StatusConflict)
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil))
}

func TestADeclinedInvitationLeavesThePersonOutside(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	sent := invite(ana, space, ben.Email)
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil))
	ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/maybe", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/decline", nil).Want(http.StatusNoContent)
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil))
}

func TestAnInvitationLinkPreviewsAndJoinsOnce(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, nobody := s.Person("ana"), s.Person("ben"), s.Anonymous()
	space := ana.Space("Harbor")
	token := linkToken(t, invite(ana, space, ben.Email).Link)
	preview := nobody.Do(http.MethodGet, "/v1/space-invitations/"+url.PathEscape(token), nil).Want(http.StatusOK).Map()
	if preview["space_name"] != "Harbor" {
		t.Fatalf("preview %v", preview)
	}
	nobody.Do(http.MethodGet, "/v1/space-invitations/not-a-real-token", nil).Want(http.StatusNotFound)
	nobody.Do(http.MethodPost, "/v1/space-invitations/"+url.PathEscape(token), map[string]bool{"accept": true}).
		Want(http.StatusUnauthorized)
	ben.Do(http.MethodPost, "/v1/space-invitations/"+url.PathEscape(token), map[string]bool{"accept": true}).Want(http.StatusOK)
	ben.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK)
	if code := ben.Do(http.MethodPost, "/v1/space-invitations/"+url.PathEscape(token), map[string]bool{"accept": true}).Code; code < 400 {
		t.Fatalf("a used link worked again: %d", code)
	}
	nobody.Do(http.MethodDelete, "/v1/space-invitations/"+url.PathEscape(token), nil).Want(http.StatusMethodNotAllowed)
}

func TestDecliningByLinkKeepsThePersonOut(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	token := linkToken(t, invite(ana, space, ben.Email).Link)
	ben.Do(http.MethodPost, "/v1/space-invitations/"+url.PathEscape(token), map[string]bool{"accept": false}).
		Want(http.StatusNoContent)
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
}

func TestARevokedInvitationCannotBeUsed(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	sent := invite(ana, space, ben.Email)
	token := linkToken(t, sent.Link)
	refused(t, eve.Do(http.MethodDelete, "/v1/spaces/"+space+"/invitations/"+sent.ID, nil))
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/invitations/"+sent.ID, nil).Want(http.StatusNoContent)
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil))
	if code := ben.Do(http.MethodGet, "/v1/space-invitations/"+url.PathEscape(token), nil).Code; code < 400 {
		t.Fatalf("a revoked link still previews: %d", code)
	}
	if code := ben.Do(http.MethodPost, "/v1/space-invitations/"+url.PathEscape(token), map[string]bool{"accept": true}).Code; code < 400 {
		t.Fatalf("a revoked link still joins: %d", code)
	}
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
	refused(t, ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/invitations/invite_missing", nil))
}

func TestResendingAnInvitationReplacesItsLink(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	sent := invite(ana, space, ben.Email)
	oldToken := linkToken(t, sent.Link)
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations/"+sent.ID+"/resend", nil))
	var again invitation
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations/"+sent.ID+"/resend", nil).Want(http.StatusOK).Decode(&again)
	newToken := linkToken(t, again.Link)
	if newToken == oldToken {
		t.Fatal("resending kept the old link")
	}
	if code := ben.Do(http.MethodGet, "/v1/space-invitations/"+url.PathEscape(oldToken), nil).Code; code < 400 {
		t.Fatalf("the old link still previews: %d", code)
	}
	ben.Do(http.MethodPost, "/v1/space-invitations/"+url.PathEscape(newToken), map[string]bool{"accept": true}).Want(http.StatusOK)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/invitations", nil).Want(http.StatusMethodNotAllowed)
}

func TestOnlySomeoneAllowedMayInvite(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat, eve := s.Person("ana"), s.Person("ben"), s.Person("cat"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": cat.Email}))
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/invitations", nil))
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": cat.Email}))
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space+"/invitations", nil))
	inviters := role(ana, space, "Inviters", "space.invite")
	grant(ana, space, ben, inviters)
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": cat.Email}).Want(http.StatusCreated)
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/invitations", nil).Want(http.StatusOK)
}

func TestAnInvitationNeedsSomeoneToInvite(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": ""}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"user_id": ben.ID}).Want(http.StatusBadRequest)
	if code := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"username": "nobody_by_that_name"}).
		Want(http.StatusNotFound).Map()["code"]; code != "user_not_found" {
		t.Fatalf("an unknown username answered %v", code)
	}
	s.Anonymous().Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": ben.Email}).
		Want(http.StatusUnauthorized)
}

func TestAUsernameIsInvitedByAccountWithoutAnEmailOrLink(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	space := ana.Space("Harbor")
	var sent invitation
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"username": ben.Username}).
		Want(http.StatusCreated).Decode(&sent)
	if !sent.ByAccount || sent.Link != "" || sent.InvitedEmail != "" {
		t.Fatalf("an account invitation carried an email or link: %+v", sent)
	}
	var again invitation
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations/"+sent.ID+"/resend", nil).Want(http.StatusOK).Decode(&again)
	if again.Link != "" {
		t.Fatalf("resending an account invitation made a link: %+v", again)
	}
	refused(t, cai.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil))
	ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil).Want(http.StatusOK)
	ben.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK)
}
