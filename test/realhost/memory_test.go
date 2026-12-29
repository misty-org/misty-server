package realhost

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
)

var memoryItem = regexp.MustCompile(`(?s)<item (\d+) from "([^"]*)" on [^>]*>\n(.*?)\n</item>`)

// sorter plays the model that sorts what is new. It keeps every word it was shown, as the most curious model would, so
// whatever it wasn't shown can't be in the memory.
type sorter struct {
	mu    sync.Mutex
	own   []string
	space []string
}

func (s *sorter) sorts(turn *turn) string {
	type fact struct {
		Fact  string           `json:"fact"`
		About []map[string]any `json:"about"`
		From  []int            `json:"from"`
	}
	var answer struct {
		Learn   []fact           `json:"learn"`
		Confirm []any            `json:"confirm"`
		HowTos  []map[string]any `json:"how_tos"`
	}
	rules := []int{}
	for _, item := range memoryItem.FindAllStringSubmatch(turn.Prompt, -1) {
		at, _ := strconv.Atoi(item[1])
		answer.Learn = append(answer.Learn, fact{strings.ReplaceAll(item[3], "\n", " "), []map[string]any{{"name": "House", "kind": "project"}}, []int{at}})
		if strings.Contains(item[3], "short answers") {
			rules = append(rules, at)
		}
	}
	if len(rules) > 0 {
		answer.HowTos = append(answer.HowTos, map[string]any{"title": "Answer shortly", "text": "Give short answers.", "why": "Asked in two chats", "from": rules})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.Contains(turn.Prompt, "The Space is called") {
		s.space = append(s.space, turn.Prompt)
	} else {
		s.own = append(s.own, turn.Prompt)
	}
	raw, _ := json.Marshal(answer)
	return string(raw)
}

func (s *sorter) read() (own, space string, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.own, "\n"), strings.Join(s.space, "\n"), len(s.own) + len(s.space)
}

// refreshes asks for a refresh now, as the button on the Memory page does, and waits until it is done.
func (w *world) refreshes() {
	w.Helper()
	w.ask(w.phone, http.MethodPatch, "/me/memory-refresh", map[string]any{"now": true}, nil)
	w.until("memory is fresh", func() bool {
		return w.one(`SELECT (last_at>=asked_at)::text FROM memory_refresh WHERE user_id=$1`, w.person.ID) == "true"
	})
}

// chatted saves a finished turn of one of the person's own chats, as the app does.
func (w *world) chatted(session, prompt, reply string) {
	w.Helper()
	w.ask(w.mac, http.MethodPut, "/me/agent-sessions", map[string]any{"id": session, "workspace_id": fresh("ws"), "device_id": w.mac.id, "engine_id": "claude", "title": "A chat"}, nil)
	w.ask(w.mac, http.MethodPut, "/me/agent-sessions/"+session+"/turns", map[string]any{"turns": []any{map[string]any{"id": fresh("turn"), "state": "completed",
		"device_id": w.mac.id, "started_at": time.Now(), "document": map[string]any{"run": map[string]any{"prompt": prompt},
			"events": []any{map[string]any{"kind": "message", "payload": map[string]any{"text": reply}}}}}}}, nil)
}

func (w *world) facts(where string) string {
	w.Helper()
	var out []string
	for _, row := range w.rows(`SELECT statement FROM memory_facts WHERE owner_user_id=$1 AND `+where, w.person.ID) {
		out = append(out, row[0])
	}
	return strings.Join(out, "\n")
}

