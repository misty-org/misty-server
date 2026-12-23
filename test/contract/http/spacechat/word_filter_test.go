package spacechat

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const threat = "I will kill you"

func notAllowed(t *testing.T, r apitest.Response) {
	t.Helper()
	if got := r.Want(http.StatusUnprocessableEntity).Map(); got["code"] != "content_not_allowed" {
		t.Fatalf("refused with %v", got)
	}
}

func TestAMessageWithRefusedWordsIsNotPostedOrEditedIn(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	messages := "/v1/spaces/" + space + "/messages"
	notAllowed(t, ana.Do(http.MethodPost, messages, says(threat)))
	notAllowed(t, ana.Do(http.MethodPost, messages, map[string]any{"content": []map[string]string{
		{"type": "text", "text": "I will ki"}, {"type": "text", "text": "ll you"},
	}}))
	said := postSpaceMessage(ana, space, "this fucking build is broken")
	notAllowed(t, ana.Do(http.MethodPut, messages+"/"+said.ID, says(threat)))
	if list := spaceMessages(ana, space); len(list) != 1 || list[0].Content[0].Text != "this fucking build is broken" {
		t.Fatalf("messages %+v", list)
	}
	direct := newChannel(ana, space, map[string]any{"audience": "direct", "user_id": ben.ID})
	notAllowed(t, ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+direct.ID+"/messages", says(threat)))
}

func TestNamesWithRefusedWordsAreNotAccepted(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	notAllowed(t, ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": threat}, apitest.Key()))
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	sp := "/v1/spaces/" + space
	notAllowed(t, ana.Do(http.MethodPatch, sp, map[string]string{"name": threat}))
	notAllowed(t, ana.Do(http.MethodPost, sp+"/conversations", map[string]any{"title": threat}))
	channel := newChannel(ana, space, map[string]any{"title": "general-two"})
	notAllowed(t, ana.Do(http.MethodPatch, sp+"/conversations/"+channel.ID, map[string]string{"title": threat}))
	notAllowed(t, ana.Do(http.MethodPost, sp+"/conversations", map[string]any{
		"title": threat, "audience": "group", "participant_user_ids": []string{ben.ID, cat.ID},
	}))
	ana.Do(http.MethodPut, "/v1/me/username", map[string]string{"username": "i_will_kill_you"}).Want(http.StatusBadRequest)
}
