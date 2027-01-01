package realhost

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Stop all Bots holds every Bot and nothing else, and each works again once its owner signed for it.
func TestStopAllBots(t *testing.T) {
	for _, from := range []string{"the phone", "Misty on the computer"} {
		t.Run(from, func(t *testing.T) {
			w := newWorld(t)
			w.twoFactor()
			never := make(chan struct{})
			gone, chatDone := make(chan struct{}), make(chan struct{})
			w.brain.when("Paint the hall", func(turn *turn) string {
				defer close(gone)
				turn.works(never)
				return "Painted"
			})
			w.brain.when("Sweep the yard", func(turn *turn) string {
				turn.works(chatDone)
				return "Swept"
			})
			first, second := w.newBot("Ada", nil), w.newBot("Ben", nil)
			job := w.tell(w.phone, first, "Paint the hall")
			c := w.ownChat(nil)
			run := c.begin("Sweep the yard")
			w.until("both work", func() bool { return w.brain.got("Paint the hall")+w.brain.got("Sweep the yard") == 2 })

			w.door.allow(` 409 `)
			if from != "the phone" {
				if answer := w.app.must("StopAllBots"); !strings.Contains(string(answer), "Count") {
					t.Fatalf("stopping answered %s", answer)
				}
			}
			w.ask(w.phone, http.MethodPost, "/me/bot-controls/stop-all", map[string]any{}, nil)
			select {
			case <-gone:
			case <-time.After(20 * time.Second):
				t.Fatal("a Bot goes on after every Bot was stopped")
			}
			w.until("the job is stopped", func() bool { return w.jobState(job) == "stopped" })
			close(chatDone)
			if how := c.ends(run); how != "done" {
				t.Fatalf("the ordinary chat was stopped too: %s", how)
			}

			// Neither works before its owner confirms it, and the message says so.
			held := w.tell(w.phone, first, "Paint the shed")
			w.until("the message is refused", func() bool {
				return strings.Contains(w.one(`SELECT refusal FROM owner_queued_messages WHERE id=$1`, held), "onfirm")
			})
			w.saveBot(first, nil)
			w.brain.when("Paint the fence", func(*turn) string { return "Painted" })
			again := w.tell(w.phone, first, "Paint the fence")
			w.until("the confirmed Bot works", func() bool { return w.jobState(again) == "completed" })
			other := w.tell(w.phone, second, "Paint the gate")
			w.until("the other Bot is still held", func() bool {
				return strings.Contains(w.one(`SELECT refusal FROM owner_queued_messages WHERE id=$1`, other), "onfirm")
			})
			if n := w.brain.got("Paint the shed") + w.brain.got("Paint the gate"); n != 0 {
				t.Fatalf("held Bots started %d jobs", n)
			}
			w.door.allow(` 403 `)
			// The program ends the two jobs that their Bots weren't allowed to begin, so the server never had them.
			ended := 0
			w.until("the held jobs are ended", func() bool { ended += w.door.allow(`/jobs/queued_\w+/complete 404 `); return ended == 2 })
		})
	}
}
