package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

// privateThread is one that the crew member started alone. The third member is the Space's administrator.
func privateThread(t *testing.T, prefix string) (f channelsFixture, channelID, rootID string) {
	t.Helper()
	f = newChannelsFixture(t, prefix)
	channelID = f.channel(t, "Plans").ID
	f.grant(t, f.crew, "Starters", spaces.PermissionThreadsPrivate)
	f.grant(t, f.rest, "Admins", spaces.PermissionAdministrator)
	thread, err := f.database.StartNamedThread(f.ctx, f.crew.ID, f.space.ID, channelID, "", "Raise", true, nil,
		[]MessageSpan{{Type: "text", Text: "zeppelin raise"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.reply(t, f.crew, channelID, thread.Root.ID, "zeppelin numbers")
	return f, channelID, thread.Root.ID
}

// Pushes and events only ever went to the people in a private thread. Reading, lists and search must say the same.
func TestAPrivateThreadIsOnlyForThePeopleInIt(t *testing.T) {
	f, channelID, rootID := privateThread(t, "private-thread")
	for who, person := range map[string]struct {
		id   string
		want bool
	}{"member": {f.crew.ID, true}, "administrator": {f.rest.ID, false}, "owner": {f.owner.ID, false}} {
		_, _, openErr := f.database.SpaceThreadReplies(f.ctx, person.id, f.space.ID, rootID, 0, 20)
		listed, err := f.database.ChannelThreads(f.ctx, person.id, f.space.ID, channelID, true, 20)
		if err != nil {
			t.Fatal(err)
		}
		posts, err := f.database.ForumPosts(f.ctx, person.id, f.space.ID, channelID, "", "", "", true, 20)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := f.database.SearchSpaces(f.ctx, person.id, "zeppelin", f.space.ID, 20)
		if err != nil {
			t.Fatal(err)
		}
		if opened := openErr == nil; opened != person.want || len(listed) > 0 != person.want ||
			len(posts) > 0 != person.want || len(hits) > 0 != person.want {
			t.Errorf("%s opened=%v, listed=%d, posts=%d, found=%d, want %v", who, opened, len(listed), len(posts), len(hits), person.want)
		}
		if !person.want && !errors.Is(openErr, ErrSpaceNotFound) {
			t.Errorf("%s was told %v, want not found", who, openErr)
		}
	}
}

func TestSomeoneTakenOutOfAPrivateThreadCannotStartItAgain(t *testing.T) {
	f, channelID, rootID := privateThread(t, "private-thread-again")
	if _, err := f.database.StartNamedThread(f.ctx, f.rest.ID, f.space.ID, channelID, rootID, "Mine", false, nil, nil, nil, nil); !errors.Is(err, ErrSpaceNotFound) {
		t.Errorf("starting someone's private thread again = %v, want not found", err)
	}
	if _, _, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, rootID, 0, 20); err == nil {
		t.Error("it let them in")
	}
}

// A null stands for any answer that can't be read.
func TestAThreadThatCannotBeCheckedStaysClosed(t *testing.T) {
	f, _, rootID := privateThread(t, "private-thread-unread")
	must := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.Conn.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	must(`ALTER TABLE space_threads ALTER COLUMN is_private DROP NOT NULL`)
	t.Cleanup(func() {
		must(`UPDATE space_threads SET is_private=true WHERE is_private IS NULL`)
		must(`ALTER TABLE space_threads ALTER COLUMN is_private SET NOT NULL`)
	})
	must(`UPDATE space_threads SET is_private=NULL WHERE root_message_id=$1`, rootID)
	if replies, _, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, rootID, 0, 20); err == nil {
		t.Errorf("read %d replies of a thread nobody could check", len(replies))
	}
}

// Everyone in the target channel hears where a forwarded message came from, so a closed channel is never named.
func TestForwardingNamesOnlyAChannelEveryoneCanOpen(t *testing.T) {
	f := newChannelsFixture(t, "forward-source")
	source, target := f.channel(t, "Payroll"), f.channel(t, "Lounge")
	category, err := f.database.CreateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, "Private")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, source.ID, category.ID, ""); err != nil {
		t.Fatal(err)
	}
	message := f.say(t, f.owner, source.ID, "numbers")
	for _, closed := range []bool{false, true} {
		rules := []SpaceConversationOverwrite{}
		if closed {
			rules = append(rules, SpaceConversationOverwrite{RoleID: f.everyone(t).ID, Deny: []string{spaces.PermissionMessagesRead}})
		}
		if _, err := f.database.SetSpaceChannelCategoryOverwrites(f.ctx, f.owner.ID, f.space.ID, category.ID, rules); err != nil {
			t.Fatal(err)
		}
		sent, err := f.database.ForwardSpaceMessage(f.ctx, f.owner.ID, f.space.ID, message.ID, target.ID, "")
		if err != nil {
			t.Fatalf("closed=%v: %v", closed, err)
		}
		var named bool
		if err := f.database.Conn.QueryRow(`SELECT payload->'forwarded'->>'conversation_id' IS NOT NULL FROM space_events
			WHERE event_type='message.created' AND entity_id=$1`, sent.ID).Scan(&named); err != nil {
			t.Fatal(err)
		}
		if named == closed {
			t.Errorf("closed=%v, but the channel was named=%v", closed, named)
		}
	}
}
