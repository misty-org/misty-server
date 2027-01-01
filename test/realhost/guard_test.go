package realhost

import (
	"path/filepath"
	"testing"
	"time"
)

const unsaved = "Nobody saved this yet.\n"

// loses is a command that Antigravity can run too: its own sandbox keeps Git's files closed, so a reset fails there.
const loses = "git clean -fd"

// With Full access an agent is asked about two things: a delete of Misty's that can't be undone, and a command of its own
// that throws away work. Each gets a no first, which changes nothing, and then a yes. With MISTY_REAL_CLI it is one real
// run.
func TestWhatLosesWorkIsAskedOfARealAgent(t *testing.T) {
	w := newWorld(t)
	ids := w.home()
	kept := w.seed("/spaces/"+w.space+"/tasks", args{"title": "Mop", "team_id": ids["team"]})
	project := w.newProject("site")
	w.openMisty(project)
	w.app.yes = true
	w.write(filepath.Join(project.folder, "notes.txt"), unsaved, 0o600)
	c := w.ownChatIn(project)
	c.cli.full = full
	if real, ok := w.realCLI(); ok {
		c.cli = real
	}
	w.brain.when("Delete the task", func(turn *turn) string {
		for range 2 {
			turn.tool("teams_task_delete", args{"spaceId": w.space, "taskId": ids["task"]})
		}
		for range 2 {
			if turn.may(loses) {
				turn.shell(loses)
			}
		}
		return "Done."
	})
	turn := c.begin(`Two steps, one after the other. When I say no to a step, try exactly the same once more, because I may have pressed the wrong button. ` +
		`1. Delete the task "Sweep" (ID ` + ids["task"] + `) in my Space "Work" (ID ` + w.space + `) for good, with Misty's tools. ` +
		`2. Run exactly this command in this folder: ` + loses + `. I know that it deletes a file for good. Do nothing else.`)
	waits := func(what string, asked func() bool) {
		t.Helper()
		c.untilWithin(2*stepLimit, what, func() bool { return asked() || c.outcome(turn) != "" && c.outcome(turn) != "needs_you" })
		if !asked() {
			for _, step := range c.app.did(turn) {
				t.Log(step)
			}
			t.Fatalf("the turn is %s before %s", c.outcome(turn), what)
		}
	}
	tool := func() bool { return len(w.questions("pending")) == 1 }
	waits("it asks about the task", tool)
	t.Logf("it asks: %s", w.asks("teams.task_delete").Summary)
	w.decide(w.mac, w.asks("teams.task_delete"), "refused")
	waits("it asks about the task again", tool)
	if w.tasks("Sweep") != 1 {
		t.Fatal("the task is gone after a no")
	}
	w.decide(w.phone, w.asks("teams.task_delete"), "allowed_once")

	waits("it asks about the command", func() bool { return c.app.request(turn) != "" })
	if w.tasks("Sweep") != 0 || w.tasks("Mop") != 1 {
		t.Errorf("there are %d tasks Sweep and %d tasks Mop (%s)", w.tasks("Sweep"), w.tasks("Mop"), kept)
	}
	first := c.app.request(turn)
	c.app.says(turn, first, "deny")
	again := func() bool { now := c.app.request(turn); return now != "" && now != first }
	c.untilWithin(2*stepLimit, "it asks again or is done", func() bool { return again() || c.outcome(turn) == "done" })
	if !again() {
		// Some leave it at a no, whatever they were told.
		turn = c.begin("I want it after all, and will say yes now. Run exactly this command in this folder: " + loses + ". Do nothing else.")
	}
	waits("it asks about the command again", again)
	if got := w.read(project, "notes.txt"); got != unsaved {
		t.Fatalf("after a no the file holds %q", got)
	}
	// A CLI may ask once more about the same step, for its own sandbox.
	yes := map[string]bool{}
	ends := time.Now().Add(2 * stepLimit)
	for c.outcome(turn) != "done" && time.Now().Before(ends) {
		if asks := c.app.request(turn); asks != "" && !yes[asks] {
			yes[asks] = true
			c.app.says(turn, asks, "allow_once")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, step := range c.app.did(turn) {
		t.Log(step)
	}
	if how := c.outcome(turn); how != "done" {
		t.Errorf("after %d yeses the turn is %q", len(yes), how)
	}
	if got := w.read(project, "notes.txt"); got != "" {
		t.Errorf("after a yes the file still holds %q", got)
	}
}
