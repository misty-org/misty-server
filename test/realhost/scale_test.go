package realhost

import (
	"flag"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	manyBots  = flag.Int("bots", 40, "how many Bots work at once in TestManyAtOnce")
	manyChats = flag.Int("chats", 20, "how many chats work at once in TestManyAtOnce")
	manyTurns = flag.Int("turns", 5, "how many messages each of them gets")
)

// weight is what the background program needs at a moment.
type weight struct{ megabytes, threads, files, connections, agents int }

func (w weight) String() string {
	return fmt.Sprintf("%d MB, %d threads, %d open files, %d connections, %d agents", w.megabytes, w.threads, w.files, w.connections, w.agents)
}

func (w *world) weighs() weight {
	w.Helper()
	pid := strconv.Itoa(w.host.Process.Pid)
	lines := func(name string, args ...string) []string {
		out, _ := exec.Command(name, args...).Output()
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	kilobytes, _ := strconv.Atoi(strings.TrimSpace(lines("ps", "-o", "rss=", "-p", pid)[0]))
	agents := 0
	for _, line := range lines("ps", "-axo", "command=") {
		if strings.HasPrefix(line, w.dir+"/agents/claude") {
			agents++
		}
	}
	files, connections := 0, 0
	for _, line := range lines("lsof", "-nP", "-p", pid) {
		switch fields := strings.Fields(line); {
		case len(fields) > 4 && fields[4] == "REG":
			files++
		case len(fields) > 4 && strings.HasPrefix(fields[4], "IPv"):
			connections++
		}
	}
	return weight{kilobytes / 1024, len(lines("ps", "-M", "-p", pid)) - 1, files, connections, agents}
}

// timings are how long tools took, in the order they were called.
type timings struct {
	mu     sync.Mutex
	took   []time.Duration
	byName map[string][]time.Duration
}

func (s *timings) of(turn *turn, name string, args map[string]any) called {
	defer s.add(name, time.Now())
	return turn.tool(name, args)
}

func (s *timings) add(name string, began time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.took = append(s.took, time.Since(began))
	if s.byName == nil {
		s.byName = map[string][]time.Duration{}
	}
	s.byName[name] = append(s.byName[name], time.Since(began))
}

func share(took []time.Duration, percent int) time.Duration {
	sorted := slices.Sorted(slices.Values(took))
	return sorted[min(len(sorted)-1, len(sorted)*percent/100)].Round(time.Millisecond)
}

// tellWithRoom sends a Bot a message, and waits while a hundred others wait already, which is all that may.
func (w *world) tellWithRoom(b *bot, text string) string {
	w.Helper()
	for began := time.Now(); time.Since(began) < stepLimit; time.Sleep(50 * time.Millisecond) {
		id, status, answer := w.queue(w.mac, "bot.message", map[string]any{"session": b.chat, "bot_id": b.id, "text": text})
		if status < 300 {
			return id
		}
		if status != http.StatusInsufficientStorage {
			w.Fatalf("a message to %s = %d %s", b.name, status, answer)
		}
	}
	w.Fatal("the messages that wait never get fewer")
	return ""
}

// The background program works on eight of the person's chats at once, and keeps six programs open that have nothing to do
// (WORKERS in host/threads/mod.rs, MOST_IDLE in host/threads/runner.rs).
const (
	chatsAtOnce = 8
	staysOpen   = 6
)

// Nothing else holds agents back from working at the same moment: each of them stays until all the others are there too, and
// then uses its tools. A Bot needs one of the eight places to begin, so one is left free for them.
func TestEveryoneWorksAtTheSameMoment(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	w.team()
	working := min(*manyChats, chatsAtOnce-1)
	total := *manyBots + working
	var here sync.WaitGroup
	here.Add(total)
	var came, done atomic.Int64
	w.brain.plays(func(turn *turn) string {
		came.Add(1)
		here.Done()
		here.Wait()
		turn.reads(w.space, "tasks")
		if said := turn.tool("teams_task_list", map[string]any{"spaceId": w.space}); !said.OK {
			t.Errorf("a tool while everyone works: %s", said)
		}
		done.Add(1)
		return "Done"
	})
	began := time.Now()
	for n := range *manyBots {
		w.tellWithRoom(w.newBot(fmt.Sprint("Bot ", n), nil), "Go")
	}
	runs, chats := make([]string, working), make([]*chat, working)
	for n := range chats {
		chats[n] = w.ownChat(map[string]any{"space_ids": []string{w.space}})
		runs[n] = chats[n].begin("Go")
	}
	most := 0
	w.Cleanup(func() { t.Logf("%d of %d agents came", came.Load(), total) })
	w.untilWithin(time.Minute, "everyone is done", func() bool { most = max(most, w.weighs().agents); return done.Load() == int64(total) })
	for n, c := range chats {
		if how := c.ends(runs[n]); how != "done" {
			t.Errorf("a chat %s", how)
		}
	}
	w.until("every job is done", func() bool {
		return w.count(`SELECT count(*) FROM owner_bot_jobs WHERE owner_user_id=$1 AND state='completed'`, w.person.ID) == *manyBots
	})
	t.Logf("%d agents worked at the same moment, all done after %.1f s; %d of them seen as programs at once", total, time.Since(began).Seconds(), most)
}

// TestManyAtOnce has many Bots and chats of one person work on one computer at the same time, in the same Space. Each
// message is done once, in order, and once all is quiet the computer is as light as before.
func TestManyAtOnce(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	team := w.team()
	w.whoeverAsks(w.mac, "allowed_once")
	var tools timings
	var busy, most atomic.Int64
	var turns timings
	work := func(turn *turn, title string) string {
		say := func(name string, args map[string]any) called {
			said := tools.of(turn, name, args)
			if !said.OK {
				t.Errorf("%s: %s: %s", title, name, said)
			}
			return said
		}
		say("permissions_read", map[string]any{"page": "tasks", "spaceId": w.space})
		made := say("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": title})
		id := made.str("task", "id")
		if id == "" {
			id = made.str("id")
		}
		// Words for other people wait for the owner's yes, so the time that takes isn't the tool's.
		if said := turn.tool("teams_task_comment_add", map[string]any{"spaceId": w.space, "taskId": id, "body": "On it: " + title}); !said.OK {
			t.Errorf("%s: a comment: %s", title, said)
		}
		if read := say("teams_task_get", map[string]any{"spaceId": w.space, "taskId": id}); !strings.Contains(read.Text, title) {
			t.Errorf("%s reads another one's task: %s", title, read)
		}
		say("teams_task_update", map[string]any{"spaceId": w.space, "taskId": id, "status": "done"})
		return "Done " + title
	}
	w.brain.plays(func(turn *turn) string {
		most.Store(max(most.Load(), busy.Add(1)))
		defer busy.Add(-1)
		defer turns.add("a turn", time.Now())
		// What was said before comes first, so the last one is what this message asks for.
		title, _, _ := strings.Cut(turn.Prompt[strings.LastIndex(turn.Prompt, "[make ")+len("[make "):], "]")
		return work(turn, title)
	})

	before := w.weighs()
	bots := make([]*bot, *manyBots)
	for n := range bots {
		bots[n] = w.newBot(fmt.Sprint("Bot ", n), nil)
	}
	began := time.Now()
	var messages []string
	for step := range *manyTurns {
		for n, b := range bots {
			messages = append(messages, w.tellWithRoom(b, fmt.Sprintf("Please [make b%d.%d]", n, step)))
		}
	}
	for step := range *manyTurns {
		runs, chats := make([]string, *manyChats), make([]*chat, *manyChats)
		for n := range chats {
			chats[n] = w.ownChat(map[string]any{"space_ids": []string{w.space}})
			runs[n] = chats[n].begin(fmt.Sprintf("Please [make c%d.%d]", n, step))
		}
		for n, c := range chats {
			if how := c.ends(runs[n]); how != "done" {
				t.Errorf("a chat %s", how)
			}
		}
	}
	peak := w.weighs()
	done := func() int {
		return w.count(`SELECT count(*) FROM owner_bot_jobs WHERE owner_user_id=$1 AND state NOT IN ('queued','running','waiting') AND id LIKE 'queued_%'`, w.person.ID)
	}
	for done() < len(messages) && !t.Failed() {
		if now := w.weighs(); now.megabytes > peak.megabytes {
			peak = now
		}
		if time.Since(began) > 10*time.Minute {
			t.Fatalf("%d of %d jobs are done", done(), len(messages))
		}
		time.Sleep(200 * time.Millisecond)
	}
	took := time.Since(began)

	if n := w.count(`SELECT count(*) FROM owner_bot_jobs WHERE owner_user_id=$1 AND state<>'completed'`, w.person.ID); n != 0 {
		t.Errorf("%d jobs went wrong", n)
	}
	total := (*manyBots + *manyChats) * *manyTurns
	if made, titles := w.count(`SELECT count(*) FROM space_tasks WHERE space_id=$1`, w.space),
		w.count(`SELECT count(DISTINCT title) FROM space_tasks WHERE space_id=$1 AND status='done'`, w.space); made != total || titles != total {
		t.Errorf("%d tasks with %d titles, not %d", made, titles, total)
	}
	if n := w.count(`SELECT count(*) FROM comments c JOIN space_tasks s ON s.id=c.task_id WHERE s.space_id=$1`, w.space); n != total {
		t.Errorf("%d comments, not %d", n, total)
	}
	// A chat that begins with something private from memory is also asked before its other changes, so only these count.
	if n := w.count(`SELECT count(*) FROM owner_bot_questions WHERE owner_user_id=$1 AND state='allowed_once' AND action='teams.task_comment_add'`, w.person.ID); n != total {
		t.Errorf("the owner was asked about %d comments, not %d", n, total)
	}
	// A Bot does its messages one after the other.
	if n := w.count(`SELECT count(*) FROM (SELECT split_part(title,'.',2)::int AS step, lag(split_part(title,'.',2)::int)
		OVER (PARTITION BY split_part(title,'.',1) ORDER BY created_at) AS before FROM space_tasks WHERE space_id=$1 AND title LIKE 'b%') x
		WHERE before IS NOT NULL AND step<>before+1`, w.space); n != 0 {
		t.Errorf("%d messages were done out of order", n)
	}
	// A few programs stay open for the next message.
	w.until("most agents are gone", func() bool { return w.weighs().agents <= staysOpen })
	if n := w.count(`SELECT count(*) FROM owner_runs WHERE owner_user_id=$1 AND state='running'`, w.person.ID); n != 0 {
		t.Errorf("%d runs never ended", n)
	}
	time.Sleep(2 * time.Second)
	after := w.weighs()
	// A connection nobody uses is kept for a minute and a half, for whoever comes next.
	if after.threads > before.threads+10 || after.files > before.files+5+8*staysOpen || after.connections > before.connections+60 {
		t.Errorf("the background program keeps too much: %s before, %s after", before, after)
	}
	fifth := len(tools.took) / 5
	early, late := share(tools.took[:fifth], 50), share(tools.took[len(tools.took)-fifth:], 50)
	t.Logf("%d Bots and %d chats, %d messages in %.1f s, %d tool calls", *manyBots, *manyChats, total, took.Seconds(), len(tools.took))
	t.Logf("a tool call: half within %s, 95%% within %s, the slowest %s; at first %s, at the end %s",
		share(tools.took, 50), share(tools.took, 95), share(tools.took, 100), early, late)
	for name, took := range tools.byName {
		t.Logf("%s: half within %s, 95%% within %s", name, share(took, 50), share(took, 95))
	}
	t.Logf("%d agents worked at the same moment at most; a turn: half within %s, 95%% within %s", most.Load(), share(turns.took, 50), share(turns.took, 95))
	t.Logf("before: %s", before)
	t.Logf("at most: %s", peak)
	t.Logf("after: %s", after)
}
