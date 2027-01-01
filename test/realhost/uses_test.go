package realhost

import (
	"encoding/json"
	"flag"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

// The table of TestEveryTool. A group is one job of an agent, and a use is one call of a tool in it. What a call left
// behind is looked up where it belongs, such as in the database, in a file or as a second person, and never taken from
// the agent's own answer. A tool that only reads is checked against what a person put there before.

type args = map[string]any

// use is one call. Texts in its input and its checks can name what was made before, such as {team}.
type use struct {
	tool string
	args args
	// keep is the name the new thing gets for later uses.
	keep string
	// no says why the tool has to refuse. A star stands for any reason.
	no string
	// asks is set when the person has to be asked first.
	asks  bool
	lands []check
}

// check says what is wrong after a call, or nothing.
type check func(s *scene, got called) string

type group struct {
	name string
	// bot has the group played by a Bot too, and only by a Bot when alone is set.
	bot, alone bool
	// pages are those whose permissions the agent reads first, as Misty tells it to.
	pages []string
	// project gives the agent a project with Git to work in.
	project bool
	ready   func(s *scene)
	// story plays a group that takes more than one turn or agent by itself, in place of uses.
	story func(s *scene)
	uses  []use
	// then goes on once the agent's turn is over.
	then func(s *scene)
}

// scene is the world of one group: the person, their agent at work, and a second person in the same Space.
type scene struct {
	*world
	mate    *apitest.Person
	project *project
	bot     *bot
	chat    *chat
	turn    *turn
	ids     map[string]string
}

// groupOver ends a group that can't go on.
type groupOver struct{}

// used are the tools that did what they should, over all groups.
var used sync.Map

type action struct {
	Domain    string `json:"domain"`
	Action    string `json:"action"`
	Execution string `json:"execution"`
	Callers   string `json:"callers"`
	Input     struct {
		Properties map[string]any `json:"properties"`
	} `json:"input_schema"`
}

// catalog is every tool there is, from the same file the background program and the server are built with.
var catalog = sync.OnceValues(func() (map[string]action, error) {
	path := config.Getenv("MISTY_ACTIONS")
	if path == "" {
		path = "../../../misty/sdk/misty-agent-kit/src/tools/actions_generated.json"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var all struct{ Actions []action }
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	out := map[string]action{}
	for _, one := range all.Actions {
		out[one.Domain+"_"+one.Action] = one
	}
	return out, nil
})

// needsApp says whether a tool works only with Misty's window or its browser, which these tests don't have.
func (a action) needsApp() bool {
	return slices.Contains([]string{"desktop_app", "window", "host_browser"}, a.Execution)
}

var named = regexp.MustCompile(`\{[a-zA-Z_]+\}`)

// fill puts what was made into a text.
func (s *scene) fill(text string) string {
	return named.ReplaceAllStringFunc(text, func(name string) string {
		if id, ok := s.ids[strings.Trim(name, "{}")]; ok {
			return id
		}
		return name
	})
}

func (s *scene) filled(value any) any {
	switch value := value.(type) {
	case string:
		return s.fill(value)
	case args:
		out := args{}
		for name, one := range value {
			out[name] = s.filled(one)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for n, one := range value {
			out[n] = s.filled(one)
		}
		return out
	case []string:
		out := make([]string, len(value))
		for n, one := range value {
			out[n] = s.fill(one)
		}
		return out
	}
	return value
}

func (s *scene) has(name string) bool { return s.ids[name] != "" }

// uses plays the calls of a group, in order.
func (s *scene) uses(all []use) {
	s.Helper()
	tools, err := catalog()
	if err != nil {
		s.Fatal(err)
	}
	for _, one := range all {
		about, known := tools[one.tool]
		if !known {
			s.Errorf("there is no tool %s", one.tool)
			continue
		}
		in, _ := s.filled(one.args).(args)
		if in == nil {
			in = args{}
		}
		if _, in2 := about.Input.Properties["spaceId"]; in2 && in["spaceId"] == nil && one.tool != "permissions_read" {
			in["spaceId"] = s.space
		}
		before := s.count(`SELECT count(*) FROM owner_bot_questions WHERE owner_user_id=$1`, s.person.ID)
		began := time.Now()
		got := s.turn.tool(one.tool, in)
		if took := time.Since(began); took > 5*time.Second {
			s.Logf("%s took %.0f s", one.tool, took.Seconds())
		}
		asked := s.count(`SELECT count(*) FROM owner_bot_questions WHERE owner_user_id=$1`, s.person.ID) > before
		wrong := ""
		switch {
		case one.no != "" && got.OK:
			wrong = "it should be refused"
		case one.no != "" && one.no != "*" && !strings.Contains(strings.ToLower(got.Error+got.Text), strings.ToLower(s.fill(one.no))):
			wrong = "it should say " + one.no
		case one.no == "" && !got.OK:
			wrong = "it was refused"
		case asked != one.asks:
			wrong = map[bool]string{true: "it asked the person, and didn't have to", false: "it didn't ask the person"}[asked]
		case len(one.lands) == 0 && one.no == "":
			wrong = "nothing in the table checks what it did"
		}
		if got.OK && one.keep != "" {
			if s.ids[one.keep] = got.id(); s.ids[one.keep] == "" {
				wrong = "its answer names nothing new"
			}
		}
		for _, look := range one.lands {
			// Each keeps what later uses need, also when something is wrong already.
			if why := look(s, got); wrong == "" {
				wrong = why
			}
		}
		if wrong != "" {
			s.Errorf("%s %s\n    %s\n    -> %s", one.tool, tail(str(in), 600), wrong, tail(got.String(), 1200))
			if one.keep != "" && !got.OK {
				panic(groupOver{})
			}
			continue
		}
		used.Store(one.tool, true)
	}
}

// says checks that a tool that reads tells what is there.
func says(words ...string) check {
	return func(s *scene, got called) string {
		for _, word := range words {
			if !strings.Contains(got.Text, s.fill(word)) {
				return "it doesn't say " + s.fill(word)
			}
		}
		return ""
	}
}

func silent(words ...string) check {
	return func(s *scene, got called) string {
		for _, word := range words {
			if strings.Contains(got.Text, s.fill(word)) {
				return "it still says " + s.fill(word)
			}
		}
		return ""
	}
}

// row checks one value in the server's database. $1 is the Space, and later ones are texts that can name things.
func row(want, query string, more ...string) check {
	return func(s *scene, _ called) string {
		in := []any{s.space}
		for _, one := range more {
			in = append(in, s.fill(one))
		}
		if !strings.Contains(query, "$1") {
			in = in[1:]
		}
		if got := s.one(query, in...); got != s.fill(want) {
			return "the database has " + got + ", not " + s.fill(want)
		}
		return ""
	}
}

// owns checks a row of the person's own. $1 is the person.
func owns(want, query string, more ...string) check {
	return func(s *scene, _ called) string {
		in := []any{s.person.ID}
		for _, one := range more {
			in = append(in, s.fill(one))
		}
		if got := s.one(query, in...); got != s.fill(want) {
			return "the database has " + got + ", not " + s.fill(want)
		}
		return ""
	}
}

// mateSees checks what the second person gets from the server, signed in as themself.
func mateSees(path string, words ...string) check {
	return func(s *scene, _ called) string {
		answer := s.mate.Do(http.MethodGet, "/v1"+s.fill(path), nil)
		if answer.Code != http.StatusOK {
			return "the second person gets " + http.StatusText(answer.Code) + " for " + path
		}
		for _, word := range words {
			if !strings.Contains(answer.Body.String(), s.fill(word)) {
				return "the second person doesn't see " + s.fill(word) + " in " + tail(answer.Body.String(), 900)
			}
		}
		return ""
	}
}

func mateCant(path string, words ...string) check {
	return func(s *scene, _ called) string {
		answer := s.mate.Do(http.MethodGet, "/v1"+s.fill(path), nil)
		if len(words) == 0 && answer.Code < 300 {
			return "the second person can open what is private"
		}
		for _, word := range words {
			if strings.Contains(answer.Body.String(), s.fill(word)) {
				return "the second person sees " + s.fill(word)
			}
		}
		return ""
	}
}

// at is a path in the agent's folder, unless it starts at the top.
func (s *scene) at(path string) string {
	path = s.fill(path)
	if filepath.IsAbs(path) {
		return path
	}
	if s.has("folder") {
		return filepath.Join(s.ids["folder"], path)
	}
	return filepath.Join(s.chat.folder, path)
}

func fileHas(path, want string) check {
	return func(s *scene, _ called) string {
		raw, err := os.ReadFile(s.at(path))
		if err != nil {
			return err.Error()
		}
		if string(raw) != s.fill(want) {
			return "the file holds " + tail(string(raw), 300)
		}
		return ""
	}
}

func there(paths ...string) check {
	return func(s *scene, _ called) string {
		for _, path := range paths {
			if _, err := os.Stat(s.at(path)); err != nil {
				return err.Error()
			}
		}
		return ""
	}
}

func gone(path string) check {
	return func(s *scene, _ called) string {
		if _, err := os.Stat(s.at(path)); err == nil {
			return path + " is still there"
		}
		return ""
	}
}

// gitSays checks what Git itself says in the project, or in its remote when that is named first.
func gitSays(want string, command ...string) check {
	return func(s *scene, _ called) string {
		folder := s.project.folder
		if command[0] == "remote:" {
			folder, command = s.project.remote, command[1:]
		}
		out, err := exec.Command("git", append([]string{"-C", folder}, command...)...).CombinedOutput()
		if want == "" && strings.TrimSpace(string(out)) != "" || want != "" && !strings.Contains(string(out), s.fill(want)) {
			return "Git says " + tail(string(out), 400) + " " + str(err)
		}
		return ""
	}
}

// forgeGot checks what reached GitHub's program, which is a stand-in that writes it down.
func forgeGot(words string) check {
	return func(s *scene, _ called) string {
		raw, _ := os.ReadFile(s.project.asked)
		if !strings.Contains(string(raw), s.fill(words)) {
			return "GitHub's program was told " + tail(string(raw), 500)
		}
		return ""
	}
}

// holds checks the newest version of a Library file, as the person downloads it.
func holds(id string, words ...string) check {
	return func(s *scene, _ called) string {
		text := s.contentIn(s.space, s.fill(id))
		for _, word := range words {
			if !strings.Contains(text, word) {
				return "the file holds " + tail(text, 400)
			}
		}
		return ""
	}
}

// parts checks what is written inside an Office file.
func parts(id, prefix string, words ...string) check {
	return func(s *scene, _ called) string {
		text := partsOf(s.contentIn(s.space, s.fill(id)), prefix)
		for _, word := range words {
			if !strings.Contains(text, word) {
				return prefix + " in the file holds " + tail(text, 400)
			}
		}
		return ""
	}
}

// keeps remembers a value of an answer for later uses.
func keeps(name string, path ...string) check {
	return func(s *scene, got called) string {
		value := any(got.Data)
		for _, step := range path {
			switch at := value.(type) {
			case args:
				value = at[step]
			case []any:
				if len(at) == 0 {
					return "the list " + step + " is empty"
				}
				value = at[0]
				if in, ok := value.(args); ok && step != "0" {
					value = in[step]
				}
			default:
				return "there is no " + step
			}
		}
		if s.ids[name], _ = value.(string); s.ids[name] == "" {
			return "there is no " + strings.Join(path, ".")
		}
		return ""
	}
}

// local reads a database of the background program.
func (s *scene) local(query string) string {
	s.Helper()
	path := filepath.Join(filepath.Dir(s.socket), "misty.db")
	out, err := exec.Command("sqlite3", "-readonly", "-cmd", ".timeout 2000", path, s.fill(query)).CombinedOutput()
	if err != nil {
		return err.Error() + ": " + string(out)
	}
	return strings.TrimSpace(string(out))
}

func onMac(want, query string) check {
	return func(s *scene, _ called) string {
		if got := s.local(query); got != s.fill(want) {
			return "the computer's database has " + got + ", not " + s.fill(want)
		}
		return ""
	}
}

// soon waits for a check, for what happens after a tool has answered.
func soon(look check) check {
	return func(s *scene, got called) string {
		wrong := "never looked"
		for end := time.Now().Add(stepLimit / 2); wrong != "" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			wrong = look(s, got)
		}
		return wrong
	}
}

// plays has an agent do a group, in a chat of the person's or as a Bot's job.
func (g group) plays(s *scene, asBot bool) {
	s.Helper()
	over := make(chan struct{})
	var once sync.Once
	s.brain.when("Group "+g.name, func(turn *turn) (said string) {
		defer once.Do(func() { close(over) })
		defer func() {
			if why := recover(); why != nil {
				if _, ok := why.(groupOver); !ok {
					panic(why)
				}
				said = "FAILED it couldn't go on"
			}
		}()
		s.turn = turn
		for _, page := range g.pages {
			s.uses([]use{{tool: "permissions_read", args: args{"page": page, "spaceId": s.space}, lands: []check{says(`"` + page + `"`)}}})
		}
		s.uses(g.uses)
		return "Finished."
	})
	if g.ready != nil {
		g.ready(s)
	}
	if asBot {
		message := s.tell(s.mac, s.bot, "Group "+g.name)
		s.untilWithin(3*stepLimit, "the Bot's job ends", func() bool {
			state := s.jobState(message)
			return state != "" && state != "running" && state != "queued" && state != "waiting"
		})
		if state := s.jobState(message); state != "completed" {
			s.Errorf("the Bot's job ended %s", state)
		}
		return
	}
	if how := s.chat.say("Group " + g.name); how != "done" {
		s.Errorf("the chat's turn ended %s", how)
	}
}

// TestEveryTool has agents use every tool that works without Misty's window, for real: the real background program, the
// real server and its database, real files and Git. A tool that no group uses fails the test, so a new one needs a place.
func TestEveryTool(t *testing.T) {
	server, base, door := startServer(t)
	// What an agent is refused is in the tables.
	t.Cleanup(func() { door.allow(` (400|403|404|409|422) `) })
	t.Run("group", func(t *testing.T) {
		for _, g := range slices.Concat(spaceGroups, libraryGroups, ownGroups, buildGroups, []group{swarmGroup}) {
			for _, asBot := range []bool{false, true} {
				if asBot && !g.bot || !asBot && g.alone {
					continue
				}
				name := strings.ReplaceAll(g.name, " ", "_")
				if asBot {
					name += "/Bot"
				} else {
					name += "/chat"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					own := *server
					own.T = t
					s := g.scene(joinWorld(t, &own, base, door, fresh("owner")), asBot)
					if g.story != nil {
						g.story(s)
						return
					}
					g.plays(s, asBot)
					if g.then != nil && !t.Failed() {
						g.then(s)
					}
				})
			}
		}
	})
	if run := flag.Lookup("test.run"); run != nil && strings.Contains(run.Value.String(), "/") {
		return
	}
	tools, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	all, worked := 0, 0
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		if tools[name].needsApp() {
			continue
		}
		all++
		if _, ok := used.Load(name); ok {
			worked++
		} else if why := untried[name]; why != "" {
			t.Logf("%s isn't tried: %s", name, why)
		} else {
			t.Errorf("no group shows that %s works", name)
		}
	}
	t.Logf("%d of %d tools that don't need Misty's window did what they should", worked, all)
}

func (g group) scene(w *world, asBot bool) *scene {
	w.Helper()
	s := &scene{world: w, mate: w.server.Person(fresh("mate")), ids: map[string]string{}}
	w.person.Invite(w.space, s.mate)
	maps.Copy(s.ids, map[string]string{"space": w.space, "person": w.person.ID, "mate": s.mate.ID, "mac": w.mac.id, "home": w.dir})
	w.openAll(w.space)
	w.whoeverAsks(w.mac, "allowed_once")
	w.app.answers(w.browserStandIn())
	s.chat = w.ownChat(map[string]any{"space_id": w.space})
	if g.project {
		s.project = w.newProject("site")
		w.openMisty(s.project)
		s.chat = w.ownChatIn(s.project)
		s.ids["project"], s.ids["workspace"] = s.project.folder, s.project.workspace
	}
	s.ids["chat"] = s.chat.id
	if asBot {
		card := map[string]any{"open_web_enabled": true, "command_line_enabled": true, "permission_mode": "bypass"}
		if g.project {
			card["allowed_projects"] = []string{s.project.folder}
		}
		s.bot = w.newBot("Handy", card)
		s.ids["bot"] = s.bot.id
	}
	return s
}
