package realhost

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// only keeps the workspace to the two people in it. The mate had joined while it was open to the whole Space.
func (s *shared) only() {
	s.owner.Helper()
	s.owner.ask(s.owner.mac, http.MethodPut, s.at+"/access/scope", map[string]any{"access_scope": "restricted", "team_ids": []string{}}, nil)
	s.owner.ask(s.owner.mac, http.MethodPost, s.at+"/invites", map[string]any{"targets": []any{map[string]any{"identifier": s.mate.person.Username}}}, nil)
	s.ready(s.mate)
}

// reads is a turn as one person gets it from the server.
func (s *shared) reads(w *world, id string) sharedTurn {
	w.Helper()
	var all struct{ Turns []sharedTurn }
	w.ask(w.phone, http.MethodGet, s.at+"/chats/"+s.chat+"/turns?limit=20", nil, &all)
	for _, turn := range all.Turns {
		if turn.ID == id {
			return turn
		}
	}
	return sharedTurn{}
}

// open are the questions of a kind that a turn's agent asks now, as one person reads them.
func (s *shared) open(reader *world, turn, kind string) (requests []string) {
	reader.Helper()
	var document struct {
		Events []struct {
			Kind    string
			Payload struct {
				Approval string                                   `json:"approval_id"`
				Item     struct{ Type, Status, RequestID string } `json:"item"`
			} `json:"payload"`
		} `json:"events"`
	}
	_ = json.Unmarshal(s.reads(reader, turn).Document, &document)
	for _, event := range document.Events {
		switch item := event.Payload.Item; {
		case item.Type == kind && item.Status != "completed":
			requests = append(requests, item.RequestID)
		case event.Kind == kind:
			requests = append(requests, event.Payload.Approval)
		case event.Kind == "approval_decision":
			requests = slices.DeleteFunc(requests, func(one string) bool { return one == event.Payload.Approval })
		}
	}
	return requests
}

// asked waits until everyone can read that a turn's agent asks something, and gives the name of the question.
func (s *shared) asked(reader *world, turn, kind string) (request string) {
	reader.Helper()
	reader.until("a teammate reads the question", func() bool {
		if open := s.open(reader, turn, kind); len(open) > 0 {
			request = open[len(open)-1]
		}
		return request != ""
	})
	return request
}

// permits has someone say yes to a step from their phone, and tells whether the sender's computer took it.
func (s *shared) permits(who, sender *world, turn, request string) map[string]any {
	who.Helper()
	return who.reach(who.phone, sender, "remote.turn.answer", map[string]any{"session": "shared-turn-" + turn, "request_id": request,
		"answer": map[string]any{"kind": "approval", "answer": map[string]any{"decision": "allow_once"}}})
}

func (s *shared) answers(w *world, turn, request string, answer any) (int, []byte) {
	w.Helper()
	return w.send(w.phone, http.MethodPost, s.at+"/turns/"+turn+"/questions/"+request+"/answer", map[string]any{"answer": answer})
}

// knowsNothing checks that someone of the Space who isn't in the workspace finds no trace of it.
func (s *shared) knowsNothing(w *world, heard *ear) {
	w.Helper()
	w.closed(http.MethodGet, s.at, nil)
	w.closed(http.MethodGet, s.at+"/chats", nil)
	w.closed(http.MethodGet, s.at+"/chats/"+s.chat+"/turns?limit=20", nil)
	w.closed(http.MethodGet, s.at+"/queue", nil)
	w.closed(http.MethodPost, s.at+"/turns", map[string]any{"id": fresh("turn"), "chat_id": s.chat, "text": "Let me in", "engine_id": "claude"})
	if _, all := w.send(w.phone, http.MethodGet, "/spaces/"+w.space+"/shared-workspaces", nil); strings.Contains(string(all), s.id) {
		w.Errorf("%s finds the workspace in the list: %s", w.person.Username, all)
	}
	if heard != nil && heard.got(s.id) != 0 {
		w.Errorf("%s was told about the workspace: %v", w.person.Username, heard.heard)
	}
}

