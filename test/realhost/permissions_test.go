package realhost

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/agentrules"
)

// work gives a Bot one job in a conversation of its own, plays it, and waits until it is over.
func (w *world) work(b *bot, play func(*turn)) {
	w.Helper()
	text := "Job " + fresh("no")
	w.brain.when(text, func(turn *turn) string {
		play(turn)
		return "Done."
	})
	message := w.tellIn(w.mac, b, w.newChat(b), text, nil)
	w.untilWithin(stepLimit, "the job ends", func() bool { return w.jobState(message) == "completed" })
}

func (t *turn) reads(space string, pages ...string) {
	for _, page := range pages {
		t.tool("permissions_read", map[string]any{"page": page, "spaceId": space})
	}
}

func refusedWith(t *testing.T, said called, why string) {
	t.Helper()
	if said.OK || !strings.Contains(said.Text+said.Error, why) {
		t.Errorf("this should be refused with %q: %s", why, said)
	}
}

// Every page has two documents, the Space's and the person's own. The stricter one wins, the server enforces both on
// every call, and a change counts from the next call on.
func TestPermissionDocumentsHold(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	b := w.newBot("Clerk", nil)
	team := w.seed("/spaces/"+w.space+"/teams", map[string]any{"name": "Home", "key": "HOM"})
	other := w.seed("/spaces/"+w.space+"/teams", map[string]any{"name": "Money", "key": "MON"})
	add := func(turn *turn, team, title string) called {
		return turn.tool("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": title})
	}
	made := func(title string) bool { return w.count(`SELECT count(*) FROM space_tasks WHERE title=$1`, title) > 0 }
	asked := func() int { return len(w.questions("")) }
	w.whoeverAsks(w.phone, "allowed_once")

	w.work(b, func(turn *turn) {
		refusedWith(t, add(turn, team, "Unread"), "Read the permissions for Tasks")
		turn.reads(w.space, "tasks")
		if said := add(turn, team, "Free"); !said.OK || asked() != 0 {
			t.Errorf("both documents allow this: %s, %d questions", said, asked())
		}
		// The person makes their own document stricter while the job runs. The Space's still says yes.
		w.ownRules(agentrules.Tasks, func(rules *agentrules.Rules) {
			rules.Change["create"] = agentrules.Ask
			rules.Notes = "Only what I asked for"
		})
		turn.reads(w.space, "tasks")
		if said := add(turn, team, "Asked"); !said.OK || asked() != 1 {
			t.Errorf("the stricter document asks: %s, %d questions", said, asked())
		}
		if said := turn.tool("permissions_read", map[string]any{"page": "tasks", "spaceId": w.space}); !strings.Contains(said.Text, "Only what I asked for") {
			t.Errorf("the agent isn't told what the person wrote: %s", said)
		}
		w.ownRules(agentrules.Tasks, func(rules *agentrules.Rules) { rules.Change["create"] = agentrules.No })
		turn.reads(w.space, "tasks")
		refusedWith(t, add(turn, team, "Never"), "")
		if asked() != 1 {
			t.Errorf("a no was asked about")
		}
		// Now the other way around: the person's own says yes, and the Space's says no.
		w.ownRules(agentrules.Tasks, func(*agentrules.Rules) {})
		w.spaceRules(w.space, agentrules.Tasks, func(rules *agentrules.Rules) { rules.Read = agentrules.No })
		turn.reads(w.space, "tasks")
		refusedWith(t, turn.tool("teams_list", map[string]any{"spaceId": w.space}), "")
		refusedWith(t, add(turn, team, "Never"), "")
		// One team is closed and the other is open.
		w.spaceRules(w.space, agentrules.Tasks, func(rules *agentrules.Rules) {
			open(rules)
			rules.Places["team:"+other] = agentrules.PlaceRules{Read: agentrules.No, Change: agentrules.No}
		})
		turn.reads(w.space, "tasks")
		if said := add(turn, team, "Open team"); !said.OK {
			t.Errorf("the open team: %s", said)
		}
		refusedWith(t, add(turn, other, "Never"), "")
		refusedWith(t, turn.tool("teams_get", map[string]any{"spaceId": w.space, "teamId": other}), "")
		if said := turn.tool("teams_list", map[string]any{"spaceId": w.space}); strings.Contains(said.Text, "Money") {
			t.Errorf("a closed team is listed: %s", said)
		}
	})
	for _, title := range []string{"Free", "Asked", "Open team"} {
		if !made(title) {
			t.Errorf("no task %q", title)
		}
	}
	for _, title := range []string{"Unread", "Never"} {
		if made(title) {
			t.Errorf("a refused task %q is there", title)
		}
	}
	w.door.allow(`^(POST|GET) /v1/spaces/.* 403 `)
}

