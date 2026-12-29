package realhost

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
)

func (w *world) runState(id string) string {
	return w.one(`SELECT state FROM owner_runs WHERE owner_user_id=$1 AND id=$2`, w.person.ID, id)
}

func (w *world) team() string {
	w.Helper()
	return w.seed("/spaces/"+w.space+"/teams", map[string]any{"name": "Home " + fresh("t"), "key": "HOM"})
}

func (w *world) tasks(title string) int {
	return w.count(`SELECT count(*) FROM space_tasks WHERE space_id=$1 AND title=$2`, w.space, title)
}

// Stop on the phone ends a chat's turn and the Bot that works for it, and nothing else.
func TestStopEndsAFamily(t *testing.T) {
	w := newWorld(t)
	helper, bystander := w.newBot("Ada", nil), w.newBot("Ben", nil)
	never, enough := make(chan struct{}), make(chan struct{})
	var helping, other atomic.Bool
	w.brain.when("Count the taps", func(turn *turn) string {
		helping.Store(true)
		turn.works(never)
		return "Twelve taps"
	})
	w.brain.when("Water the plants", func(turn *turn) string {
		other.Store(true)
		turn.works(enough)
		return "Watered"
	})
	w.brain.when("Ask Ada", func(turn *turn) string {
		turn.reads("", "bots")
		if said := turn.tool("bots_delegate", map[string]any{"toBotId": helper.id, "prompt": "Count the taps"}); !said.OK {
			t.Errorf("handing work over: %s", said)
		}
		turn.works(never)
		return "Done"
	})
	watering := w.tell(w.mac, bystander, "Water the plants")
	c := w.ownChat(nil)
	run := c.begin("Ask Ada to count")
	w.until("both Bots work", func() bool { return helping.Load() && other.Load() })
	job := w.one(`SELECT id FROM owner_runs WHERE owner_user_id=$1 AND parent_run_id=$2`, w.person.ID, run)

	w.ask(w.phone, http.MethodPost, "/me/runs/"+run+"/stop", map[string]any{}, nil)
	w.until("the chat's turn stops", func() bool { return c.outcome(run) != "" })
	c.ends(run)
	w.until("the Bot that worked for it stops", func() bool { return w.runState(job) == "stopped" })
	if state := w.runState("queued_" + watering); state != "running" {
		t.Fatalf("a Bot that has nothing to do with it is %q", state)
	}
	close(enough)
	w.until("the other Bot finishes", func() bool { return w.jobState(watering) == "completed" })
	time.Sleep(300 * time.Millisecond)
	if n := w.brain.got("[WAKE EVENTS"); n != 0 {
		t.Fatalf("a stopped chat went on by itself %d times", n)
	}
	w.door.allow(` 409 `)
}

// The same with every window closed, when nothing but the background program can stop the agent.
func TestStopWithoutAWindow(t *testing.T) {
	w := newWorld(t)
	never := make(chan struct{})
	gone := make(chan struct{})
	w.brain.when("Paint the hall", func(turn *turn) string {
		defer close(gone)
		turn.works(never)
		return "Painted"
	})
	c := w.ownChat(nil)
	run := c.begin("Paint the hall")
	w.until("the agent works", func() bool { return w.brain.got("Paint the hall") == 1 })
	w.app.close()
	w.ask(w.phone, http.MethodPost, "/me/runs/"+run+"/stop", map[string]any{}, nil)
	select {
	case <-gone:
	case <-time.After(20 * time.Second):
		t.Fatal("the agent goes on after its owner stopped it")
	}
	w.door.allow(` 409 `)
}

// The power goes out in the middle of a job. The job ends as interrupted, nothing it did happens again, and what came
// in the meantime is done once, in order.
func TestAPowerCut(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	b, team := w.newBot("Clerk", nil), w.team()
	task := func(turn *turn, title string) {
		turn.reads(w.space, "tasks")
		if said := turn.tool("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": title}); !said.OK {
			t.Errorf("%s: %s", title, said)
		}
	}
	never := make(chan struct{})
	w.brain.when("First job", func(turn *turn) string { task(turn, "First"); turn.works(never); return "Done" })
	w.brain.when("Second job", func(turn *turn) string { task(turn, "Second"); return "Done" })
	w.brain.when("Third job", func(turn *turn) string { task(turn, "Third"); return "Done" })

	w.twoFactor()
	first := w.tell(w.mac, b, "First job")
	w.until("the first job writes", func() bool { return w.tasks("First") == 1 })
	second := w.tell(w.mac, b, "Second job")
	third := w.tell(w.mac, b, "Third job")
	w.crash()
	// A Bot is read-only while its computer is off. No other computer takes over what waits.
	w.until("the server notices", func() bool {
		_, status, text := w.queue(w.phone, "bot.message", map[string]any{"session": b.chat, "bot_id": b.id, "text": "Too late"})
		return status == http.StatusConflict && strings.Contains(string(text), "computer_offline")
	})
	if w.brain.got("Second job") != 0 {
		t.Fatal("a job ran on a computer that is off")
	}
	w.restart()
	w.until("the later jobs are done", func() bool { return w.jobState(second) == "completed" && w.jobState(third) == "completed" })
	if state := w.jobState(first); state == "completed" || state == "running" || state == "queued" {
		t.Fatalf("the interrupted job is %q", state)
	}
	for _, title := range []string{"First", "Second", "Third"} {
		if n := w.tasks(title); n != 1 {
			t.Errorf("%d tasks named %s", n, title)
		}
		// Later jobs also read what was asked before, so only the message itself counts.
		n := 0
		for _, turn := range w.brain.heard() {
			if strings.HasSuffix(strings.TrimSpace(turn.Prompt), title+" job") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the agent got %q %d times", title, n)
		}
	}
	started := w.rows(`SELECT id FROM owner_bot_jobs WHERE owner_user_id=$1 ORDER BY started_at`, w.person.ID)
	if len(started) != 3 || started[1][0] != "queued_"+second || started[2][0] != "queued_"+third {
		t.Fatalf("jobs in the order %v", started)
	}
}