// Memory fills itself on the computer its owner picked. What a Space can open becomes the Space's, the person's own
// chats stay theirs, and what is private is never even read.
func TestMemoryFillsItself(t *testing.T) {
	w := newWorld(t)
	mate := joinWorld(t, w.server, w.base, w.door, "mate")
	w.person.Invite(w.space, mate.person)
	mate.space = w.space
	w.openAll(w.space)
	mate.ownRules(agentrules.Memory, open)
	w.until("the computer looks after the memory", func() bool {
		return w.one(`SELECT COALESCE((SELECT device_id FROM memory_refresh WHERE user_id=$1),'')`, w.person.ID) == w.mac.id
	})
	s := &sorter{}
	w.brain.when("What may be remembered:", s.sorts)

	everyone := w.one(`SELECT id FROM space_roles WHERE space_id=$1 AND is_default`, w.space)
	channels := "/spaces/" + w.space + "/conversations"
	house := w.seed(channels, map[string]any{"title": "house"})
	hidden := w.seed(channels, map[string]any{"title": "Surprise", "overwrites": []any{map[string]any{"role_id": everyone, "deny": []string{"messages.read"}}}})
	direct := w.seed(channels, map[string]any{"audience": "direct", "user_id": mate.person.ID})
	w.says(house, "The roof is finished on 12 January 2027")
	w.says(hidden, "The party costs forty euros")
	w.says(direct, "The neighbours are moving out")
	teams, tasks := "/spaces/"+w.space+"/teams", "/spaces/"+w.space+"/tasks"
	w.seed(tasks, map[string]any{"title": "Order the windows", "team_id": w.seed(teams, map[string]any{"name": "House", "key": "HOU"})})
	w.seed(tasks, map[string]any{"title": "Hide the present", "team_id": w.seed(teams, map[string]any{"name": "Gifts", "key": "GIF", "private": true})})
	w.chatted("sess_"+fresh("a"), "Please give short answers. My bike is blue.", "Yes.")
	w.chatted("sess_"+fresh("b"), "Again, short answers please.", "Yes.")
	w.refreshes()

	own, space, times := s.read()
	for _, text := range []string{"The roof is finished", "Order the windows"} {
		if !strings.Contains(space, text) || strings.Contains(own, text) {
			t.Errorf("%q isn't read as the Space's own", text)
		}
		if !strings.Contains(w.facts("shared AND space_id='"+w.space+"'"), text) {
			t.Errorf("%q isn't in the Space's memory", text)
		}
	}
	if !strings.Contains(own, "My bike is blue") || strings.Contains(space, "bike") || !strings.Contains(w.facts("NOT shared"), "bike") || strings.Contains(w.facts("shared"), "bike") {
		t.Error("the person's own chat isn't their own memory")
	}
	for _, text := range []string{"forty euros", "moving out", "Hide the present"} {
		if strings.Contains(own+space, text) || strings.Contains(w.facts("true"), text) {
			t.Errorf("the private %q reached the memory", text)
		}
	}

	var told string
	mate.brain.when("Ask the memory", func(turn *turn) string {
		turn.reads("", "memory")
		told = turn.tool("memory_recall", map[string]any{"query": "roof bike windows"}).Text
		return "Asked"
	})
	mate.ownChat(nil).say("Ask the memory")
	if !strings.Contains(told, "roof is finished") || strings.Contains(told, "bike") {
		t.Errorf("a teammate's agent is told %q", told)
	}

	var graph struct {
		Offers []struct{ ID, Title string }
		HowTos []struct{ ID, Title string } `json:"how_tos"`
	}
	w.ask(w.phone, http.MethodGet, "/spaces/"+w.space+"/memory-graph", nil, &graph)
	if len(graph.Offers) != 1 || len(graph.HowTos) != 0 {
		t.Fatalf("what came up in two chats is %+v", graph)
	}
	w.ask(w.phone, http.MethodPost, "/me/memory-offers/"+graph.Offers[0].ID+"/answer", map[string]any{"keep": true, "space_id": w.space}, nil)
	if public := w.one(`SELECT is_public::text FROM memory_files WHERE owner_user_id=$1 AND path LIKE 'how-tos/%'`, w.person.ID); public != "false" {
		t.Error("a kept How-to is shared before its owner shares it")
	}

	w.refreshes()
	if _, _, again := s.read(); again != times {
		t.Error("nothing is new and a model was asked anyway")
	}
	left, err := os.ReadDir(filepath.Join(filepath.Dir(w.socket), "memory_refresh"))
	if err != nil && !os.IsNotExist(err) || len(left) > 0 {
		t.Errorf("a refresh leaves %v behind, %v", left, err)
	}
}
