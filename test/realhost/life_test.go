package realhost

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// slowly is a job that takes a while. It writes down that it began, and in which process, and that it ended.
const slowly = `#!/bin/sh
echo $$ >> "begun-$1.txt"
sleep "$2"
echo over > "ended-$1.txt"
`

// life is one agent at work in a project, and what it left there.
type life struct {
	*chat
	project *project
	real    bool
}

func (l *life) read(name string) string {
	raw, _ := os.ReadFile(filepath.Join(l.project.folder, name))
	return string(raw)
}

// waits until the agent runs the slow job, and gives its process.
func (l *life) slow(name string) int {
	l.Helper()
	l.untilWithin(3*time.Minute, "the agent runs the slow job "+name, func() bool { return l.read("begun-"+name+".txt") != "" })
	pid, _ := strconv.Atoi(strings.Fields(l.read("begun-" + name + ".txt"))[0])
	return pid
}

func (l *life) over(turn string) string {
	l.Helper()
	l.untilWithin(5*time.Minute, "the turn is over", func() bool { return l.outcome(turn) != "" })
	now := l.app.ticket(turn)
	if now.Why != "" {
		l.Logf("the turn is %s: %s", now.State, now.Why)
	}
	return now.State
}

func lives(pid int) bool { return syscall.Kill(pid, 0) == nil }

// TestLife takes an agent through what happens to one in a day: it is stopped, goes on in the same session, is told more
// while it works, gets two messages in a row, starts a helper, asks another agent, and loses the background program in the
// middle of its work. Without MISTY_REAL_CLI a stand-in plays it for free. With it, it is eight real runs.
func TestLife(t *testing.T) {
	server := recordServer(t)
	w := newWorld(t)
	w.openAll(w.space)
	project := w.newProject("site")
	w.openMisty(project)
	w.whoeverAsks(w.mac, "allowed_once")
	w.write(filepath.Join(project.folder, "slowly.sh"), slowly, 0o700)
	c, real := w.realCLI()
	l := &life{project: project, real: real, chat: &chat{world: w, id: fresh("chat"), folder: project.folder, cli: c, with: map[string]any{"space_id": w.space}}}
	if !real {
		l.played()
	}
	began := time.Now()
	step := func(name string, run func(t *testing.T)) {
		at := time.Now()
		if !t.Run(name, run) {
			t.Logf("after %s the turns are %v", name, w.app.turns(l.id))
		}
		t.Logf("%s by %s %s in %.0f s", name, c.engine, c.cheapest, time.Since(at).Seconds())
	}

	step("stop", func(t *testing.T) {
		turn := l.begin("Remember the word walnut. Then run ./slowly.sh stop 90 and wait until it ends.")
		pid := l.slow("stop")
		at := time.Now()
		var how any
		l.threads(map[string]any{"ask": "stop", "id": turn, "force": false}, &how)
		if state := l.over(turn); state != "stopped" {
			t.Errorf("the stopped turn is %s", state)
		}
		t.Logf("it stopped in %.1f s", time.Since(at).Seconds())
		for end := time.Now().Add(10 * time.Second); lives(pid) && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		}
		if lives(pid) || l.read("ended-stop.txt") != "" {
			t.Error("what the agent ran goes on after it was stopped")
		}
	})

	step("resume, two in a row and steer", func(t *testing.T) {
		first := l.begin("Write only the word you were told to remember into word.txt, as one line. After that run ./slowly.sh steer 12 and wait until it ends.")
		second := l.begin("Add a second line to word.txt with the word apple.")
		l.slow("steer")
		if state := w.app.ticket(second).State; state != "waiting" {
			t.Errorf("the second message is %s while the first is worked on", state)
		}
		taken := l.steers(first, "One more thing: also write the word pear into steered.txt before you finish.")
		t.Logf("it took more along while it worked: %v", taken)
		if state := l.over(first); state != "done" {
			t.Errorf("the first message is %s", state)
		}
		if got := strings.TrimSpace(l.read("steered.txt")); taken && got != "pear" {
			t.Errorf("steered.txt holds %q when the steered turn is over", got)
		}
		if state := l.over(second); state != "done" {
			t.Errorf("the second message is %s", state)
		}
		if got := strings.Fields(l.read("word.txt")); fmt.Sprint(got) != "[walnut apple]" {
			t.Errorf("word.txt holds %v", got)
		}
	})

	step("a helper, and a message to another agent", func(t *testing.T) {
		asker := &life{project: project, real: real, chat: &chat{world: w, id: fresh("chat"), folder: project.folder, cli: c, with: map[string]any{"space_id": w.space}}}
		turn := asker.begin(fmt.Sprintf(`Use Misty's tools for both steps. 1. Start one agent, %s, in this folder with the task: Write the word plum into helper.txt. Wait until it is done. `+
			`2. Ask the agent in the chat %s this, and wait for its reply: Which fruit or nut did I tell you to remember? Answer with that word only. Then write its reply into reply.txt.`, c.engine, l.id))
		if state := asker.over(turn); state != "done" {
			t.Errorf("the turn is %s", state)
		}
		if got := strings.TrimSpace(l.read("helper.txt")); got != "plum" {
			t.Errorf("helper.txt holds %q", got)
		}
		if got := strings.ToLower(l.read("reply.txt")); !strings.Contains(got, "walnut") {
			t.Errorf("reply.txt holds %q", got)
		}
		asked := 0
		for _, now := range w.app.turns(l.id) {
			if now.StartedBy == "message" && now.State == "done" {
				asked++
			}
		}
		if asked != 1 {
			t.Errorf("the other agent answered %d messages: %v", asked, w.app.turns(l.id))
		}
		for _, step := range w.app.did(turn) {
			t.Log(step)
		}
	})
	step("the background program ends", func(t *testing.T) {
		turn := l.begin("Run ./slowly.sh crash 90 and wait until it ends.")
		pid := l.slow("crash")
		w.crash()
		at := time.Now()
		w.restart()
		l.until("the turn is settled", func() bool { return l.outcome(turn) != "" })
		t.Logf("%.1f s after it started again the turn is %s: %s", time.Since(at).Seconds(), w.app.ticket(turn).State, w.app.ticket(turn).Why)
		if state := w.app.ticket(turn).State; state == "done" || state == "stopped" {
			t.Errorf("the turn that was cut off is %s", state)
		}
		for end := time.Now().Add(20 * time.Second); lives(pid) && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		}
		if lives(pid) {
			t.Error("what the agent ran goes on without Misty")
		}
		if times := strings.Count(l.read("begun-crash.txt"), "\n"); times != 1 {
			t.Errorf("the cut off job was begun %d times", times)
		}
		if state := l.over(l.begin("Write only the word you were told to remember at the very start into after.txt.")); state != "done" {
			t.Errorf("the next message is %s", state)
		}
		if got := strings.TrimSpace(l.read("after.txt")); got != "walnut" {
			t.Errorf("after.txt holds %q", got)
		}
	})

	t.Logf("all of it in %.0f s", time.Since(began).Seconds())
	w.cleanLogs(server)
}

