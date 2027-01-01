package realhost

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const stepLimit = 90 * time.Second

// brain is what every stand-in agent asks what to do. A test says it with a function that gets the turn.
type brain struct {
	*httptest.Server
	mu    sync.Mutex
	play  func(*turn) string
	turns map[string]*turn
	order []*turn
	parts []part
	busy  sync.WaitGroup
}

// part is what an agent does with messages that contain a text.
type part struct {
	text string
	play func(*turn) string
}

// turn is one message an agent got, while the test plays that agent.
type turn struct {
	ID      string
	Prompt  string   `json:"prompt"`
	Args    []string `json:"args"`
	Folder  string   `json:"folder"`
	PID     int      `json:"pid"`
	Session string   `json:"session"`
	Tools   bool     `json:"tools"`

	orders  chan map[string]any
	results chan stepResult
	gone    chan struct{}
	once    sync.Once
}

type stepResult struct {
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// agentGone unwinds a played turn whose agent was stopped, crashed or went away with its computer.
type agentGone struct{ why string }

func newBrain(t *testing.T) *brain {
	b := &brain{turns: map[string]*turn{}}
	b.play = b.playPart
	b.Server = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(func() {
		b.Close()
		b.end(t)
	})
	return b
}

// end is for a test that is over. An agent that was killed halfway never answers, and one that is still played may say
// nothing about a test that has ended.
func (b *brain) end(t *testing.T) {
	for _, turn := range b.heard() {
		turn.leave()
	}
	over := make(chan struct{})
	go func() {
		b.busy.Wait()
		close(over)
	}()
	select {
	case <-over:
	case <-time.After(30 * time.Second):
		t.Error("an agent is still played after its test")
	}
}

func (b *brain) plays(play func(*turn) string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.play = play
}

// when says what an agent does with a message that contains a text. The newest one that fits is played.
func (b *brain) when(text string, play func(*turn) string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.parts = append(b.parts, part{text, play})
}

func (b *brain) playPart(t *turn) string {
	b.mu.Lock()
	parts := b.parts
	b.mu.Unlock()
	for n := len(parts) - 1; n >= 0; n-- {
		if strings.Contains(t.Prompt, parts[n].text) {
			return parts[n].play(t)
		}
	}
	return "Done."
}

// heard lists every message agents got, in order.
func (b *brain) heard() []*turn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*turn(nil), b.order...)
}

// got counts the messages that contain a text.
func (b *brain) got(text string) int {
	n := 0
	for _, t := range b.heard() {
		if strings.Contains(t.Prompt, text) {
			n++
		}
	}
	return n
}

func (b *brain) serve(w http.ResponseWriter, r *http.Request) {
	id, going := strings.CutPrefix(r.URL.Path, "/turn/")
	var t *turn
	if going {
		var result stepResult
		if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		t = b.turns[id]
		b.mu.Unlock()
		if t == nil {
			http.Error(w, "no such turn", http.StatusNotFound)
			return
		}
		select {
		case t.results <- result:
		case <-t.gone:
			http.Error(w, "the turn is over", http.StatusGone)
			return
		}
	} else {
		t = &turn{orders: make(chan map[string]any), results: make(chan stepResult), gone: make(chan struct{})}
		if err := json.NewDecoder(r.Body).Decode(t); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.Contains(t.Folder, "/memory_refresh/") {
			// Misty itself asks whether a Bot's answer is backed by facts. That is no agent at work.
			_ = json.NewEncoder(w).Encode(map[string]any{"do": "end", "text": `{"not_proven":[]}`})
			return
		}
		b.mu.Lock()
		t.ID = fmt.Sprintf("t%d", len(b.order)+1)
		b.turns[t.ID] = t
		b.order = append(b.order, t)
		play := b.play
		b.mu.Unlock()
		b.busy.Go(func() { t.run(play) })
	}
	select {
	case order := <-t.orders:
		order["turn"] = t.ID
		_ = json.NewEncoder(w).Encode(order)
	case <-r.Context().Done():
		t.leave()
	}
}

// works keeps the agent busy until the test says so, or until it is stopped.
func (t *turn) works(until <-chan struct{}) {
	select {
	case <-until:
	case <-t.gone:
		panic(agentGone{"it was stopped"})
	case <-time.After(stepLimit):
	}
}

func (t *turn) leave() { t.once.Do(func() { close(t.gone) }) }

func (t *turn) run(play func(*turn) string) {
	defer t.leave()
	defer func() {
		if why := recover(); why != nil {
			if _, ok := why.(agentGone); !ok {
				panic(why)
			}
		}
	}()
	text := play(t)
	failed := false
	if why, ok := strings.CutPrefix(text, "FAILED "); ok {
		text, failed = why, true
	}
	t.order(map[string]any{"do": "end", "text": text, "failed": failed})
}

