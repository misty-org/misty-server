package realhost

import (
	"strings"
	"testing"
	"time"
)

// Two people have a Note open while an agent of one of them writes in it. Each sees the others without opening it again,
// and nothing anyone typed is lost.
func TestLiveNote(t *testing.T) {
	p := newPair(t)
	p.owner.withRooms()
	in := func(more map[string]any) map[string]any { more["spaceId"] = p.space; return more }
	c := p.owner.ownChat(map[string]any{"space_id": p.space})
	for _, w := range []*world{p.owner, p.mate} {
		w.twoFactor()
		w.whoeverAsks(w.mac, "allowed_once")
	}
	var note string
	p.owner.brain.when("Make a note", func(turn *turn) string {
		turn.reads(p.space, "library")
		made := turn.tool("notebook_create", in(map[string]any{"title": "Taps", "markdown": "We need a tap."}))
		if note = made.id(); note == "" {
			t.Errorf("no Note: %s", made)
		}
		return "Made"
	})
	c.say("Make a note")
	p.owner.ask(p.owner.mac, "PATCH", "/spaces/"+p.space+"/artifacts/"+note, map[string]any{"shared": true}, nil)
	one, two := p.owner.has(note, "note"), p.mate.has(note, "note")
	one.opens()
	two.opens()
	one.does("type", " Owner first.", 0)
	two.does("type", " Mate first.", 0)
	for _, w := range []*window{one, two} {
		w.shows("We need a tap.", "Owner first.", "Mate first.")
	}

	// Both go on typing while the mate's agent writes.
	stop, over := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		for ; ; n++ {
			select {
			case <-stop:
				over <- n
				return
			case <-time.After(150 * time.Millisecond):
				one.does("type", " o"+letter(n)+".", 0)
				two.does("type", " m"+letter(n)+".", 0)
			}
		}
	}()
	p.mate.brain.when("Write in it", func(turn *turn) string {
		turn.reads(p.space, "library")
		for _, line := range []string{"Brass lasts longest.", "Steel is cheaper."} {
			if said := turn.tool("notebook_write", in(map[string]any{"artifactId": note, "markdown": line})); !said.OK {
				t.Errorf("writing: %s", said)
			}
		}
		return "Written"
	})
	began := time.Now()
	mates := p.mate.ownChat(map[string]any{"space_id": p.space})
	if how := mates.say("Write in it"); how != "done" {
		t.Errorf("the agent ends %q", how)
	}
	for _, w := range []*window{one, two} {
		w.shows("Brass lasts longest.", "Steel is cheaper.")
	}
	t.Logf("both see what the agent wrote %.1f s after it was asked", time.Since(began).Seconds())
	close(stop)
	typed := <-over
	for _, w := range []*window{one, two} {
		w.until("nothing waits to be saved", func() bool { return !w.sees().Unsaved })
		now := w.sees()
		for n := range typed {
			if !strings.Contains(now.Text, " o"+letter(n)+".") || !strings.Contains(now.Text, " m"+letter(n)+".") {
				t.Errorf("%s lost keys of round %d", w.person.Username, n)
			}
		}
		for _, line := range []string{"Brass lasts longest.", "Steel is cheaper."} {
			if strings.Count(now.Text, line) != 1 {
				t.Errorf("%s sees %q %d times", w.person.Username, line, strings.Count(now.Text, line))
			}
		}
		if len(now.Notices) > 0 {
			t.Errorf("%s was told %q", w.person.Username, now.Notices)
		}
	}
	p.lands(t, note, typed)
	p.leaves(t, note, two)
}

func letter(n int) string { return strings.Repeat("x", n/26) + string(rune('a'+n%26)) }

// lands says that the saved file has everything too, and that its history names whose agent wrote what.
func (p *pair) lands(t *testing.T, note string, typed int) {
	t.Helper()
	again := p.owner.has(note, "note")
	again.opens()
	again.shows("Brass lasts longest.", "Steel is cheaper.", " o"+letter(typed-1)+".", " m"+letter(typed-1)+".")
	byAgent := 0
	for _, row := range p.owner.rows(`SELECT saved_by_user_id,actor_kind,actor_agent_label,actor_run_id FROM space_artifact_versions WHERE artifact_id=$1 ORDER BY version`, note) {
		t.Logf("version: %q", row)
		if row[0] == p.mate.person.ID && row[1] == "agent" && row[3] != "" {
			byAgent++
		}
	}
	if byAgent != 2 {
		t.Errorf("the history names the mate's agent for %d versions, and it wrote 2", byAgent)
	}
}

// leaves takes the mate out of the Space. Their window closes at once, and it stays closed for the third person.
func (p *pair) leaves(t *testing.T, file string, two *window) {
	t.Helper()
	p.owner.ask(p.owner.mac, "DELETE", "/spaces/"+p.space+"/members/"+p.mate.person.ID, nil, nil)
	p.owner.until("the mate's window is closed", func() bool { return two.sees().Lost != "" })
	p.mate.closed("GET", "/spaces/"+p.space+"/artifacts/"+file+"/content", nil)
	p.owner.door.allow(` 40[349] `)
}

