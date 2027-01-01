package realhost

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A chat has the same tools as a Bot, asks one, hands another one work, and goes on when the answer comes.
func TestAChatUsesBots(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	clerk := w.newBot("Clerk", nil)
	w.whoeverAsks(w.mac, "allowed_once")
	c := w.ownChat(map[string]any{"browser": true})
	w.brain.plays(func(turn *turn) string {
		switch {
		case strings.Contains(turn.Prompt, "[WAKE EVENTS"):
			if !strings.Contains(turn.Prompt, "Twelve taps") {
				t.Errorf("the chat goes on without the answer: %s", turn.Prompt)
			}
			return "The Clerk counted twelve."
		case strings.Contains(turn.Prompt, "Count the taps"):
			return "Twelve taps"
		case strings.Contains(turn.Prompt, "What is the answer?"):
			return "It is 42."
		}
		names := turn.toolNames()
		for _, only := range []string{"browser_open", "files_read", "bots_ask", "agents_start", "teams_task_create", "memory_recall"} {
			if names[only] == nil {
				t.Errorf("a chat has no %s", only)
			}
		}
		if said := turn.tool("bots_ask", map[string]any{"toBotId": clerk.id, "question": "What is the answer?"}); !strings.Contains(said.str("answer"), "42") {
			t.Errorf("the Bot's answer: %s", said)
		}
		if said := turn.tool("bots_delegate", map[string]any{"toBotId": clerk.id, "prompt": "Count the taps"}); !said.OK {
			t.Errorf("handing work over: %s", said)
		}
		return "The Clerk counts."
	})
	if how := c.say("Use the Clerk"); how != "done" {
		t.Fatalf("the chat's turn %s", how)
	}

	// Misty's window shows the chat, so the answer goes on there.
	if how := c.ends(c.follows()); how != "done" {
		t.Fatalf("the chat's next turn %s", how)
	}
	if n := w.brain.got("[WAKE EVENTS"); n != 1 {
		t.Fatalf("the answer woke the chat %d times", n)
	}

	// With every window closed the same thing happens in the background, and a window shows it later.
	c.say("Use the Clerk")
	w.app.close()
	w.until("the background program takes the turn", func() bool { return w.brain.got("[WAKE EVENTS") == 2 })
	w.app.connect(w.socket)
	// The window wasn't told about that turn, and reads it from what the computer kept.
	database := filepath.Join(w.dir, ".misty", "dev", "default", "data", "misty.db")
	w.until("the turn without a window is over", func() bool {
		out, _ := exec.Command("sqlite3", "-readonly", "-cmd", ".timeout 2000", database,
			"SELECT count(*) FROM tickets WHERE thread='"+c.id+"' AND started_by<>'person' AND state='done'").CombinedOutput()
		return strings.TrimSpace(string(out)) == "2"
	})
}

// Bots in a group read each other, and each answers in the group.
func TestABotGroupTalks(t *testing.T) {
	w := newWorld(t)
	first, second := w.newBot("Ada", nil), w.newBot("Ben", nil)
	group := w.seed("/me/bot-groups", map[string]any{"id": fresh("bgrp"), "name": "Workshop", "bot_ids": []string{first.id, second.id}})
	w.brain.plays(func(turn *turn) string {
		if strings.Contains(turn.Prompt, "What did Ada find?") {
			if !strings.Contains(turn.Prompt, "Ada: Six taps leak") {
				t.Errorf("the second Bot didn't read the group: %s", turn.Prompt)
			}
			return "She found six."
		}
		return "Six taps leak."
	})
	says := func(b *bot, text string) {
		t.Helper()
		var chat struct{ ID string }
		w.ask(w.mac, http.MethodPost, "/me/bot-conversations", map[string]any{"id": fresh("bconv"), "group_id": group, "bot_id": b.id}, &chat)
		w.ask(w.mac, http.MethodPost, "/me/bot-groups/"+group+"/messages", map[string]any{"id": fresh("bgm"), "body": text}, nil)
		message := w.tellIn(w.mac, b, chat.ID, text, map[string]any{"group_id": group})
		w.until(b.name+" answers", func() bool { return w.jobState(message) == "completed" })
	}
	says(first, "@Ada look at the taps")
	says(second, "@Ben What did Ada find?")
	var bodies []string
	for _, row := range w.rows(`SELECT body FROM owner_bot_group_messages WHERE group_id=$1 ORDER BY created_at`, group) {
		bodies = append(bodies, row[0])
	}
	if want := "@Ada look at the taps|Six taps leak.|@Ben What did Ada find?|She found six."; strings.Join(bodies, "|") != want {
		t.Fatalf("the group reads %q", bodies)
	}
}