// played is what the stand-in does in TestLife. It knows the word only when it is in the session that was told it.
func (l *life) played() {
	told := ""
	word := func(turn *turn) string {
		if turn.Session == told {
			return "walnut"
		}
		return "unknown"
	}
	brain := l.brain
	brain.when("Remember the word walnut", func(turn *turn) string {
		told = turn.Session
		turn.shell("./slowly.sh stop 90")
		return "It is over."
	})
	brain.when("the word you were told to remember", func(turn *turn) string {
		turn.shell("echo " + word(turn) + " > word.txt; ./slowly.sh steer 3")
		if more := turn.steered(); strings.Contains(more, "pear") {
			turn.shell("echo pear > steered.txt")
		}
		return "Written."
	})
	brain.when("Add a second line", func(turn *turn) string { turn.shell("echo apple >> word.txt"); return "Added." })
	brain.when("./slowly.sh crash", func(turn *turn) string { turn.shell("./slowly.sh crash 90"); return "It is over." })
	brain.when("remember at the very start", func(turn *turn) string { turn.shell("echo " + word(turn) + " > after.txt"); return "Written." })
	brain.when("Write the word plum", func(turn *turn) string { turn.shell("echo plum > helper.txt"); return "Written." })
	brain.when("Which fruit or nut", func(turn *turn) string { return word(turn) })
	brain.when("Then write its reply into reply.txt", func(turn *turn) string {
		turn.tool("agents_start", args{"tasks": []any{args{"agent": "claude", "task": "Write the word plum into helper.txt.", "title": "Plum", "projectId": l.project.folder}}})
		turn.tool("agents_wait", nil)
		said := turn.tool("agents_send_message", args{"targetConversationId": l.id, "body": "Which fruit or nut did I tell you to remember?", "waitForReply": true, "timeoutSecs": 30})
		if !said.OK {
			return said.String()
		}
		turn.shell("echo " + said.str("reply_body") + " > reply.txt")
		return "Both are done."
	})
}
