package realhost

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// quietFor makes the server believe it heard nothing of a job for so many minutes.
func (w *world) quietFor(job string, minutes int) {
	w.Helper()
	if w.one(`UPDATE owner_bot_jobs SET last_heartbeat_at=now()-make_interval(mins=>$2) WHERE id=$1 RETURNING id`, job, minutes) != job {
		w.Fatalf("there is no job %s", job)
	}
}

// looksForLostJobs does what the server does every minute.
func (w *world) looksForLostJobs() {
	w.Helper()
	if _, err := w.server.Database.InterruptStaleBotJobs(w.Context(), time.Now().Add(-10*time.Minute)); err != nil {
		w.Fatal(err)
	}
}

func (w *world) heardLately(job string) bool {
	return w.one(`SELECT (last_heartbeat_at > now()-interval '1 minute')::text FROM owner_bot_jobs WHERE id=$1`, job) == "true"
}

// A job may take hours. Its computer keeps saying it goes on, so the server never gives it up.
func TestALongJobGoesOn(t *testing.T) {
	w := newWorld(t)
	b := w.newBot("Ada", nil)
	enough := make(chan struct{})
	w.brain.when("Paint the house", func(turn *turn) string { turn.works(enough); return "Painted" })
	message := w.tell(w.mac, b, "Paint the house")
	job := "queued_" + message
	w.until("the agent works", func() bool { return w.brain.got("Paint the house") == 1 })
	for range 2 {
		w.quietFor(job, 9)
		w.until("the computer says that it goes on", func() bool { return w.heardLately(job) })
		w.looksForLostJobs()
		if state := w.jobState(message); state != "running" {
			t.Fatalf("a job that goes on is %q", state)
		}
	}
	close(enough)
	w.until("the job is done", func() bool { return w.jobState(message) == "completed" })
	if n := w.brain.got("Paint the house"); n != 1 {
		t.Fatalf("the agent was asked %d times", n)
	}
}

// A computer without a network goes quiet, and the server gives its job up. When the network comes back, the job goes
// on where it is and its end counts, if nothing else began in that conversation.
func TestAJobGivenUpTooEarlyIsTakenUpAgain(t *testing.T) {
	w := newWorld(t)
	b := w.newBot("Ada", nil)
	enough := make(chan struct{})
	w.brain.when("Paint the house", func(turn *turn) string { turn.works(enough); return "Painted" })
	w.brain.when("Water the plants", func(*turn) string { return "Watered" })
	message := w.tell(w.mac, b, "Paint the house")
	w.until("the agent works", func() bool { return w.brain.got("Paint the house") == 1 })
	w.door.setDown(true)
	w.quietFor("queued_"+message, 11)
	w.looksForLostJobs()
	if state := w.jobState(message); state != "interrupted" {
		t.Fatalf("a lost job is %q", state)
	}
	w.door.setDown(false)
	w.until("the job is taken up again", func() bool { return w.jobState(message) == "running" })
	close(enough)
	w.until("the job is done", func() bool { return w.jobState(message) == "completed" })
	next := w.tell(w.mac, b, "Water the plants")
	w.until("the next one is done", func() bool { return w.jobState(next) == "completed" })
	if n := w.brain.got("Paint the house"); n != 2 {
		t.Errorf("the agent was asked %d times", n-1)
	}
	w.door.allow(` 40[349] `)
}

// The same with a message that waits. A Bot does one job at a time, so whichever goes on, the two never overlap and
// each is done at most once.
func TestAConversationGoesOnAfterALostJob(t *testing.T) {
	w := newWorld(t)
	b := w.newBot("Ada", nil)
	enough := make(chan struct{})
	var working, together atomic.Int64
	at := func(play func()) {
		together.Store(max(together.Load(), working.Add(1)))
		play()
		working.Add(-1)
	}
	w.brain.plays(func(turn *turn) string {
		if strings.HasSuffix(strings.TrimSpace(turn.Prompt), "Water the plants") {
			at(func() { time.Sleep(500 * time.Millisecond) })
			return "Watered"
		}
		at(func() { turn.works(enough) })
		return "Painted"
	})
	first := w.tell(w.mac, b, "Paint the house")
	w.until("the agent works", func() bool { return working.Load() == 1 })
	second := w.tell(w.mac, b, "Water the plants")
	w.door.setDown(true)
	w.quietFor("queued_"+first, 11)
	w.looksForLostJobs()
	if state := w.jobState(first); state != "interrupted" {
		t.Fatalf("a lost job is %q", state)
	}
	w.door.setDown(false)
	time.Sleep(35 * time.Second)
	close(enough)
	w.until("the message that waited is done", func() bool { return w.jobState(second) == "completed" })
	w.until("the first job has an end", func() bool { state := w.jobState(first); return state != "running" && state != "queued" })
	t.Logf("the first job is %s", w.jobState(first))
	if together.Load() != 1 {
		t.Errorf("%d jobs of one conversation ran at the same moment", together.Load())
	}
	if n := len(w.brain.heard()); n != 2 {
		t.Errorf("the agent was asked %d times, not twice", n)
	}
	w.door.allow(` 40[349] `)
}