func (t *turn) order(order map[string]any) {
	select {
	case t.orders <- order:
	case <-t.gone:
		panic(agentGone{"it was stopped"})
	case <-time.After(stepLimit):
		panic(agentGone{"it never asked for the next step"})
	}
}

func (t *turn) step(order map[string]any) stepResult {
	t.order(order)
	select {
	case result := <-t.results:
		return result
	case <-t.gone:
		panic(agentGone{"it was stopped"})
	case <-time.After(stepLimit):
		return stepResult{Error: "no answer in time"}
	}
}

// called is what a tool answered, as the agent sees it.
type called struct {
	OK    bool
	Data  map[string]any
	Text  string
	Error string
	// Picture is set when the answer holds one.
	Picture bool
}

func (c called) String() string { return fmt.Sprintf("ok=%v error=%q %s", c.OK, c.Error, c.Text) }

func (c called) str(path ...string) string {
	value, _ := c.at(path...).(string)
	return value
}

func (c called) at(path ...string) any {
	var at any = c.Data
	for _, name := range path {
		in, ok := at.(map[string]any)
		if !ok {
			return nil
		}
		at = in[name]
	}
	return at
}

// id is the ID of what a tool made, wherever its answer keeps it.
func (c called) id() string {
	if id := c.str("id"); id != "" {
		return id
	}
	for _, name := range slices.Sorted(maps.Keys(c.Data)) {
		if id := c.str(name, "id"); id != "" {
			return id
		}
	}
	return ""
}

// tool calls one of Misty's tools the way an agent does.
func (t *turn) tool(name string, args map[string]any) called { return t.toolFor(0, name, args) }

// toolFor gives up on the call after a time, like an agent program with a limit of its own.
func (t *turn) toolFor(limit time.Duration, name string, args map[string]any) called {
	if !t.Tools {
		return t.types(name, args)
	}
	return readCall(t.step(map[string]any{"do": "tool", "name": name, "args": args, "millis": limit.Milliseconds()}))
}

// types calls a tool with `misty` in the agent's shell, which is how Claude Code does it with Full access.
func (t *turn) types(name string, args map[string]any) called {
	raw, _ := json.Marshal(args)
	domain, action, _ := strings.Cut(name, "_")
	command := "misty " + domain + " " + strings.ReplaceAll(action, "_", "-") + " --args - --json <<'GIVEN'\n" + string(raw) + "\nGIVEN"
	result := t.shell(command)
	out := called{OK: result.Error == ""}
	_ = json.Unmarshal(result.Result, &out.Text)
	_ = json.Unmarshal([]byte(out.Text), &out.Data)
	out.Picture = strings.Contains(out.Text, "\npicture: ")
	return out
}

func readCall(result stepResult) called {
	out := called{Error: result.Error}
	var answer struct {
		IsError    bool           `json:"isError"`
		Structured map[string]any `json:"structuredContent"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if result.Error != "" || json.Unmarshal(result.Result, &answer) != nil {
		return out
	}
	texts := make([]string, 0, len(answer.Content))
	for _, part := range answer.Content {
		texts = append(texts, part.Text)
		out.Picture = out.Picture || part.Type == "image"
	}
	out.OK, out.Data, out.Text = !answer.IsError, answer.Structured, strings.Join(texts, "\n")
	return out
}

func (t *turn) toolNames() map[string]map[string]any {
	var listed struct {
		Tools []map[string]any `json:"tools"`
	}
	result := t.step(map[string]any{"do": "list"})
	_ = json.Unmarshal(result.Result, &listed)
	names := map[string]map[string]any{}
	for _, tool := range listed.Tools {
		name, _ := tool["name"].(string)
		names[name] = tool
	}
	return names
}

func (t *turn) shell(command string) stepResult {
	return t.step(map[string]any{"do": "shell", "text": command})
}

// says shows something in the middle of the turn.
func (t *turn) says(text string) { t.step(map[string]any{"do": "say", "text": text}) }

// question asks the person to choose Red or Blue, and waits for what they say.
func (t *turn) question(text string) string {
	var said map[string]any
	_ = json.Unmarshal(t.step(map[string]any{"do": "question", "text": text}).Result, &said)
	return fmt.Sprint(said[text])
}

// may asks for permission to run a command, as an agent's own program does.
func (t *turn) may(command string) bool {
	var said string
	_ = json.Unmarshal(t.step(map[string]any{"do": "may", "text": command}).Result, &said)
	return said == "allow"
}

// steered waits for what the person adds while the agent works.
func (t *turn) steered() string {
	var said string
	_ = json.Unmarshal(t.step(map[string]any{"do": "steered"}).Result, &said)
	return said
}

// crash ends the agent's program in the middle of its turn.
func (t *turn) crash() {
	t.order(map[string]any{"do": "crash"})
	panic(agentGone{"it crashed"})
}
