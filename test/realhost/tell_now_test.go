package realhost

import (
	"strings"
	"testing"
	"time"
)

// "Tell it now" stops what a Bot is saying and gives it the message once, also when the computer looks at its queue
// again while the Bot works.
func TestTellItNow(t *testing.T) {
	w := newWorld(t)
	b := w.newBot("Ada", nil)
	never, enough := make(chan struct{}), make(chan struct{})
	w.brain.when("Paint the hall", func(turn *turn) string { turn.works(never); return "Painted" })
	w.brain.when("Use blue", func(turn *turn) string { turn.works(enough); return "Painted it blue" })
	w.brain.when("Sweep the yard", func(*turn) string { return "Swept" })
	// Later messages repeat what the owner said before, so only the last line counts.
	told := func() int {
		n := 0
		for _, turn := range w.brain.heard() {
			if strings.HasSuffix(strings.TrimSpace(turn.Prompt), "Use blue") {
				n++
			}
		}
		return n
	}
	first := w.tell(w.mac, b, "Paint the hall")
	w.until("the Bot works", func() bool { return w.brain.got("Paint the hall") == 1 })
	now := w.tellIn(w.mac, b, b.chat, "Use blue", map[string]any{"interrupt_now": true})
	w.until("the Bot hears it", func() bool { return told() == 1 })

	// Another message makes the computer look at the queue again. It waits for its turn.
	next := w.tell(w.mac, b, "Sweep the yard")
	w.until("the other one arrived", func() bool { return w.one(`SELECT state FROM owner_queued_messages WHERE id=$1`, next) != "" })
	time.Sleep(3 * time.Second)
	if n := told(); n != 1 {
		t.Errorf("the Bot was told %d times", n)
	}
	close(enough)
	w.until("everything is done", func() bool { return w.jobState(first) == "completed" && w.jobState(next) == "completed" })
	if n := told(); n != 1 {
		t.Errorf("the Bot was told %d times", n)
	}
	if state := w.jobState(now); state != "" {
		t.Errorf("the message became a job of its own that is %q", state)
	}
}

// An agent a Bot started may go on after the Bot's reply. What it wants to do then still waits for the owner.
func TestAnAgentThatOutlivesTheReplyAsks(t *testing.T) {
	for _, decision := range []string{"allowed_once", "refused"} {
		t.Run(decision, func(t *testing.T) {
			w := newWorld(t)
			w.openAll(w.space)
			p := w.newProject("site")
			b := w.newBot("Ada", map[string]any{"command_line_enabled": true, "allowed_projects": []string{p.folder}})
			replied, asked := make(chan struct{}), make(chan bool, 1)
			w.brain.when("Count the steps", func(turn *turn) string {
				turn.works(replied)
				asked <- turn.may("rm -rf attic")
				return "Counted"
			})
			w.brain.when("Get help", func(turn *turn) string {
				turn.reads("", "my_work", "bots")
				turn.reads(w.space, "work")
				started := turn.tool("agents_start", map[string]any{"tasks": []any{map[string]any{
					"agent": "claude", "task": "Count the steps", "title": "Counter", "projectId": p.name}}})
				if !started.OK {
					t.Errorf("no agent started: %s", started)
				}
				return "Someone counts"
			})
			message := w.tell(w.mac, b, "Get help")
			w.decide(w.phone, w.asks("agents.start"), "allowed_once")
			w.until("the reply is over", func() bool {
				return w.jobState(message) == "completed" && w.brain.got("Count the steps") == 1
			})
			close(replied)
			q := w.asks("attic")
			if !strings.Contains(q.Summary, "needs your permission") {
				t.Errorf("the question says %q", q.Summary)
			}
			w.decide(w.phone, q, decision)
			if may := <-asked; may != (decision == "allowed_once") {
				t.Errorf("the agent heard %v", may)
			}
			w.until("the agent is done", func() bool {
				return w.count(`SELECT count(*) FROM owner_runs WHERE owner_user_id=$1 AND state='running'`, w.person.ID) == 0
			})
		})
	}
}
