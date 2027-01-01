package realhost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/config"
)

// shared is a workspace that people of a Space work in together. Each has it on their own computer.
type shared struct {
	owner, mate   *world
	at, id, chat  string
	remote        string
	branch        string
	ownerDir, dir string
}

const sharedURL = "git@git.example.com:shop.git"

// joins gets the project on a person's computer and says that it is ready, as the app does. The project has no setup
// steps, which the app would show its person first.
func (s *shared) joins(w *world) string {
	w.Helper()
	w.write(filepath.Join(w.dir, "agents", "ssh"), "#!/bin/sh\nfor last; do :; done\ncd '"+filepath.Dir(s.remote)+"' && exec sh -c \"$last\"\n", 0o700)
	w.write(filepath.Join(w.dir, ".gitconfig"), "[user]\n\tname = "+w.person.Username+"\n\temail = person@example.com\n", 0o600)
	name := sha256.Sum256([]byte(s.id))
	place := filepath.Join(filepath.Dir(w.socket), "shared_workspaces", hex.EncodeToString(name[:])[:24])
	folder := filepath.Join(place, "shop")
	if err := os.MkdirAll(place, 0o700); err != nil {
		w.Fatal(err)
	}
	w.git(place, "clone", "-q", s.remote, folder)
	w.git(folder, "remote", "set-url", "origin", sharedURL)
	w.git(folder, "checkout", "-q", "-B", s.branch, "origin/main")
	if w.git(s.remote, "branch", "--list", s.branch) == "" {
		w.git(s.remote, "branch", s.branch, "main")
	}
	w.write(filepath.Join(place, "about.json"), str(map[string]any{"id": s.id, "space_id": w.space, "folder": "shop"}), 0o600)
	s.ready(w)
	return folder
}

// ready says that a person's computer has all it needs to take part.
func (s *shared) ready(w *world) {
	w.Helper()
	w.ask(w.mac, http.MethodPut, s.at+"/me", map[string]any{"device_id": w.mac.id, "project_ready": true,
		"setup_version": number(w.one(`SELECT setup_version FROM space_shared_workspaces WHERE id=$1`, s.id)), "agent_ready": true}, nil)
}

func newShared(t *testing.T, rules func(*agentrules.Rules)) *shared {
	t.Helper()
	owner := newWorld(t)
	mate := joinWorld(t, owner.server, owner.base, owner.door, "mate")
	owner.person.Invite(owner.space, mate.person)
	mate.space = owner.space
	owner.spaceRules(owner.space, agentrules.Work, rules)
	s := &shared{owner: owner, mate: mate, id: fresh("sw"), chat: fresh("sc"), branch: "misty/shared/kitchen",
		remote: filepath.Join(owner.dir, "remotes", "shop.git")}
	s.at = "/spaces/" + owner.space + "/shared-workspaces/" + s.id
	start := filepath.Join(owner.dir, "start")
	for _, dir := range []string{s.remote, start} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	owner.git(s.remote, "init", "-q", "--bare", "-b", "main")
	owner.git(start, "init", "-q", "-b", "main")
	owner.write(filepath.Join(start, "README.md"), "# Shop\n", 0o600)
	owner.git(start, "add", "-A")
	owner.git(start, "commit", "-q", "-m", "Start")
	owner.git(start, "push", "-q", s.remote, "main")
	owner.ask(owner.mac, http.MethodPost, "/spaces/"+owner.space+"/shared-workspaces", map[string]any{"id": s.id, "name": "Kitchen",
		"repo_url": sharedURL, "base_branch": "main", "branch": s.branch, "engine_id": "claude"}, nil)
	s.ownerDir, s.dir = s.joins(owner), s.joins(mate)
	owner.ask(owner.mac, http.MethodPost, s.at+"/chats", map[string]any{"id": s.chat, "title": "The kitchen"}, nil)
	return s
}

func (s *shared) says(w *world, text string) string {
	w.Helper()
	id := fresh("turn")
	w.ask(w.phone, http.MethodPost, s.at+"/turns", map[string]any{"id": id, "chat_id": s.chat, "text": text, "engine_id": "claude"}, nil)
	return id
}

type sharedTurn struct {
	ID, State, Reason, Commit string
	Document                  json.RawMessage
}

func (s *shared) turn(id string) sharedTurn {
	s.owner.Helper()
	var all struct{ Turns []sharedTurn }
	s.owner.ask(s.owner.phone, http.MethodGet, s.at+"/chats/"+s.chat+"/turns?limit=20", nil, &all)
	for _, turn := range all.Turns {
		if turn.ID == id {
			return turn
		}
	}
	return sharedTurn{}
}

