package spacechat

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestASpaceMessageIsPostedEditedAndDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	sent := postSpaceMessage(ana, space, "ahoy")
	got := spaceMessages(ben, space)
	if len(got) == 0 || got[len(got)-1].ID != sent.ID {
		t.Fatalf("ben does not see the message: %+v", got)
	}
	var edited message
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+sent.ID, says("ahoy there")).Want(http.StatusOK).Decode(&edited)
	if len(edited.Content) != 1 || edited.Content[0].Text != "ahoy there" {
		t.Fatalf("edit gave %+v", edited)
	}
	refused(t, ben.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+sent.ID, says("not mine")))
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/messages/"+sent.ID, nil))
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/messages/"+sent.ID, nil).Want(http.StatusNoContent)
	for _, item := range spaceMessages(ben, space) {
		if item.ID == sent.ID && len(item.Content) > 0 {
			t.Fatal("a deleted message still shows its text")
		}
	}
	refused(t, ana.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/msg_missing", says("gone")))
}

func TestAMessageMustHaveTextWithinTheLimit(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	path := "/v1/spaces/" + space + "/messages"
	ana.Do(http.MethodPost, path, map[string]any{"content": []any{}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, says("")).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, says(strings.Repeat("w", 4001))).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, map[string]any{"content": []map[string]string{{"type": "html", "text": "<b>"}}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, map[string]any{"content": []map[string]string{{"type": "link", "label": "x", "url": "https://evil.example"}}}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, saysWith("hi", map[string]any{"client_nonce": strings.Repeat("n", 129)})).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, saysWith("hi", map[string]any{"reply_to_message_id": "msg_missing"})).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, "{").Want(http.StatusBadRequest)
	sent := postSpaceMessage(ana, space, "ok")
	ana.Do(http.MethodPut, path+"/"+sent.ID, says("")).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, path, map[string]any{"content": []map[string]string{{"type": "mention", "user_id": ana.ID, "label": "@ana"}}}).
		Want(http.StatusCreated)
}

func TestARepeatedClientNonceGivesOneMessage(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	other := newChannel(ana, space, map[string]any{"title": "other"})
	body := saysWith("only once", map[string]any{"client_nonce": "nonce-1"})
	var first, second struct {
		Message message `json:"message"`
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", body).Want(http.StatusCreated).Decode(&first)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", body).Want(http.StatusCreated).Decode(&second)
	if first.Message.ID != second.Message.ID {
		t.Fatalf("a repeated nonce made two messages: %s and %s", first.Message.ID, second.Message.ID)
	}
	count := 0
	for _, item := range spaceMessages(ana, space) {
		if item.ID == first.Message.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("the message is listed %d times", count)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+other.ID+"/messages", body).Want(http.StatusBadRequest)
}

func TestAStrangerCannotReadOrPostInASpace(t *testing.T) {
	s := apitest.Start(t)
	ana, eve, nobody := s.Person("ana"), s.Person("eve"), s.Anonymous()
	space := ana.Space("Harbor")
	sent := postSpaceMessage(ana, space, "members only")
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/messages", nil))
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", says("hello")))
	refused(t, eve.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+sent.ID+"/reactions/👍", nil))
	refused(t, eve.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+sent.ID+"/pin", nil))
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/pins", nil))
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/search?q=members", nil))
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/threads", nil))
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/"+sent.ID+"/replies", nil))
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/read", map[string]int64{"seq": sent.Seq}))
	nobody.Do(http.MethodGet, "/v1/spaces/"+space+"/messages", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", says("hello")).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", says("forged"), apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
}

