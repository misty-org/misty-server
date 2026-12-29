package realhost

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

type mention struct {
	ID, Status, DraftBody string
}

// names does what the app does after its owner sent a message that names a Bot: it writes the mention down, begins a
// conversation for it and sends the Bot the message.
func (w *world) names(b *bot, channel, message, text string) (string, string) {
	w.Helper()
	var made struct{ Mention mention }
	w.ask(w.phone, http.MethodPost, "/spaces/"+w.space+"/messages/"+message+"/bot-mentions",
		map[string]any{"bot_id": b.id, "conversation_id": channel}, &made)
	chat := w.newChat(b)
	return made.Mention.ID, w.tellIn(w.mac, b, chat, strings.Join([]string{"Space mention in #kitchen (Space " + w.space + ").",
		"Space message ID: " + message, "Prepare a concise private draft reply for the owner to review and post as themselves.",
		"Never post directly to the Space.", "", text}, "\n"), nil)
}

func (w *world) says(channel, text string) string {
	w.Helper()
	return w.seed("/spaces/"+w.space+"/conversations/"+channel+"/messages",
		map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "client_nonce": fresh("nonce")})
}

func (w *world) channelSays(channel string) []string {
	w.Helper()
	var out []string
	for _, row := range w.rows(`SELECT content->0->>'text' FROM space_messages WHERE conversation_id=$1 ORDER BY created_at`, channel) {
		out = append(out, row[0])
	}
	return out
}

// Someone names their own Bot in a channel. It reads there and writes a draft, which nobody else sees, and only its
// owner can put the answer in the channel.
func TestABotNamedInAChannel(t *testing.T) {
	w := newWorld(t)
	mate := joinWorld(t, w.server, w.base, w.door, "mate")
	w.person.Invite(w.space, mate.person)
	mate.space = w.space
	w.openAll(w.space)
	b := w.newBot("Ada", nil)
	channel := w.seed("/spaces/"+w.space+"/conversations", map[string]any{"title": "kitchen"})
	mate.says(channel, "The tap drips")
	asked := w.says(channel, "@Ada what should we do?")

	w.answers(w.mac, func(question) string { return "refused" })
	w.brain.when("Space mention in", func(turn *turn) string {
		turn.reads(w.space, "social")
		said := turn.tool("spaces_messages_read", map[string]any{"spaceId": w.space, "channelId": channel})
		if !strings.Contains(said.Text, "The tap drips") {
			t.Errorf("the Bot reads %s", said)
		}
		refusedWith(t, turn.tool("spaces_message_send", map[string]any{"spaceId": w.space, "channelId": channel, "text": "Call a plumber"}), "")
		return "Call the plumber on Monday."
	})
	id, job := w.names(b, channel, asked, "@Ada what should we do?")
	w.until("the Bot wrote its draft", func() bool { return w.jobState(job) == "completed" })
	if said := w.channelSays(channel); !slices.Equal(said, []string{"The tap drips", "@Ada what should we do?"}) {
		t.Fatalf("before the owner agrees the channel says %q", said)
	}

	at := "/me/bots/" + b.id + "/mentions"
	for _, not := range []struct{ method, path string }{{http.MethodGet, at}, {http.MethodPost, at + "/" + id + "/publish"},
		{http.MethodPost, "/spaces/" + w.space + "/messages/" + asked + "/bot-mentions"}} {
		body := map[string]any{"body": "Do nothing", "client_nonce": fresh("nonce")}
		if strings.HasSuffix(not.path, "/bot-mentions") {
			body = map[string]any{"bot_id": b.id, "conversation_id": channel}
		}
		if status, answer := mate.send(mate.phone, not.method, not.path, body); status != http.StatusForbidden && status != http.StatusNotFound {
			t.Errorf("someone else's %s %s = %d %s", not.method, not.path, status, answer)
		}
	}
	w.ask(w.phone, http.MethodPost, at+"/"+id+"/publish", map[string]any{"body": "Call the plumber on Monday.", "client_nonce": fresh("nonce")}, nil)
	if status, answer := w.send(w.mac, http.MethodPost, at+"/"+id+"/publish", map[string]any{"body": "Again", "client_nonce": fresh("nonce")}); status != http.StatusConflict {
		t.Errorf("a draft is posted twice: %d %s", status, answer)
	}
	if said := w.channelSays(channel); len(said) != 3 || said[2] != "Call the plumber on Monday." {
		t.Fatalf("the channel says %q", said)
	}
	if by := w.one(`SELECT sender_user_id FROM space_messages WHERE conversation_id=$1 ORDER BY created_at DESC LIMIT 1`, channel); by != w.person.ID {
		t.Error("the answer isn't the owner's own message")
	}
	w.door.allow(` 40[349] `)
}