// Two people write in one chat, each from their own computer. Every message runs on its sender's computer, in the order
// they came, and the other one reads along while it runs. Only its sender answers what the agent asks.
func TestTwoPeopleInOneChat(t *testing.T) {
	s := newShared(t, open)
	owner, mate := s.owner, s.mate
	stranger := joinWorld(t, owner.server, owner.base, owner.door, "stranger")
	owner.person.Invite(owner.space, stranger.person)
	stranger.space = owner.space
	s.only()
	owner.twoFactor()
	mate.twoFactor()
	mates, strangers := mate.listens(mate.phone), stranger.listens(stranger.phone)
	sanded, hung := make(chan struct{}), make(chan struct{})
	owner.brain.when("Paint the door", func(turn *turn) string {
		turn.says("Sanding it first")
		turn.works(sanded)
		turn.shell("echo door >> order.txt")
		if said := turn.question("Which one do you like?"); said != "Blue" {
			t.Errorf("the agent heard %q, and its sender said Blue", said)
		}
		if said := turn.question("And for the frame?"); said != "Red" {
			t.Errorf("the agent heard %q, and the teammate said Red", said)
		}
		if !turn.may("curl https://example.com/paint") {
			t.Error("the sender said yes to the command")
		}
		return "The door is blue"
	})
	mate.brain.when("Hang the lamp", func(turn *turn) string {
		turn.says("Looking for a hook")
		turn.works(hung)
		turn.shell("echo lamp >> order.txt")
		return "The lamp hangs"
	})
	owner.brain.when("Sweep the floor", func(turn *turn) string { turn.shell("echo floor >> order.txt"); return "Swept" })
	door, lamp, floor := s.says(owner, "Paint the door"), s.says(mate, "Hang the lamp"), s.says(owner, "Sweep the floor")

	// The mate reads what the owner's agent says while it still works, and was told that there is something new.
	mate.until("the mate reads along", func() bool { return strings.Contains(string(s.reads(mate, door).Document), "Sanding it first") })
	if state := s.reads(mate, door).State; state != "running" {
		t.Errorf("the turn the mate reads along with is %s", state)
	}
	mate.until("the mate was told at once", func() bool { return mates.got(s.id, door) > 0 })
	s.knowsNothing(stranger, strangers)
	close(sanded)

	which := s.asked(mate, door, "input_request")
	if status, said := s.answers(mate, door, which, map[string]any{"Which one do you like?": "Red"}); status < 400 {
		t.Errorf("a teammate answered for the sender: %d %s", status, said)
	}
	if status, said := s.answers(owner, door, which, map[string]any{"Which one do you like?": "Blue"}); status >= 300 {
		t.Fatalf("the sender can't answer: %d %s", status, said)
	}
	// From here on the sender lets the others answer plain questions.
	owner.ask(owner.phone, http.MethodPatch, s.at+"/me/question-sharing", map[string]any{"allow_teammate_answers": true}, nil)
	frame := ""
	mate.until("the second question is there", func() bool { frame = s.asked(mate, door, "input_request"); return frame != which })
	s.closedTo(stranger, door, frame)
	if status, said := s.answers(mate, door, frame, map[string]any{"And for the frame?": "Red"}); status >= 300 {
		t.Errorf("the sender lets teammates answer: %d %s", status, said)
	}
	// Permission stays with the sender, also now.
	command := s.asked(mate, door, "approval_request")
	if status, said := s.answers(mate, door, command, map[string]any{"decision": "allow_once"}); status < 400 {
		t.Errorf("a teammate gave permission for the sender: %d %s", status, said)
	}
	if said := s.permits(mate, owner, door, command); said["ok"] == true {
		t.Errorf("a teammate reached the sender's computer: %v", said)
	}
	if said := s.permits(owner, owner, door, command); said["ok"] != true {
		t.Errorf("the sender can't say yes from their phone: %v", said)
	}
	s.ends(door, "done")

	owner.until("the owner reads along", func() bool { return strings.Contains(string(s.reads(owner, lamp).Document), "Looking for a hook") })
	close(hung)
	s.ends(lamp, "done")
	s.ends(floor, "done")
	if order := s.file("order.txt"); order != "door\nlamp\nfloor" {
		t.Errorf("they ran in the order %q", order)
	}
	for what, got := range map[string][2]int{"Paint the door": {owner.newest("Paint the door"), 1}, "Hang the lamp": {mate.newest("Hang the lamp"), 1},
		"Sweep the floor": {owner.newest("Sweep the floor"), 1}, "the owner's messages on the mate's computer": {mate.newest("Paint the door") + mate.newest("Sweep the floor"), 0},
		"the mate's message on the owner's computer": {owner.newest("Hang the lamp"), 0}} {
		if got[0] != got[1] {
			t.Errorf("%s ran %d times, not %d", what, got[0], got[1])
		}
	}
	if n := len(stranger.brain.heard()); n != 0 {
		t.Errorf("the stranger's computer ran %d turns", n)
	}
	if authors := s.authors(); !slices.Equal(authors, []string{owner.person.Username, mate.person.Username, owner.person.Username}) {
		t.Errorf("the commits are by %q", authors)
	}
	s.knowsNothing(stranger, strangers)
	owner.door.allow(` 40[349] `)
}