// A page allows so many changes in an hour, for all of a person's agents together.
func TestChangesInAnHour(t *testing.T) {
	w := newWorld(t)
	w.spaceRules(w.space, agentrules.Tasks, func(rules *agentrules.Rules) {
		open(rules)
		rules.ChangesPerHour = 3
	})
	team := w.seed("/spaces/"+w.space+"/teams", map[string]any{"name": "Home", "key": "HOM"})
	worked := 0
	for _, name := range []string{"Ada", "Ben"} {
		w.work(w.newBot(name, nil), func(turn *turn) {
			turn.reads(w.space, "tasks")
			for range 2 {
				said := turn.tool("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": "One more"})
				if said.OK {
					worked++
				} else if !strings.Contains(said.Text, "hour") {
					t.Errorf("the limit isn't explained: %s", said)
				}
			}
		})
	}
	if n := w.count(`SELECT count(*) FROM space_tasks WHERE space_id=$1`, w.space); worked != 3 || n != 3 {
		t.Fatalf("%d changes worked and %d tasks are there, not 3", worked, n)
	}
	w.door.allow(` 429 `)
}

// What a person's agent read in a private place doesn't go where others read it without their yes, and memory never
// takes it in.
func TestPrivatePlacesStayPrivate(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	friend := w.server.Person("friend")
	w.person.Invite(w.space, friend)
	hidden := w.seed("/spaces/"+w.space+"/conversations", map[string]any{"title": "Surprise", "overwrites": []any{map[string]any{
		"role_id": w.one(`SELECT id FROM space_roles WHERE space_id=$1 AND is_default`, w.space), "deny": []string{"messages.read"}}}})
	open := w.seed("/spaces/"+w.space+"/conversations", map[string]any{"title": "Everyone"})
	say := func(channel, text string) {
		w.seed("/spaces/"+w.space+"/conversations/"+channel+"/messages",
			map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "client_nonce": fresh("nonce")})
	}
	say(hidden, "The party is on Friday")
	say(open, "The meeting is on Monday")
	w.answers(w.mac, func(question) string { return "refused" })
	w.work(w.newBot("Clerk", nil), func(turn *turn) {
		turn.reads(w.space, "social")
		if said := turn.tool("spaces_messages_read", map[string]any{"spaceId": w.space, "channelId": hidden}); !strings.Contains(said.Text, "Friday") {
			t.Errorf("a person's own agent reads what they can: %s", said)
		}
		said := turn.tool("spaces_message_send", map[string]any{"spaceId": w.space, "channelId": open, "text": "The party is on Friday"})
		refusedWith(t, said, "")
	})
	questions := w.questions("")
	if len(questions) != 1 || questions[0].Action != "spaces.message_send" {
		t.Fatalf("the owner was asked %+v", questions)
	}
	if n := w.count(`SELECT count(*) FROM space_messages WHERE conversation_id=$1`, open); n != 1 {
		t.Fatalf("%d messages in the open channel", n)
	}
	status, text := w.send(w.mac, http.MethodPost, "/me/memory-brief", map[string]any{"session_id": "chat_brief", "asked": "When is the party?"})
	if status != http.StatusOK || strings.Contains(string(text), "Friday") {
		t.Fatalf("memory answers %d %s", status, text)
	}
	w.door.allow(` 403 `)
}
