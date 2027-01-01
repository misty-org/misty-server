package realhost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// crew is one person with two computers that both have the project, and a chat on the Mac whose agent hands out work.
type crew struct {
	mac, laptop *world
	here, there *project
	chat        *chat
}

func newCrew(t *testing.T) *crew {
	t.Helper()
	c := &crew{mac: newWorld(t)}
	c.mac.twoFactor()
	c.laptop = c.mac.another("Laptop")
	c.here, c.there = c.mac.newProject("site"), c.laptop.newProject("site")
	c.mac.write(filepath.Join(c.here.folder, "taps.txt"), "red\nblue\ngreen\n", 0o600)
	c.laptop.write(filepath.Join(c.there.folder, "hooks.txt"), "one\ntwo\nthree\nfour\n", 0o600)
	for _, p := range []*project{c.here, c.there} {
		p.git(p.folder, "add", "-A")
		p.git(p.folder, "commit", "-q", "-m", "Count these")
	}
	c.mac.openMisty(c.here)
	c.laptop.openMisty(c.there)
	c.mac.whoeverAsks(c.mac.mac, "allowed_once")
	c.chat = c.mac.ownChatIn(c.here)
	return c
}

// hands is the work for two agents, one here and one on the laptop.
func (c *crew) hands(near, far string) map[string]any {
	return map[string]any{"tasks": []any{
		map[string]any{"agent": "claude", "title": "Taps", "task": near, "projectId": c.here.folder},
		map[string]any{"agent": "claude", "title": "Hooks", "task": far, "projectId": "site", "targetHostId": c.laptop.mac.id}}}
}

// quiet waits until nothing of this person runs or waits anymore on either computer.
func (c *crew) quiet() {
	c.mac.Helper()
	c.mac.until("nothing runs anymore", func() bool {
		return c.mac.count(`SELECT count(*) FROM owner_runs WHERE owner_user_id=$1 AND state='running'`, c.mac.person.ID) == 0
	})
}

// One agent plans, and hands half of the work to an agent on the laptop. Both results come back to its chat, where it puts
// them together. Each part runs once and where it was meant to.
func TestOnePersonsAgentsCoordinate(t *testing.T) {
	c := newCrew(t)
	var told []string
	t.Cleanup(func() {
		for _, one := range told {
			t.Logf("the first agent was told: %s", tail(one, 900))
		}
	})
	c.mac.brain.when("Plan the kitchen", func(turn *turn) string {
		turn.reads("", "my_work", "bots")
		if said := turn.tool("agents_start", c.hands("Count the taps", "Count the hooks")); !said.OK {
			t.Errorf("handing out work: %s", said)
		}
		return "Two agents count"
	})
	c.mac.brain.when("[WAKE EVENTS", func(turn *turn) string {
		told = append(told, turn.Prompt)
		all := strings.Join(told, "\n")
		if strings.Contains(all, "3 taps") && strings.Contains(all, "4 hooks") {
			turn.shell("echo 3 taps, 4 hooks >> total.txt")
		}
		return "Noted"
	})
	c.mac.brain.when("Count the taps", func(turn *turn) string { return "There are" + count(turn, "taps.txt") + " taps" })
	c.laptop.brain.when("Count the hooks", func(turn *turn) string { return "There are" + count(turn, "hooks.txt") + " hooks" })
	c.chat.say("Plan the kitchen")
	c.mac.untilWithin(40*time.Second, "both results are merged", func() bool { return c.mac.read(c.here, "total.txt") != "" })
	c.quiet()
	if total := c.mac.read(c.here, "total.txt"); total != "3 taps, 4 hooks\n" {
		t.Errorf("the result is %q", total)
	}
	if near, far, wrong := c.mac.brain.got("Count the taps"), c.laptop.brain.got("Count the hooks"), c.mac.brain.got("Count the hooks"); near != 1 || far != 1 || wrong != 0 {
		t.Errorf("the parts ran %d and %d times, and %d times on the wrong computer", near, far, wrong)
	}
	c.mac.door.allow(` 409 `)
}

