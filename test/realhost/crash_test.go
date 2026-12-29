package realhost

import (
	"strings"
	"testing"
)

// An agent's own program may end in the middle of its work. Its job has failed, whoever waits for it hears so, and the
// same conversation goes on with the next message.
func TestAnAgentThatCrashes(t *testing.T) {
	w := newWorld(t)
	b, helper := w.newBot("Ada", nil), w.newBot("Ben", nil)
	w.brain.when("Fall over", func(turn *turn) string { turn.crash(); return "" })
	w.brain.when("Go on", func(*turn) string { return "It works again" })

	fell := w.tell(w.mac, b, "Fall over")
	w.until("the job has failed", func() bool { return w.jobState(fell) == "failed" })
	if state := w.runState("queued_" + fell); state != "failed" {
		t.Errorf("its run is %q", state)
	}
	if why := w.one(`SELECT stop_reason FROM owner_bot_jobs WHERE id=$1`, "queued_"+fell); why == "" {
		t.Error("the job doesn't say why it failed")
	}
	next := w.tell(w.mac, b, "Go on")
	w.until("the Bot goes on", func() bool { return w.jobState(next) == "completed" })

	c := w.ownChat(nil)
	w.brain.when("Hand it over", func(turn *turn) string {
		turn.reads("", "bots")
		if given := turn.tool("bots_delegate", map[string]any{"toBotId": helper.id, "prompt": "Fall over"}); !given.OK {
			t.Errorf("handing work over: %s", given)
		}
		return "Ben does it"
	})
	c.say("Hand it over")
	var heard string
	w.brain.when("[WAKE EVENTS", func(turn *turn) string { heard = turn.Prompt; return "I see" })
	c.ends(c.follows())
	if !strings.Contains(heard, "stopped working before it was done") {
		t.Errorf("the chat hears %q", heard)
	}
	if how := c.ends(c.begin("Fall over")); how != "failed" {
		t.Errorf("a crashed chat turn is %q", how)
	}
}