// The power goes out while a chat waits for a Bot. The answer still arrives once.
func TestAPowerCutBeforeAnAnswer(t *testing.T) {
	w := newWorld(t)
	helper := w.newBot("Ada", nil)
	enough := make(chan struct{})
	w.brain.when("Count the taps", func(turn *turn) string { turn.works(enough); return "Twelve taps" })
	w.brain.when("Ask Ada", func(turn *turn) string {
		turn.reads("", "bots")
		if said := turn.tool("bots_delegate", map[string]any{"toBotId": helper.id, "prompt": "Count the taps"}); !said.OK {
			t.Errorf("handing work over: %s", said)
		}
		return "She counts"
	})
	c := w.ownChat(nil)
	run := c.begin("Ask Ada to count")
	c.ends(run)
	w.until("the Bot works", func() bool { return w.brain.got("Count the taps") == 1 })
	w.crash()
	w.restart()
	// The Bot's agent is gone with the power, and the chat hears that instead of waiting forever.
	next := c.follows()
	c.ends(next)
	heard := w.brain.heard()
	last := heard[len(heard)-1].Prompt
	if !strings.Contains(last, "[WAKE EVENTS") || !strings.Contains(last, "it is lost") {
		t.Fatalf("the chat hears %q", last)
	}
	time.Sleep(500 * time.Millisecond)
	if n := w.brain.got("[WAKE EVENTS"); n != 1 {
		t.Fatalf("the chat went on %d times", n)
	}
}

// The computer sleeps for hours while a Bot waits for an answer. Its pass has run out when the computer wakes up, also
// for the server, which gave the job up. The answer still counts, what was asked for happens once, and the job goes on.
func TestALongSleep(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	w.spaceRules(w.space, "tasks", func(rules *agentrules.Rules) { rules.Change["create"] = agentrules.Ask })
	b, team := w.newBot("Clerk", nil), w.team()
	w.brain.when("Add a task", func(turn *turn) string {
		turn.reads(w.space, "tasks")
		if said := turn.tool("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": "Call the plumber"}); !said.OK {
			t.Errorf("after the answer: %s", said)
		}
		w.sleeps()
		if said := turn.tool("teams_task_search", map[string]any{"spaceId": w.space, "query": "plumber"}); !said.OK {
			t.Errorf("after a second sleep: %s", said)
		}
		return "Added"
	})
	message := w.tell(w.mac, b, "Add a task")
	asked := w.asks("Call the plumber")
	w.door.setDown(true)
	w.sleeps()
	w.quietFor("queued_"+message, 300)
	w.looksForLostJobs()
	w.door.setDown(false)
	w.decide(w.mac, asked, "allowed_once")
	w.until("the job is done", func() bool { return w.jobState(message) == "completed" })
	if n := w.tasks("Call the plumber"); n != 1 {
		t.Fatalf("the task was made %d times", n)
	}
	w.door.allow(` 40[1349] `)
}

// sleeps makes every pass run out, as hours of sleep do.
func (w *world) sleeps() {
	w.Helper()
	if len(w.rows(`UPDATE owner_run_passes SET expires_at=now()-interval '1 minute' WHERE owner_user_id=$1 RETURNING run_id`, w.person.ID)) == 0 {
		w.Fatal("no agent has a pass")
	}
}

// The network goes away during a job. The agent is told, tries again when it is back, and the job's end is kept.
func TestALostNetwork(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	b, team := w.newBot("Clerk", nil), w.team()
	add := func(turn *turn, title, request string) called {
		return turn.tool("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": title, "requestId": request})
	}
	w.brain.when("Add tasks", func(turn *turn) string {
		turn.reads(w.space, "tasks")
		w.door.setDown(true)
		if said := add(turn, "While away", "req-1"); said.OK {
			t.Errorf("a tool worked without a server: %s", said)
		}
		w.door.setDown(false)
		w.until("the tool works again", func() bool { return add(turn, "While away", "req-1").OK })

		// The server does it, and its answer gets lost. Trying again answers what happened and does nothing twice.
		var lost atomic.Int64
		w.door.lose(func(r *http.Request) bool {
			return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/tasks") && lost.Add(1) <= 3
		})
		first := add(turn, "Answer lost", "req-2")
		w.door.lose(nil)
		if !first.OK {
			if again := add(turn, "Answer lost", "req-2"); !again.OK || again.id() == "" {
				t.Errorf("trying again: %s (first %s)", again, first)
			}
		}
		w.door.setDown(true)
		return "All added"
	})
	message := w.tell(w.mac, b, "Add tasks")
	w.until("the agent is done", func() bool {
		w.door.mu.Lock()
		defer w.door.mu.Unlock()
		return w.brain.got("Add tasks") == 1 && w.door.down && w.tasks("Answer lost") > 0
	})
	time.Sleep(time.Second)
	if state := w.jobState(message); state == "completed" {
		t.Fatal("a job ended on a server that can't be reached")
	}
	w.door.setDown(false)
	w.until("the end of the job arrives", func() bool { return w.jobState(message) == "completed" })
	for _, title := range []string{"While away", "Answer lost"} {
		if n := w.tasks(title); n != 1 {
			t.Errorf("%d tasks named %q", n, title)
		}
	}
	w.door.allow(` 409 `)
}
