package push

import (
	"context"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestAChatSaysHowMuchIsUnread(t *testing.T) {
	for want, c := range map[string]struct {
		messages, mentions int
		from               []string
	}{
		"Ana mentioned you":                       {1, 1, []string{"Ana"}},
		"New message from Ana":                    {1, 0, []string{"Ana"}},
		"4 new messages from Ana and Ben":         {4, 0, []string{"Ana", "Ben"}},
		"4 new messages, 2 mentions":              {4, 2, []string{"Ana", "Ben"}},
		"9 new messages from Ana, Ben and others": {9, 0, []string{"Ana", "Ben", "Cam"}},
		"99+ new messages from Ana":               {db.MaxPushDigestMessages, 0, []string{"Ana"}},
		"New message from Someone":                {1, 0, nil},
	} {
		store := &fakeStore{chat: db.ChatPushDigest{Space: "Harbor", Chat: "general", Audience: "space", Messages: c.messages, Mentions: c.mentions, From: c.from}}
		notice, worthIt, err := tell(context.Background(), store, "spt_1", mentionNotice(t))
		if err != nil || !worthIt {
			t.Fatalf("%q: %v %v", want, worthIt, err)
		}
		title, body := notice.alert()
		if title != "#general · Harbor" || body != want || notice.Badge != 1 {
			t.Errorf("%q, %q, wanted %q", title, body, want)
		}
	}
	for want, chat := range map[string]db.ChatPushDigest{
		"Ana":          {Audience: db.ChannelAudienceDirect, Messages: 1, From: []string{"Ana"}},
		"Harbor trips": {Audience: db.ChannelAudienceGroup, Chat: "Harbor trips", Messages: 1, From: []string{"Ana"}},
	} {
		if title := chatTitle(chat); title != want {
			t.Errorf("%q, wanted %q", title, want)
		}
	}
}

func TestWhatWasReadOrAnsweredIsNotTold(t *testing.T) {
	agents, _ := New(Agents, Fields{})
	for _, notice := range []Notice{mentionNotice(t), agents} {
		if _, worthIt, err := tell(context.Background(), &fakeStore{}, "spt_1", notice); worthIt || err != nil {
			t.Errorf("%s: %v %v", notice.Code, worthIt, err)
		}
	}
}

func TestAgentsAreCountedAndNeverQuoted(t *testing.T) {
	for _, c := range []struct {
		needsYou, finished int
		title, body        string
	}{
		{1, 0, "An agent needs you", ""},
		{0, 1, "An agent finished", ""},
		{1, 2, "Your agents", "1 needs you, 2 finished"},
		{3, 0, "Your agents", "3 need you"},
	} {
		if title, body := agentWords(c.needsYou, c.finished); title != c.title || body != c.body {
			t.Errorf("%d and %d said %q, %q", c.needsYou, c.finished, title, body)
		}
	}
}
