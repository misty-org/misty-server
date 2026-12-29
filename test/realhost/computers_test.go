package realhost

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

// reach asks another of the person's computers for something, as Misty does from a device of theirs.
func (w *world) reach(from *device, computer *world, op string, args map[string]any) map[string]any {
	w.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		w.Fatal(err)
	}
	id := fresh("req_00000000000000")
	var answer map[string]any
	w.ask(from, http.MethodPost, "/me/computers/"+computer.mac.id+"/requests", map[string]any{"request_id": id, "op": op,
		"args":  json.RawMessage(raw),
		"proof": from.Key.HostProof(security.HostRequest{RequestID: id, Target: computer.mac.id, Op: op, Args: raw})}, &answer)
	return answer
}

// Two computers of one person. A Bot on one hands work to a Bot on the other, which does it there and signs its answer. A
// quick question changes nothing and is answered right where it is asked.
func TestBotsOnTwoComputers(t *testing.T) {
	mac := newWorld(t)
	mac.twoFactor()
	laptop := mac.another("Laptop")
	asker, helper := mac.newBot("Ada", nil), laptop.newBot("Ben", nil)
	mac.brain.when("What is the answer?", func(*turn) string { return "It is 42." })
	laptop.brain.when("Count the taps", func(turn *turn) string {
		if where := turn.shell("pwd"); !strings.Contains(string(where.Result), laptop.dir) {
			t.Errorf("the work isn't done on the Bot's own computer: %s", where.Result)
		}
		return "Twelve taps"
	})
	mac.brain.when("Use Ben", func(turn *turn) string {
		turn.reads("", "bots")
		if said := turn.tool("bots_ask", map[string]any{"toBotId": helper.id, "question": "What is the answer?"}); !strings.Contains(said.str("answer"), "42") {
			t.Errorf("Ben's answer: %s", said)
		}
		if said := turn.tool("bots_delegate", map[string]any{"toBotId": helper.id, "prompt": "Count the taps"}); !said.OK {
			t.Errorf("handing work over: %s", said)
		}
		return "Ben counts."
	})
	mac.brain.when("[WAKE EVENTS", func(turn *turn) string {
		if !strings.Contains(turn.Prompt, "Twelve taps") {
			t.Errorf("Ada goes on without the answer: %s", turn.Prompt)
		}
		return "Ben counted twelve."
	})
	mac.tell(mac.mac, asker, "Use Ben")
	mac.until("Ada goes on with Ben's answer", func() bool { return mac.brain.got("[WAKE EVENTS") == 1 })
	mac.until("every job is done", func() bool {
		return mac.count(`SELECT count(*) FROM owner_bot_jobs WHERE owner_user_id=$1 AND state='completed'`, mac.person.ID) == 3
	})
	if here, there := mac.brain.got("Count the taps"), laptop.brain.got("Count the taps"); here != 0 || there != 1 {
		t.Fatalf("Ben's work ran %d times on the wrong computer and %d times on his own", here, there)
	}

	// Ben's computer goes off. His work waits for it, and nobody does it somewhere else.
	laptop.crash()
	mac.until("the server notices", func() bool {
		return mac.count(`SELECT count(*) FROM device_presence WHERE device_id=$1`, laptop.mac.id) == 0
	})
	mac.brain.when("Hand Ben more", func(turn *turn) string {
		turn.reads("", "bots")
		if said := turn.tool("bots_delegate", map[string]any{"toBotId": helper.id, "prompt": "Count the taps"}); !said.OK {
			t.Errorf("handing work to a Bot whose computer is off: %s", said)
		}
		return "Ben counts later."
	})
	last := mac.tell(mac.mac, asker, "Hand Ben more")
	mac.until("Ada is done", func() bool { return mac.jobState(last) == "completed" })
	time.Sleep(time.Second)
	if here, there := mac.brain.got("Count the taps"), laptop.brain.got("Count the taps"); here != 0 || there != 1 {
		t.Fatalf("with Ben's computer off, his work ran %d times here and %d times there", here, there-1)
	}
	mac.brain.when("[WAKE EVENTS", func(turn *turn) string {
		if !strings.Contains(turn.Prompt, "Twelve taps") {
			t.Errorf("Ada goes on without the later answer: %s", turn.Prompt)
		}
		return "Ben counted again."
	})
	laptop.startHost()
	laptop.app.connect(laptop.socket)
	mac.until("Ada goes on with Ben's later answer", func() bool { return laptop.brain.got("Count the taps") == 2 && mac.brain.got("[WAKE EVENTS") == 2 })
	mac.door.allow(` 409 `)
}

// The person sits at the laptop and has a chat in a project on the Mac. Its agent has Misty's tools there too.
func TestAChatOnAnotherComputer(t *testing.T) {
	mac := newWorld(t)
	mac.twoFactor()
	laptop := mac.addDevice("Laptop", "macos")
	mac.openAll(mac.space)
	team := mac.team()
	mac.app.must(map[string]any{"ProjectFoldersLinked": map[string]any{"folders": []string{mac.folder}, "ssh": []string{}}})
	turnOf := func(run, prompt string) map[string]any {
		return map[string]any{"project": true, "session": "chat-far", "run_id": run, "request_id": run, "provider": "claude",
			"location": mac.folder, "approval_policy": "accept-edits", "prompt": prompt}
	}
	mac.brain.when("Add a task", func(turn *turn) string {
		turn.reads(mac.space, "tasks")
		if said := turn.tool("teams_task_create", map[string]any{"spaceId": mac.space, "teamId": team, "title": "From afar"}); !said.OK {
			t.Errorf("a tool in a chat on another computer: %s", said)
		}
		return "Added"
	})
	run := fresh("run")
	answer := mac.reach(laptop, mac, "remote.turn.start", turnOf(run, "Add a task"))
	if answer["ok"] != true {
		t.Fatalf("the turn didn't start: %v", answer)
	}
	mac.until("the run ends", func() bool { return mac.runState(run) == "done" })
	if n := mac.tasks("From afar"); n != 1 {
		t.Fatalf("%d tasks", n)
	}
	// A folder that isn't open to the person's devices stays closed.
	closed := turnOf(fresh("run"), "Add a task")
	closed["location"] = mac.dir
	if answer := mac.reach(laptop, mac, "remote.turn.start", closed); answer["ok"] == true {
		t.Fatalf("an agent runs in a folder that is closed: %v", answer)
	}
	// Another person's computer isn't theirs to reach.
	other := joinWorld(t, mac.server, mac.base, mac.door, "Bo")
	if answer := mac.reach(laptop, other, "remote.turn.start", turnOf(fresh("run"), "Add a task")); answer["ok"] == true {
		t.Fatalf("another person's computer ran an agent: %v", answer)
	}
	if n := other.brain.got("Add a task"); n != 0 {
		t.Fatal("another person's computer ran an agent")
	}
}
