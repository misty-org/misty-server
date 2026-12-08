package spacechat

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAChannelMessageIsPostedEditedReactedPinnedAndDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	general := newChannel(ana, space, map[string]any{"title": "general"})
	base := "/v1/spaces/" + space + "/conversations/" + general.ID + "/messages"
	sent := postIn(ben, space, general.ID, "first light")
	if sent.ConversationID != general.ID {
		t.Fatalf("posted into %q", sent.ConversationID)
	}
	var page struct {
		Messages []message `json:"messages"`
	}
	ana.Do(http.MethodGet, base+"?limit=10", nil).Want(http.StatusOK).Decode(&page)
	if len(page.Messages) != 1 || page.Messages[0].ID != sent.ID {
		t.Fatalf("channel messages %+v", page)
	}
	for _, item := range spaceMessages(ana, space) {
		if item.ID == sent.ID {
			t.Fatal("a channel message shows in the Space's main chat")
		}
	}
	var edited message
	ben.Do(http.MethodPut, base+"/"+sent.ID, says("first light, edited")).Want(http.StatusOK).Decode(&edited)
	if edited.Content[0].Text != "first light, edited" {
		t.Fatalf("edit gave %+v", edited)
	}
	refused(t, ana.Do(http.MethodPut, base+"/"+sent.ID, says("not mine")))
	emoji := base + "/" + sent.ID + "/reactions/" + url.PathEscape("👍")
	var reacted message
	ana.Do(http.MethodPut, emoji, nil).Want(http.StatusOK).Decode(&reacted)
	if len(reacted.Reactions) != 1 {
		t.Fatalf("reactions %+v", reacted.Reactions)
	}
	ana.Do(http.MethodDelete, emoji, nil).Want(http.StatusOK).Decode(&reacted)
	if len(reacted.Reactions) != 0 {
		t.Fatalf("reaction not removed: %+v", reacted.Reactions)
	}
	ana.Do(http.MethodPut, base+"/"+sent.ID+"/pin", nil).Want(http.StatusNoContent)
	var pins struct {
		Messages []message `json:"messages"`
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations/"+general.ID+"/pins", nil).Want(http.StatusOK).Decode(&pins)
	if len(pins.Messages) != 1 {
		t.Fatalf("channel pins %+v", pins)
	}
	ana.Do(http.MethodDelete, base+"/"+sent.ID+"/pin", nil).Want(http.StatusNoContent)
	ana.Do(http.MethodDelete, base+"/"+sent.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, base, nil).Want(http.StatusOK).Decode(&page)
	for _, item := range page.Messages {
		if item.ID == sent.ID && len(item.Content) > 0 {
			t.Fatal("a moderator's delete left the text")
		}
	}
	ana.Do(http.MethodPost, base, says("")).Want(http.StatusBadRequest)
}

func TestAMemberCannotDeleteSomeoneElsesChannelMessageWithoutPermission(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	general := newChannel(ana, space, map[string]any{"title": "general"})
	sent := postIn(ben, space, general.ID, "mine")
	path := "/v1/spaces/" + space + "/conversations/" + general.ID + "/messages/" + sent.ID
	refused(t, cat.Do(http.MethodDelete, path, nil))
	refused(t, cat.Do(http.MethodPut, path+"/pin", nil))
	moderators := role(ana, space, "Moderators", "messages.manage", "messages.pin")
	grant(ana, space, cat, moderators)
	cat.Do(http.MethodPut, path+"/pin", nil).Want(http.StatusNoContent)
	cat.Do(http.MethodDelete, path, nil).Want(http.StatusNoContent)
}

func TestThreadRepliesAreListedReadAndCounted(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	root := postSpaceMessage(ana, space, "who is on watch tonight?")
	var replies []message
	for _, text := range []string{"me", "me too", "and me"} {
		var out struct {
			Message message `json:"message"`
		}
		ben.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", saysWith(text, map[string]any{"thread_root_id": root.ID})).
			Want(http.StatusCreated).Decode(&out)
		if out.Message.ThreadRootID != root.ID {
			t.Fatalf("reply not in the thread: %+v", out.Message)
		}
		replies = append(replies, out.Message)
	}
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", saysWith("nested", map[string]any{"thread_root_id": replies[0].ID})).
		Want(http.StatusBadRequest)
	var after struct {
		Messages []message `json:"messages"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/"+root.ID+"/replies?after="+strconv.FormatInt(replies[0].Seq, 10), nil).
		Want(http.StatusOK).Decode(&after)
	if len(after.Messages) != 2 {
		t.Fatalf("replies after the first: %+v", after)
	}
	var before struct {
		Messages []message `json:"messages"`
		HasOlder bool      `json:"has_older"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/messages/"+root.ID+"/replies?limit=1&before="+strconv.FormatInt(replies[2].Seq, 10), nil).
		Want(http.StatusOK).Decode(&before)
	if len(before.Messages) != 1 || !before.HasOlder {
		t.Fatalf("older replies %+v", before)
	}
	var threads struct {
		Threads []map[string]any `json:"threads"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/threads?limit=5", nil).Want(http.StatusOK).Decode(&threads)
	if len(threads.Threads) != 1 {
		t.Fatalf("threads %+v", threads)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/messages/"+root.ID+"/thread/read", map[string]int64{"seq": replies[2].Seq}).
		Want(http.StatusNoContent)
	if code := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/messages/msg_missing/thread/read", map[string]int64{"seq": 1}).Code; code < 400 || code >= 500 {
		t.Fatalf("reading a missing thread gave %d", code)
	}
}

func TestAThreadInAChannelStaysInThatChannel(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	general := newChannel(ana, space, map[string]any{"title": "general"})
	root := postIn(ana, space, general.ID, "channel question")
	base := "/v1/spaces/" + space + "/conversations/" + general.ID + "/messages"
	var out struct {
		Message message `json:"message"`
	}
	ana.Do(http.MethodPost, base, saysWith("channel answer", map[string]any{"thread_root_id": root.ID})).Want(http.StatusCreated).Decode(&out)
	if out.Message.ThreadRootID != root.ID || out.Message.ConversationID != general.ID {
		t.Fatalf("thread reply %+v", out.Message)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", saysWith("wrong place", map[string]any{"thread_root_id": root.ID})).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base, saysWith("a reply", map[string]any{"reply_to_message_id": root.ID})).Want(http.StatusCreated)
}

func TestChannelReadMarkersNeedAccess(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	general := newChannel(ana, space, map[string]any{"title": "general"})
	sent := postIn(ana, space, general.ID, "unread")
	unread := int64(-1)
	var before struct {
		Conversations []struct {
			ID          string `json:"id"`
			UnreadCount int64  `json:"unread_count"`
		} `json:"conversations"`
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations", nil).Want(http.StatusOK).Decode(&before)
	for _, item := range before.Conversations {
		if item.ID == general.ID {
			unread = item.UnreadCount
		}
	}
	if unread != 1 {
		t.Fatalf("unread before reading = %d", unread)
	}
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+general.ID+"/read", map[string]int64{"seq": sent.Seq}).Want(http.StatusNoContent)
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations", nil).Want(http.StatusOK).Decode(&before)
	for _, item := range before.Conversations {
		if item.ID == general.ID && item.UnreadCount != 0 {
			t.Fatalf("unread after reading = %d", item.UnreadCount)
		}
	}
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+general.ID+"/read", map[string]int64{"seq": sent.Seq}))
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+general.ID+"/read", "{").Want(http.StatusBadRequest)
}
