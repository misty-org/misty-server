package realhost

import (
	"net/http"
	"testing"
	"time"
)

// A server that takes its time holds up only what needs it. The agent begins, its Misty tools wait for what the run is
// given, and the run is known on the server when it is over.
func TestASlowServerDoesntHoldUpAnAgent(t *testing.T) {
	w := newWorld(t)
	ids := w.home()
	c := w.inMode(full)
	c.plays("Hello", func(*turn) {})
	const slow = 5 * time.Second
	w.door.mu.Lock()
	w.door.delayed = func(r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/me/runs" {
			time.Sleep(slow)
		}
	}
	w.door.mu.Unlock()
	heard := make(chan time.Time, 1)
	tool := make(chan time.Time, 1)
	w.brain.when("Rename the task", func(turn *turn) string {
		heard <- time.Now()
		said := turn.tool("teams_task_update", args{"spaceId": w.space, "taskId": ids["task"], "title": "Mop"})
		tool <- time.Now()
		if !said.OK {
			t.Errorf("the tool didn't wait: %s", said)
		}
		return "Done."
	})
	began := time.Now()
	id := c.begin("Rename the task")
	if how := c.ends(id); how != "done" {
		t.Errorf("the turn is %s", how)
	}
	first, done := (<-heard).Sub(began), (<-tool).Sub(began)
	t.Logf("with a server that takes %s: the agent works after %.1f s, its tool is done after %.1f s", slow, first.Seconds(), done.Seconds())
	if first > slow/2 {
		t.Errorf("the agent waited %.1f s for the server", first.Seconds())
	}
	if w.tasks("Mop") != 1 {
		t.Error("the task has its old name")
	}
	w.until("the run is over on the server", func() bool {
		return w.count(`SELECT count(*) FROM owner_runs WHERE id=$1 AND finished_at IS NOT NULL`, id) == 1
	})
}

// An agent that is done before the server answered leaves no run that seems to go on.
func TestAShortTurnEndsOnASlowServer(t *testing.T) {
	w := newWorld(t)
	c := w.inMode(full)
	w.door.mu.Lock()
	w.door.delayed = func(r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/me/runs" {
			time.Sleep(4 * time.Second)
		}
	}
	w.door.mu.Unlock()
	w.brain.when("Just say hi", func(*turn) string { return "Hi." })
	id := c.begin("Just say hi")
	c.ends(id)
	w.until("the run is over on the server", func() bool {
		return w.count(`SELECT count(*) FROM owner_runs WHERE id=$1 AND finished_at IS NOT NULL`, id) == 1
	})
}