func (s *shared) ends(id, state string) sharedTurn {
	s.owner.Helper()
	var turn sharedTurn
	s.owner.until("a turn is over", func() bool {
		turn = s.turn(id)
		return !slices.Contains([]string{"", "queued", "running"}, turn.State)
	})
	if turn.State != state {
		s.owner.Fatalf("the turn is %s (%s), not %s", turn.State, turn.Reason, state)
	}
	return turn
}

func (s *shared) file(name string) string {
	return s.owner.git(s.remote, "show", s.branch+":"+name)
}

// Two people work in one project. Each message runs on its sender's own computer, one at a time, and ends in a commit on
// the shared branch that the next one starts from. Only the sender answers what the agent asks.
func TestASharedWorkspace(t *testing.T) {
	s := newShared(t, open)
	owner, mate := s.owner, s.mate
	owner.spaceRules(owner.space, agentrules.Social, func(rules *agentrules.Rules) { open(rules) })
	main := owner.git(s.remote, "rev-parse", "main")
	channel := owner.seed("/spaces/"+owner.space+"/conversations", map[string]any{"title": "News"})
	var working, together atomic.Int64
	at := func(play func()) {
		together.Store(max(together.Load(), working.Add(1)))
		play()
		working.Add(-1)
	}
	enough := make(chan struct{})
	owner.brain.when("Add a sink", func(turn *turn) string {
		at(func() {
			turn.shell("echo sink > sink.txt")
			turn.works(enough)
		})
		return "There is a sink now"
	})
	mate.brain.when("Add a stove", func(turn *turn) string {
		at(func() {
			if said := string(turn.shell("cat sink.txt").Result); !strings.Contains(said, "sink") {
				t.Errorf("the second one doesn't start from the first one's work: %s", said)
			}
			if !strings.Contains(turn.Prompt, "There is a sink now") {
				t.Errorf("the second one doesn't know the chat so far: %s", turn.Prompt)
			}
			turn.shell("echo stove > stove.txt")
			turn.reads(owner.space, "social")
			if said := turn.tool("spaces_message_send", map[string]any{"spaceId": owner.space, "channelId": channel, "text": "The stove is in"}); !said.OK {
				t.Errorf("the sender said yes: %s", said)
			}
		})
		return "There is a stove now"
	})
	first := s.says(owner, "Add a sink")
	owner.until("the first agent works", func() bool { return working.Load() == 1 })
	second := s.says(mate, "Add a stove")
	time.Sleep(time.Second)
	if state := s.turn(second).State; state != "queued" {
		t.Fatalf("the second turn is %q while the first one runs", state)
	}
	close(enough)
	done := s.ends(first, "done")
	if done.Commit == "" || done.Commit != owner.git(s.remote, "rev-parse", s.branch) && !strings.Contains(owner.git(s.remote, "log", "--format=%H", s.branch), done.Commit) {
		t.Fatalf("the first turn's commit is %q", done.Commit)
	}

	asked := mate.asks("message_send")
	if n := len(owner.questions("")); n != 0 {
		t.Errorf("the other person was asked %d times", n)
	}
	if status, _ := owner.tryDecide(owner.mac, asked, "allowed_once"); status < 400 {
		t.Errorf("someone else answered for the sender: %d", status)
	}
	mate.decide(mate.phone, asked, "allowed_once")
	s.ends(second, "done")

	if s.file("sink.txt") != "sink" || s.file("stove.txt") != "stove" {
		t.Error("the shared branch doesn't have both changes")
	}
	if owner.git(s.remote, "rev-parse", "main") != main {
		t.Error("the main branch changed")
	}
	if together.Load() != 1 {
		t.Errorf("%d turns ran at the same moment", together.Load())
	}
	if owner.brain.got("Add a stove") != 0 || mate.brain.got("Add a sink") != 1 {
		// The second person's agent hears the first message only as what was said before.
		t.Errorf("a message ran on someone else's computer")
	}
	if n := owner.count(`SELECT count(*) FROM space_messages WHERE conversation_id=$1`, channel); n != 1 {
		t.Errorf("%d messages in the channel", n)
	}
	if document := string(s.turn(second).Document); !strings.Contains(document, "There is a stove now") {
		t.Errorf("the others can't read the answer: %.300s", document)
	}
}

