package realhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inMode is a chat of the person's own in the Space, in one of the modes they pick from.
func (w *world) inMode(mode string) *chat {
	w.Helper()
	c := w.ownChat(map[string]any{"space_id": w.space})
	c.cli.full = mode
	return c
}

// plays has a chat do one thing in one message.
func (c *chat) plays(text string, play func(*turn)) {
	c.Helper()
	c.brain.when(text, func(turn *turn) string { play(turn); return "Done." })
	if how := c.say(text); how != "done" {
		c.Errorf("the turn is %s", how)
	}
}

// home is a Space with a team, a task and a channel, all open to agents.
func (w *world) home() map[string]string {
	w.Helper()
	w.openAll(w.space)
	ids := map[string]string{"team": w.team()}
	ids["task"] = w.seed("/spaces/"+w.space+"/tasks", args{"title": "Sweep", "team_id": ids["team"]})
	ids["talk"] = w.seed("/spaces/"+w.space+"/conversations", args{"title": "kitchen"})
	return ids
}

// With Full access nobody is asked about an ordinary step, also when the chat is new, Misty tells it what the person did
// lately, and it has read what is only theirs.
func TestFullAccessAsksNothing(t *testing.T) {
	w := newWorld(t)
	ids := w.home()
	s := &scene{world: w}
	w.chatted("sess_"+fresh("a"), "the kitchen", "The sink is steel.")
	w.seed("/me/memory-facts", args{"statement": "The plumber is called Ana.", "about": []any{args{"kind": "person", "name": "Ana"}}})
	w.seed("/me/calendar/events", args{"kind": "event", "title": "Dentist", "start_at": "2027-01-04T09:00:00Z", "end_at": "2027-01-04T09:30:00Z"})
	shelf := s.shelf()
	c := w.inMode(full)
	c.plays("What about the kitchen and Ana", func(turn *turn) {
		for _, one := range []struct {
			tool string
			args args
		}{
			{"chats_list", args{}},
			{"memory_recall", args{"query": "plumber"}},
			{"calendar_read", day},
			{"spaces_messages_read", args{"spaceId": w.space, "channelId": ids["talk"]}},
			{"teams_task_create", args{"spaceId": w.space, "teamId": ids["team"], "title": "Call Ana"}},
			{"teams_task_update", args{"spaceId": w.space, "taskId": ids["task"], "priority": "high"}},
			{"teams_task_comment_add", args{"spaceId": w.space, "taskId": ids["task"], "body": "Ana comes"}},
			{"spaces_message_send", args{"spaceId": w.space, "channelId": ids["talk"], "text": "Ana comes at nine"}},
			{"spaces_channel_create", args{"spaceId": w.space, "title": "plumbing"}},
			{"library_save", args{"spaceId": w.space, "name": "ana.md", "content": "At nine", "notebookId": shelf}},
			{"files_write", args{"path": "ana.txt", "content": "At nine\n"}},
			{"command_run", args{"argv": []string{"/bin/sh", "-c", "cat ana.txt"}}},
		} {
			if one.tool == "command_run" {
				if out := turn.shell("cat ana.txt"); !strings.Contains(string(out.Result), "At nine") {
					t.Errorf("the shell says %s %s", out.Result, out.Error)
				}
				continue
			}
			before := len(w.questions(""))
			if said := turn.tool(one.tool, one.args); !said.OK {
				t.Errorf("%s: %s", one.tool, tail(said.String(), 600))
			}
			for _, asked := range w.questions("")[before:] {
				t.Errorf("%s asked: %s", one.tool, asked.Summary)
			}
		}
	})
}

// What can't be brought back waits for its person in every mode. Nothing is gone before the yes, or after a no.
func TestWhatIsGoneForGoodWaits(t *testing.T) {
	w := newWorld(t)
	ids := w.home()
	c := w.inMode(full)
	deletes := func(turn *turn) called {
		return turn.tool("teams_task_delete", args{"spaceId": w.space, "taskId": ids["task"]})
	}
	w.brain.when("Delete the task", func(turn *turn) string {
		refusedWith(t, deletes(turn), "")
		if said := deletes(turn); !said.OK {
			t.Errorf("after a yes: %s", said)
		}
		return "Done."
	})
	turn := c.begin("Delete the task")
	first := w.asks("teams.task_delete")
	if w.tasks("Sweep") != 1 {
		t.Fatal("the task was gone before the answer")
	}
	w.decide(w.mac, first, "refused")
	w.until("it asks again", func() bool { return len(w.questions("")) == 2 && len(w.questions("pending")) == 1 })
	if w.tasks("Sweep") != 1 {
		t.Fatal("the task is gone after a no")
	}
	w.decide(w.phone, w.asks("teams.task_delete"), "allowed_once")
	if how := c.ends(turn); how != "done" {
		t.Errorf("the turn is %s", how)
	}
	if w.tasks("Sweep") != 0 {
		t.Error("the task is still there after a yes")
	}
	w.door.allow(` 403 `)
}