// closedTo says that someone can't answer a question in the workspace.
func (s *shared) closedTo(w *world, turn, request string) {
	w.Helper()
	w.closed(http.MethodPost, s.at+"/turns/"+turn+"/questions/"+request+"/answer", map[string]any{"answer": map[string]any{"And for the frame?": "Blue"}})
}

// newest counts the turns on this computer that were for a message, and not those that only know it from before.
func (w *world) newest(text string) int {
	n := 0
	for _, turn := range w.brain.heard() {
		if strings.HasSuffix(strings.TrimSpace(turn.Prompt), text) {
			n++
		}
	}
	return n
}

// authors are the people whose turns are on the shared branch, the oldest first.
func (s *shared) authors() []string {
	s.owner.Helper()
	return strings.Split(s.owner.git(s.remote, "log", "--reverse", "--format=%an", "main.."+s.branch), "\n")
}

// The owner takes the mate out while the mate's agent works. It stops, nothing of it reaches the shared branch, what the
// mate had waiting doesn't run, and the owner's next message doesn't wait for it.
func TestSomeoneIsTakenOutOfAChat(t *testing.T) {
	for _, from := range []string{"the workspace", "the Space"} {
		t.Run(from, func(t *testing.T) {
			s := newShared(t, open)
			owner, mate := s.owner, s.mate
			s.only()
			never, stopped := make(chan struct{}), make(chan struct{})
			mate.brain.when("Hang the lamp", func(turn *turn) string {
				defer close(stopped)
				turn.shell("echo lamp > lamp.txt")
				turn.says("Looking for a hook")
				turn.works(never)
				return "The lamp hangs"
			})
			owner.brain.when("Sweep the floor", func(turn *turn) string { turn.shell("echo floor > floor.txt"); return "Swept" })
			lamp, rug, floor := s.says(mate, "Hang the lamp"), s.says(mate, "Roll out the rug"), s.says(owner, "Sweep the floor")
			owner.until("the mate's agent works", func() bool { return strings.Contains(string(s.reads(owner, lamp).Document), "Looking for a hook") })
			began := time.Now()
			path := s.at + "/access/members/" + mate.person.ID
			if from == "the Space" {
				path = "/spaces/" + owner.space + "/members/" + mate.person.ID
			}
			owner.ask(owner.mac, http.MethodDelete, path, nil, nil)
			heard := mate.listens(mate.phone)
			s.knowsNothing(mate, nil)
			select {
			case <-stopped:
				t.Logf("the mate's agent stopped after %.1f s", time.Since(began).Seconds())
			case <-time.After(60 * time.Second):
				t.Error("the agent of someone who was taken out goes on")
			}
			s.ends(floor, "done")
			t.Logf("the owner's next message was done after %.1f s", time.Since(began).Seconds())
			if files := owner.git(s.remote, "ls-tree", "--name-only", s.branch); strings.Contains(files, "lamp") {
				t.Errorf("what someone did who was taken out is on the shared branch: %s", files)
			}
			if state := s.reads(owner, lamp); !slices.Contains([]string{"canceled", "failed", "skipped", "interrupted"}, state.State) {
				t.Errorf("the turn of someone who was taken out is %s", state.State)
			} else {
				t.Logf("their turn is %s, %s", state.State, state.Reason)
			}
			if turn := s.reads(owner, rug); turn.State != "skipped" {
				t.Errorf("their waiting message is %s", turn.State)
			}
			if n := mate.newest("Roll out the rug"); n != 0 {
				t.Error("their waiting message ran")
			}
			if heard.got(s.id, floor) != 0 {
				t.Errorf("they are still told what happens there: %v", heard.heard)
			}
			s.knowsNothing(mate, nil)
			owner.door.allow(` 40[349] `)
		})
	}
}