// Anyone in it may change the order or cancel a run. A message of someone whose computer is off is skipped and marked.
func TestASharedQueue(t *testing.T) {
	s := newShared(t, open)
	owner, mate := s.owner, s.mate
	never := make(chan struct{})
	var began atomic.Bool
	owner.brain.when("Add a sink", func(turn *turn) string {
		turn.shell("echo half > sink.txt")
		began.Store(true)
		turn.works(never)
		return "Never"
	})
	owner.brain.when("Add a chair", func(turn *turn) string { turn.shell("echo chair > chair.txt"); return "A chair" })
	mate.brain.when("Add a stove", func(turn *turn) string { turn.shell("ls > order.txt; echo stove > stove.txt"); return "A stove" })
	sink := s.says(owner, "Add a sink")
	owner.until("the first agent works", began.Load)
	chair, stove := s.says(owner, "Add a chair"), s.says(mate, "Add a stove")
	mate.ask(mate.phone, http.MethodPut, s.at+"/queue", map[string]any{"turn_ids": []string{stove, chair}}, nil)
	mate.ask(mate.phone, http.MethodPost, s.at+"/turns/"+sink+"/cancel", map[string]any{}, nil)
	s.ends(sink, "canceled")
	s.ends(stove, "done")
	s.ends(chair, "done")
	if strings.Contains(s.file("order.txt"), "chair") {
		t.Error("the new order didn't count")
	}
	if s.file("sink.txt") != "half" {
		t.Error("what a canceled agent did so far is lost")
	}

	mate.crash()
	owner.until("the server notices", func() bool {
		return owner.count(`SELECT count(*) FROM device_presence WHERE user_id=$1 AND role='host'`, mate.person.ID) == 0
	})
	late, lamp := s.says(mate, "Add a stove again"), s.says(owner, "Add a chair again")
	s.ends(lamp, "done")
	if turn := s.turn(late); turn.State != "skipped" || turn.Reason == "" {
		t.Errorf("a message whose computer is off is %+v", turn)
	}
	owner.door.allow(` 409 `)
}

// The Space's permissions for Work hold in a shared workspace too.
func TestASharedWorkspaceFollowsTheRules(t *testing.T) {
	s := newShared(t, func(rules *agentrules.Rules) {
		open(rules)
		rules.Change["push"] = agentrules.Ask
	})
	owner := s.owner
	owner.brain.plays(func(turn *turn) string { turn.shell("echo sink > sink.txt"); return "There is a sink now" })
	before := owner.git(s.remote, "rev-parse", s.branch)

	turn := s.says(owner, "Add a sink")
	owner.decide(owner.phone, owner.asks("work.push"), "refused")
	if ended := s.ends(turn, "failed"); !strings.Contains(ended.Reason, "permission_denied") {
		t.Errorf("a refused push ends with %q", ended.Reason)
	}
	if owner.git(s.remote, "rev-parse", s.branch) != before {
		t.Fatal("it was pushed without a yes")
	}
	turn = s.says(owner, "Add a sink")
	owner.decide(owner.phone, owner.asks("work.push"), "allowed_once")
	s.ends(turn, "done")
	if s.file("sink.txt") != "sink" {
		t.Error("the change isn't on the shared branch")
	}

	owner.spaceRules(owner.space, agentrules.Work, func(rules *agentrules.Rules) {
		open(rules)
		rules.Change["run"] = agentrules.No
	})
	asked := len(owner.brain.heard())
	if ended := s.ends(s.says(owner, "Add a stove"), "failed"); !strings.Contains(ended.Reason, "permission_denied") {
		t.Errorf("a turned-off page ends with %q", ended.Reason)
	}
	if len(owner.brain.heard()) != asked {
		t.Error("an agent ran though the Space says no")
	}
}

// One message in a shared workspace, by the real Claude when MISTY_REAL_CLI says so. That is one real run.
func TestASharedWorkspaceByARealAgent(t *testing.T) {
	if by := config.Getenv("MISTY_REAL_CLI"); by != "" && by != "claude" {
		t.Skip("the workspace runs Claude")
	}
	s := newShared(t, open)
	owner := s.owner
	main := owner.git(s.remote, "rev-parse", "main")
	if _, real := owner.realCLI(); !real {
		owner.brain.plays(func(turn *turn) string { turn.shell("echo sink > sink.txt"); return "There is a sink now" })
	}
	s.ends(s.says(owner, "Make the file sink.txt with only the word sink in it. Don't commit, Misty does that. Then answer: There is a sink now"), "done")
	if got := strings.TrimSpace(s.file("sink.txt")); got != "sink" {
		t.Errorf("the shared branch has %q", got)
	}
	if owner.git(s.remote, "rev-parse", "main") != main {
		t.Error("the main branch changed")
	}
	var seen json.RawMessage
	s.mate.ask(s.mate.phone, http.MethodGet, s.at+"/chats/"+s.chat+"/turns?limit=20", nil, &seen)
	if !strings.Contains(string(seen), "There is a sink now") {
		t.Errorf("the other person can't read the answer: %.400s", seen)
	}
}