// Ask asks before every change and before nothing else, and a no changes nothing.
func TestAskAsks(t *testing.T) {
	w := newWorld(t)
	ids := w.home()
	shelf := (&scene{world: w}).shelf()
	answer := "refused"
	w.answers(w.mac, func(question) string { return answer })
	c := w.inMode("default")
	c.plays("Work with questions", func(turn *turn) {
		if said := turn.tool("teams_task_list", args{"spaceId": w.space, "teamId": ids["team"]}); !said.OK || len(w.questions("")) != 0 {
			t.Errorf("reading: %s, %d questions", said, len(w.questions("")))
		}
		changes := []struct {
			tool string
			args args
			made func() bool
		}{
			{"teams_task_create", args{"spaceId": w.space, "teamId": ids["team"], "title": "Call Ana"}, func() bool { return w.tasks("Call Ana") > 0 }},
			{"spaces_message_send", args{"spaceId": w.space, "channelId": ids["talk"], "text": "Ana comes"}, func() bool {
				return w.count(`SELECT count(*) FROM space_messages WHERE conversation_id=$1 AND content::text LIKE '%Ana comes%'`, ids["talk"]) > 0
			}},
			{"library_save", args{"spaceId": w.space, "name": "ana.md", "content": "At nine", "notebookId": shelf}, func() bool {
				return w.count(`SELECT count(*) FROM space_artifacts WHERE space_id=$1 AND name='ana.md'`, w.space) > 0
			}},
			{"files_write", args{"path": "ana.txt", "content": "At nine\n"}, func() bool {
				_, err := os.Stat(filepath.Join(c.folder, "ana.txt"))
				return err == nil
			}},
		}
		for _, allowed := range []bool{false, true} {
			if answer = "refused"; allowed {
				answer = "allowed_once"
			}
			for _, one := range changes {
				before := len(w.questions(""))
				said := turn.tool(one.tool, one.args)
				if asked := len(w.questions("")) - before; asked != 1 {
					t.Errorf("%s asked %d times", one.tool, asked)
				}
				if said.OK != allowed || one.made() != allowed {
					t.Errorf("%s with %s: made is %v, %s", one.tool, answer, one.made(), tail(said.String(), 500))
				}
			}
		}
	})
	w.door.allow(` 403 `)
}

// Plan changes nothing and asks nothing. It still reads.
func TestPlanChangesNothing(t *testing.T) {
	w := newWorld(t)
	ids := w.home()
	w.whoeverAsks(w.mac, "allowed_once")
	c := w.inMode("plan")
	c.plays("Only plan", func(turn *turn) {
		if said := turn.tool("teams_task_list", args{"spaceId": w.space, "teamId": ids["team"]}); !said.OK || !strings.Contains(said.Text, "Sweep") {
			t.Errorf("reading: %s", said)
		}
		refusedWith(t, turn.tool("teams_task_create", args{"spaceId": w.space, "teamId": ids["team"], "title": "Call Ana"}), "Plan")
		refusedWith(t, turn.tool("teams_task_delete", args{"spaceId": w.space, "taskId": ids["task"]}), "Plan")
		refusedWith(t, turn.tool("spaces_message_send", args{"spaceId": w.space, "channelId": ids["talk"], "text": "Ana comes"}), "Plan")
		refusedWith(t, turn.tool("files_write", args{"path": "ana.txt", "content": "At nine\n"}), "Plan")
	})
	if n := len(w.questions("")); n != 0 {
		t.Errorf("the person was asked %d times", n)
	}
	if w.tasks("Sweep") != 1 || w.tasks("Call Ana") != 0 {
		t.Error("the tasks changed")
	}
	if _, err := os.Stat(filepath.Join(c.folder, "ana.txt")); err == nil {
		t.Error("it wrote a file")
	}
}