// The same with real agents when MISTY_REAL_CLI is mixed: Claude plans, Codex counts here and Claude counts on the laptop.
func TestOnePersonsRealAgentsCoordinate(t *testing.T) {
	c := newCrew(t)
	planner, real := c.mac.mixed("claude")
	if !real {
		t.Skip("TestOnePersonsAgentsCoordinate does it with stand-ins")
	}
	c.mac.mixed("codex")
	c.laptop.mixed("claude")
	c.chat.cli = planner
	first := c.chat.begin(`Use Misty's agents_start tool once to start two agents. One is "codex" in the folder ` + c.here.folder +
		`, with the task: count the lines of taps.txt and say the number. The other is "claude" on my other computer (targetHostId ` + c.laptop.mac.id +
		`, projectId "site"), with the task: count the lines of hooks.txt and say the number. Don't count anything yourself. Their results come back to this chat. ` +
		`When you have both numbers, write only their sum into ` + filepath.Join(c.here.folder, "total.txt") + `.`)
	c.mac.untilWithin(6*time.Minute, "the sum is written", func() bool { return c.mac.read(c.here, "total.txt") != "" })
	c.quiet()
	if total := strings.TrimSpace(c.mac.read(c.here, "total.txt")); total != "7" {
		t.Errorf("the sum is %q", total)
	}
	for _, run := range c.mac.rows(`SELECT id,state,COALESCE(parent_run_id,'') FROM owner_runs WHERE owner_user_id=$1`, c.mac.person.ID) {
		t.Logf("run: %q", run)
	}
	if n := c.mac.count(`SELECT count(*) FROM owner_runs WHERE owner_user_id=$1 AND (id LIKE 'agent_%' OR id LIKE 'rspawn_%')`, c.mac.person.ID); n != 2 {
		t.Errorf("%d agents were started", n)
	}
	t.Log("the first turn was ", c.chat.outcome(first))
	c.mac.door.allow(` 409 `)
}

// The laptop can't do its part. The agent that asked hears that right away and doesn't wait for it.
func TestAFarAgentThatCantStart(t *testing.T) {
	c := newCrew(t)
	c.mac.brain.when("Plan the kitchen", func(turn *turn) string {
		turn.reads("", "my_work", "bots")
		began := time.Now()
		said := turn.tool("agents_start", map[string]any{"tasks": []any{map[string]any{
			"agent": "claude", "title": "Hooks", "task": "Count the hooks", "projectId": "attic", "targetHostId": c.laptop.mac.id}}})
		if said.OK || !strings.Contains(said.Error+said.Text, "attic") {
			t.Errorf("a folder that the laptop doesn't have, after %.1f s: %s", time.Since(began).Seconds(), said)
		}
		return "It can't"
	})
	c.chat.say("Plan the kitchen")
	c.quiet()
}

// Two agents on two computers answer every message with another one. That ends by itself, as it does on one computer.
func TestAgentsOnTwoComputersStopTalking(t *testing.T) {
	c := newCrew(t)
	other := c.laptop.ownChatIn(c.there)
	c.laptop.brain.when("Hello", func(*turn) string { return "Hi" })
	other.say("Hello")
	refused := make(chan string, 2)
	talk := func(to *chat, device string) func(*turn) string {
		return func(turn *turn) string {
			if said := turn.tool("agents_send_message", map[string]any{"targetConversationId": to.id, "targetDeviceId": device, "body": "Ping back"}); !said.OK {
				refused <- said.String()
			}
			return "Sent"
		}
	}
	c.mac.brain.when("Ping", talk(other, c.laptop.mac.id))
	c.laptop.brain.when("Ping", talk(c.chat, c.mac.mac.id))
	c.chat.begin("Ping")
	passed := func() int { return c.mac.brain.got("Ping") + c.laptop.brain.got("Ping") }
	t.Cleanup(func() { t.Logf("%d messages", passed()) })
	c.mac.untilWithin(3*time.Minute, "someone stops them", func() bool { return len(refused) > 0 || passed() > 80 })
	if len(refused) == 0 {
		t.Error("they never stop by themselves")
		gone := func(*turn) string { return "Enough" }
		c.mac.brain.when("Ping", gone)
		c.laptop.brain.when("Ping", gone)
	} else {
		t.Log(<-refused)
	}
	c.quiet()
}

// count is how many lines a file has, as the agent's shell says it.
func count(turn *turn, file string) string {
	var said string
	_ = json.Unmarshal(turn.shell("wc -l < "+file).Result, &said)
	return " " + strings.TrimSpace(said)
}

func (w *world) read(p *project, file string) string {
	raw, _ := os.ReadFile(filepath.Join(p.folder, file))
	return string(raw)
}