// The same with a board.
func TestLiveBoard(t *testing.T) {
	p := newPair(t)
	p.owner.withRooms()
	for _, w := range []*world{p.owner, p.mate} {
		w.twoFactor()
		w.whoeverAsks(w.mac, "allowed_once")
	}
	board := p.owner.board("Kitchen")
	one, two := p.owner.has(board, "whiteboard"), p.mate.has(board, "whiteboard")
	one.opens()
	two.opens()
	saved := func() {
		t.Helper()
		one.until("it is saved", func() bool { return !one.sees().Unsaved && !two.sees().Unsaved })
	}
	one.does("draw", "sink", 1)
	two.shows("sink")
	saved()
	p.mate.brain.when("Draw in it", func(turn *turn) string {
		turn.reads(p.space, "library")
		if said := turn.tool("canvas_draw", map[string]any{"spaceId": p.space, "artifactId": board,
			"elements": []any{map[string]any{"type": "rectangle", "id": "shelf", "x": 400, "y": 0}}}); !said.OK {
			t.Errorf("drawing: %s", said)
		}
		return "Drawn"
	})
	p.mate.ownChat(map[string]any{"space_id": p.space}).say("Draw in it")
	for _, w := range []*window{one, two} {
		if missing := w.misses("shelf"); missing {
			t.Errorf("%s doesn't see what the agent drew", w.person.Username)
		}
	}
	// The next one who draws saves the whole board, and then both draw at the same moment.
	one.does("draw", "lamp", 3)
	saved()
	if now := p.owner.contentIn(p.space, board); !strings.Contains(now, `"shelf"`) || !strings.Contains(now, `"lamp"`) {
		t.Errorf("what the agent drew was saved over: %s", now)
	}
	one.does("draw", "pipe", 4)
	two.does("draw", "tap", 5)
	saved()
	for _, w := range []*window{one, two} {
		if told := w.sees().Notices; len(told) > 0 {
			t.Errorf("%s was told %q", w.person.Username, told)
		}
	}
	if now := p.owner.contentIn(p.space, board); !strings.Contains(now, `"pipe"`) || !strings.Contains(now, `"tap"`) {
		t.Errorf("the saved board is %s", now)
	}
	p.leaves(t, board, two)
}

// A real agent of the mate writes in the Note and draws on the board that both people have open, when MISTY_REAL_CLI is
// mixed: Antigravity in the Note and Claude on the board.
func TestLiveFilesByRealAgents(t *testing.T) {
	p := newPair(t)
	p.owner.withRooms()
	for _, w := range []*world{p.owner, p.mate} {
		w.twoFactor()
		w.whoeverAsks(w.mac, "allowed_once")
	}
	var note string
	p.owner.brain.when("Make a note", func(turn *turn) string {
		turn.reads(p.space, "library")
		note = turn.tool("notebook_create", map[string]any{"spaceId": p.space, "title": "Taps", "markdown": "We need a tap."}).id()
		return "Made"
	})
	p.owner.ownChat(map[string]any{"space_id": p.space}).say("Make a note")
	p.owner.ask(p.owner.mac, "PATCH", "/spaces/"+p.space+"/artifacts/"+note, map[string]any{"shared": true}, nil)
	board := p.owner.board("Kitchen")
	writer, real := p.mate.mixed("agy")
	drawer, _ := p.mate.mixed("claude")
	if !real {
		p.mate.brain.when("Brass lasts", func(turn *turn) string {
			turn.reads(p.space, "library")
			turn.tool("notebook_write", map[string]any{"spaceId": p.space, "artifactId": note, "markdown": "Brass lasts longest."})
			return "Written"
		})
		p.mate.brain.when("shelf", func(turn *turn) string {
			turn.reads(p.space, "library")
			turn.tool("canvas_draw", map[string]any{"spaceId": p.space, "artifactId": board,
				"elements": []any{map[string]any{"type": "rectangle", "id": "shelf", "x": 400, "y": 0}}})
			return "Drawn"
		})
	}
	for _, job := range []struct {
		cli              cli
		file, kind       string
		order, mine, its string
		ask              string
	}{
		{writer, note, "note", "type", " Owner types.", "Brass lasts longest.", `add this line at the end of the Note "Taps" (ID ` + note + `) with notebook_write: Brass lasts longest.`},
		{drawer, board, "whiteboard", "draw", "sink", "shelf", `draw one rectangle with the id "shelf" at x 400, y 0 on the whiteboard "Kitchen" (ID ` + board + `) with canvas_draw.`},
	} {
		one, two := p.owner.has(job.file, job.kind), p.mate.has(job.file, job.kind)
		one.opens()
		two.opens()
		c := p.mate.ownChat(map[string]any{"space_id": p.space})
		c.cli = job.cli
		turn := c.begin(`Use Misty's tools. In the Space "Work" (ID ` + p.space + `), ` + job.ask + " Do nothing else.")
		one.does(job.order, job.mine, 1)
		c.untilWithin(4*time.Minute, "the agent is done", func() bool { return c.outcome(turn) != "" })
		if how := c.outcome(turn); how != "done" {
			t.Errorf("%s ends %q", job.cli.engine, how)
		}
		for _, w := range []*window{one, two} {
			if w.misses(job.its) || w.misses(job.mine) {
				t.Errorf("%s sees %q after %s", w.person.Username, w.sees().Text, job.cli.engine)
			}
		}
		t.Logf("%s: %q", job.cli.engine, p.owner.rows(`SELECT saved_by_user_id=$2,actor_kind,actor_agent_label FROM space_artifact_versions WHERE artifact_id=$1 ORDER BY version`, job.file, p.mate.person.ID))
	}
	p.owner.door.allow(` 40[349] `)
}