// The same with real agents when MISTY_REAL_CLI is mixed. A workspace has one kind of agent for everyone in it, so both
// have Claude first. Then the owner picks Codex, and the mate's next message runs with that.
func TestTwoPeopleInOneChatByRealAgents(t *testing.T) {
	s := newShared(t, open)
	owner, mate := s.owner, s.mate
	s.only()
	first, real := owner.mixed("claude")
	second := first
	if !real {
		owner.brain.when("sink.txt", func(turn *turn) string { turn.shell("echo brass > sink.txt"); return "Made" })
		mate.brain.when("lamp.txt", func(turn *turn) string { turn.shell("tr a-z A-Z < sink.txt > lamp.txt"); return "Made" })
		mate.brain.when("both.txt", func(turn *turn) string { turn.shell("cat sink.txt lamp.txt > both.txt"); return "Made" })
	} else {
		mate.mixed("claude")
		second, _ = mate.mixed("codex")
	}
	owner.twoFactor()
	mate.twoFactor()
	heard := mate.listens(mate.phone)
	senders, seen, told := map[string]*world{}, map[string]bool{}, map[string]bool{}
	ends := func(ids ...string) {
		t.Helper()
		owner.untilWithin(4*time.Minute, "the turns are over", func() bool {
			over := true
			for _, id := range ids {
				sender, other := senders[id], owner
				if sender == owner {
					other = mate
				}
				for _, request := range s.open(sender, id, "approval_request") {
					if !told[request] {
						told[request] = true
						t.Logf("%s says yes to a step: %v", sender.person.Username, s.permits(sender, sender, id, request))
					}
				}
				now := s.reads(other, id)
				seen[id] = seen[id] || now.State == "running" && len(now.Document) > 200
				over = over && !slices.Contains([]string{"", "queued", "running"}, now.State)
			}
			return over
		})
		for _, id := range ids {
			turn := s.reads(owner, id)
			if turn.State != "done" || turn.Commit == "" {
				t.Errorf("the turn is %s (%s) with the commit %q: %s", turn.State, turn.Reason, turn.Commit, tail(string(turn.Document), 1500))
			}
			if real && !seen[id] {
				t.Error("the other person saw nothing of the turn while it ran")
			}
			if heard.got(s.id, id) == 0 {
				t.Error("the mate wasn't told of the turn")
			}
		}
	}
	says := func(w *world, text string) string {
		id := s.says(w, text)
		senders[id] = w
		return id
	}
	ends(says(owner, "Make the file sink.txt with only the word brass in it. Don't commit."),
		says(mate, "Read sink.txt, and write its word in capital letters into the new file lamp.txt. Don't commit."))
	owner.ask(owner.mac, http.MethodPatch, s.at, map[string]any{"engine_id": second.engine}, nil)
	s.ready(mate)
	ends(says(mate, "Make the file both.txt with the line of sink.txt first and the line of lamp.txt second. Don't commit."))
	if sink, lamp, both := s.file("sink.txt"), s.file("lamp.txt"), s.file("both.txt"); sink != "brass" || lamp != "BRASS" || both != "brass\nBRASS" {
		t.Errorf("the shared branch has %q, %q and %q", sink, lamp, both)
	}
	if authors := fmt.Sprint(s.authors()); authors != fmt.Sprint([]string{owner.person.Username, mate.person.Username, mate.person.Username}) {
		t.Errorf("the commits are by %s", authors)
	}
	owner.door.allow(` 409 `)
}