func TestReactionsAreAddedOnceAndRemoved(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	sent := postSpaceMessage(ana, space, "good news")
	path := "/v1/spaces/" + space + "/messages/" + sent.ID + "/reactions/" + url.PathEscape("🎉")
	ben.Do(http.MethodPut, path, nil).Want(http.StatusOK)
	var reacted message
	ben.Do(http.MethodPut, path, nil).Want(http.StatusOK).Decode(&reacted)
	ana.Do(http.MethodPut, path, nil).Want(http.StatusOK).Decode(&reacted)
	if len(reacted.Reactions) != 1 || reacted.Reactions[0].Count != 2 {
		t.Fatalf("reactions %+v", reacted.Reactions)
	}
	ben.Do(http.MethodDelete, path, nil).Want(http.StatusOK).Decode(&reacted)
	if len(reacted.Reactions) != 1 || reacted.Reactions[0].Count != 1 {
		t.Fatalf("after removing, reactions %+v", reacted.Reactions)
	}
	ben.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+sent.ID+"/reactions/"+strings.Repeat("a", 80), nil).Want(http.StatusBadRequest)
	refused(t, ben.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/msg_missing/reactions/"+url.PathEscape("🎉"), nil))
}

func TestPinnedMessagesAreListedUntilUnpinned(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	sent := postSpaceMessage(ana, space, "rules of the harbor")
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+sent.ID+"/pin", nil).Want(http.StatusNoContent)
	var pins struct {
		Messages []message `json:"messages"`
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/pins", nil).Want(http.StatusOK).Decode(&pins)
	if len(pins.Messages) != 1 || pins.Messages[0].ID != sent.ID {
		t.Fatalf("pins %+v", pins)
	}
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/messages/"+sent.ID+"/pin", nil))
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/messages/"+sent.ID+"/pin", nil).Want(http.StatusNoContent)
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/pins", nil).Want(http.StatusOK).Decode(&pins)
	if len(pins.Messages) != 0 {
		t.Fatalf("unpinned message still listed: %+v", pins)
	}
	refused(t, ana.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/msg_missing/pin", nil))
}

func TestMessagesPageBackwardAndSearchFindsThem(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	var last message
	for i := 0; i < 5; i++ {
		last = postSpaceMessage(ana, space, "tide report "+strconv.Itoa(i))
	}
	var page struct {
		Messages []message `json:"messages"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/messages?limit=2&before="+strconv.FormatInt(last.Seq, 10), nil).Want(http.StatusOK).Decode(&page)
	if len(page.Messages) != 2 {
		t.Fatalf("a page of 2 gave %d", len(page.Messages))
	}
	for _, item := range page.Messages {
		if item.Seq >= last.Seq {
			t.Fatalf("a page before %d holds %d", last.Seq, item.Seq)
		}
	}
	var found struct {
		Messages []message `json:"messages"`
		Count    int       `json:"count"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/search?q=tide&limit=3", nil).Want(http.StatusOK).Decode(&found)
	if found.Count != 3 || len(found.Messages) != 3 {
		t.Fatalf("search gave %+v", found)
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/search?q=", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/search?q="+strings.Repeat("q", 501), nil).Want(http.StatusBadRequest)
}

func TestReadMarkersMoveForwardOnly(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	first := postSpaceMessage(ana, space, "one")
	second := postSpaceMessage(ana, space, "two")
	readSeq := func() float64 {
		var members struct {
			Members []map[string]any `json:"members"`
		}
		ben.Do(http.MethodGet, "/v1/spaces/"+space+"/members", nil).Want(http.StatusOK).Decode(&members)
		for _, member := range members.Members {
			if member["user_id"] == ben.ID {
				return member["read_message_seq"].(float64)
			}
		}
		t.Fatal("ben is not listed")
		return 0
	}
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/read", map[string]int64{"seq": second.Seq}).Want(http.StatusNoContent)
	if readSeq() != float64(second.Seq) {
		t.Fatalf("read marker %v, want %d", readSeq(), second.Seq)
	}
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/read", map[string]int64{"seq": first.Seq}).Want(http.StatusNoContent)
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/read", map[string]int64{"seq": second.Seq + 1000}).Want(http.StatusNoContent)
	if readSeq() != float64(second.Seq) {
		t.Fatalf("read marker moved to %v", readSeq())
	}
}
