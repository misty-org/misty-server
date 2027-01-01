package realhost

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// appLink is Misty's app for the background program: a program beside it that sends what the test says.
type appLink struct {
	t      *testing.T
	in     io.WriteCloser
	mu     sync.Mutex
	next   int
	waits  map[int]chan linkLine
	ready  chan struct{}
	answer func(ask map[string]any) (any, error)
	asked  []map[string]any
	// tickets says how each message in a thread stands.
	tickets map[string]ticket
	// steps is what an agent did in a thread, by the message it was for. Each is its newest state.
	steps map[string][]step
	open  bool
	// yes has the app allow every step of an agent's own, as it does in a chat with Full access.
	yes bool
}

type linkLine struct {
	ID    int             `json:"id"`
	Ready bool            `json:"ready"`
	Reply json.RawMessage `json:"reply"`
	Error string          `json:"error"`
	Event json.RawMessage `json:"event"`
}

func startLink(t *testing.T, program string, env []string) *appLink {
	t.Helper()
	command := exec.Command(program)
	command.Stderr, command.Env = os.Stderr, env
	in, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	l := &appLink{t: t, in: in, waits: map[int]chan linkLine{}, ready: make(chan struct{}),
		tickets: map[string]ticket{}, steps: map[string][]step{},
		answer: func(map[string]any) (any, error) { return nil, fmt.Errorf("the test didn't expect this") }}
	go l.listen(out)
	t.Cleanup(func() {
		_ = in.Close()
		_ = command.Wait()
	})
	select {
	case <-l.ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the stand-in for the app never started")
	}
	return l
}

func (l *appLink) listen(out io.Reader) {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 32<<20)
	for lines.Scan() {
		text, ok := strings.CutPrefix(lines.Text(), "APP ")
		if !ok {
			continue
		}
		var line linkLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			continue
		}
		switch {
		case line.Ready:
			close(l.ready)
		case line.Event != nil:
			l.heard(line.Event)
		default:
			l.mu.Lock()
			wait := l.waits[line.ID]
			delete(l.waits, line.ID)
			l.mu.Unlock()
			if wait != nil {
				wait <- line
			}
		}
	}
}

func (l *appLink) heard(raw json.RawMessage) {
	var event struct {
		AppCall *struct {
			ID  string `json:"id"`
			Ask string `json:"ask"`
		}
		Thread *struct {
			Event string `json:"event"`
		}
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	if event.Thread != nil {
		l.heardThread([]byte(event.Thread.Event))
	}
	if event.AppCall == nil {
		return
	}
	ask := map[string]any{}
	_ = json.Unmarshal([]byte(event.AppCall.Ask), &ask)
	l.mu.Lock()
	l.asked = append(l.asked, ask)
	answer := l.answer
	l.mu.Unlock()
	go func() {
		result, err := answer(ask)
		out := map[string]any{}
		if err != nil {
			out["Err"] = err.Error()
		} else {
			text, _ := json.Marshal(result)
			out["Ok"] = string(text)
		}
		_, _ = l.ask(map[string]any{"AppCallAnswer": map[string]any{"id": event.AppCall.ID, "result": out}})
	}()
}

// toolCalls finds the tools of Misty's in a step: named in a call of its tool server, or as a command of its program.
var toolCalls = regexp.MustCompile(`"name":"([a-z]+_[a-z_]+)"|\bmisty ([a-z-]+) ([a-z-]+)`)

// step is one thing an agent did, as its thread shows it.
type step struct {
	ID   string
	text string
	// calls are the tools of Misty's that it used.
	calls []string
	// asks is the name of a question to its person that is still open.
	asks string
}

func (s *step) UnmarshalJSON(raw []byte) error {
	var item map[string]any
	if err := json.Unmarshal(raw, &item); err != nil {
		return err
	}
	s.ID = str(item["id"])
	s.calls, s.asks = nil, ""
	if item["type"] == "approval_request" && item["status"] != "completed" {
		s.asks, _ = item["requestId"].(string)
	}
	for _, call := range toolCalls.FindAllStringSubmatch(str(item["name"])+" "+str(item["input"])+" "+str(item["command"]), -1) {
		name := call[1]
		if name == "" {
			name = strings.ReplaceAll(call[2]+"_"+call[3], "-", "_")
		}
		s.calls = append(s.calls, name)
	}
	s.text = fmt.Sprint(item["type"], " ", item["status"])
	for _, key := range []string{"name", "command", "path", "text", "input", "output", "error", "message", "prompt", "reason", "action"} {
		if said := item[key]; said != nil && said != "" {
			s.text += fmt.Sprintf("\n    %s: %s", key, tail(str(said), 500))
		}
	}
	return nil
}

func (s step) String() string { return s.text }

func (l *appLink) heardThread(raw []byte) {
	var told struct {
		Type   string          `json:"type"`
		Ticket json.RawMessage `json:"ticket"`
		Output string          `json:"output"`
		Ask    uint64          `json:"ask"`
		Gate   string          `json:"gate"`
	}
	if json.Unmarshal(raw, &told) != nil {
		return
	}
	var id string
	_ = json.Unmarshal(told.Ticket, &id)
	l.mu.Lock()
	defer l.mu.Unlock()
	switch told.Type {
	case "gate":
		go l.decide(id, told.Ask, told.Gate)
	case "ticket":
		var now struct {
			ID string `json:"id"`
			ticket
		}
		if json.Unmarshal(told.Ticket, &now) == nil {
			l.tickets[now.ID] = now.ticket
		}
	case "output":
		var output struct {
			Type string `json:"type"`
			Data step   `json:"data"`
		}
		if json.Unmarshal([]byte(told.Output), &output) != nil || output.Type != "item_upserted" {
			return
		}
		steps := l.steps[id]
		if at := slices.IndexFunc(steps, func(one step) bool { return one.ID == output.Data.ID }); at >= 0 {
			steps[at] = output.Data
		} else {
			l.steps[id] = append(steps, output.Data)
		}
	}
}

// mistys finds the names of Misty's own tools, as the different agents write them.
var mistys = regexp.MustCompile(`^mcp_(_misty__|misty_)\w+$`)

// decide says whether an agent may take a step, as the app does for the person. Misty's own tools may go on, since the
// background program and the server check each of them. The person is asked about the rest, which no job here needs.
// The app's own rule, with its look-alikes, is in desktop/src-tauri/src/agents/engines/acp_core.rs.
func (l *appLink) decide(ticket string, number uint64, raw string) {
	var gate struct {
		Tool  string `json:"tool"`
		Input struct {
			Name     string         `json:"name"`
			Title    string         `json:"title"`
			RawInput map[string]any `json:"rawInput"`
		} `json:"input"`
	}
	_ = json.Unmarshal([]byte(raw), &gate)
	in, verdict := gate.Input.RawInput, "ask"
	named := mistys.MatchString(gate.Tool) || mistys.MatchString(gate.Input.Title)
	antigravity := gate.Input.Name == "call_mcp_tool" && in["ServerName"] == "misty" && gate.Tool == fmt.Sprint("MCP Tool ", in["ToolName"])
	if in["command"] == nil && in["CommandLine"] == nil && (named || antigravity) {
		verdict = "allow"
	}
	l.mu.Lock()
	if l.yes {
		verdict = "allow"
	}
	l.steps[ticket] = append(l.steps[ticket], step{text: fmt.Sprintf("the app said %q about %s: %s", verdict, gate.Tool, tail(raw, 500))})
	l.mu.Unlock()
	ask := map[string]any{"ask": "verdict", "id": ticket, "number": number, "verdict": map[string]any{"verdict": verdict}}
	_, _ = l.ask(map[string]any{"Threads": map[string]any{"ask": str(ask)}})
}

func (l *appLink) did(id string) []step {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.steps[id])
}

// request is what the agent asks its person about one of its own steps now, or nothing.
func (l *appLink) request(ticket string) string {
	for _, step := range l.did(ticket) {
		if step.asks != "" {
			return step.asks
		}
	}
	return ""
}

// says answers that as the person does in the app.
func (l *appLink) says(ticket, request, decision string) {
	l.t.Helper()
	l.must(map[string]any{"Threads": map[string]any{"ask": str(map[string]any{"ask": "answer", "id": ticket, "request": request,
		"answer": map[string]any{"kind": "approval", "answer": map[string]any{"decision": decision}}})}})
}

func (l *appLink) ticket(id string) ticket {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tickets[id]
}

// turns are the messages of one thread, by their name.
func (l *appLink) turns(thread string) map[string]ticket {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]ticket{}
	for id, now := range l.tickets {
		if now.Thread == thread {
			out[id] = now
		}
	}
	return out
}

func (l *appLink) order(order map[string]any) linkLine {
	l.mu.Lock()
	l.next++
	id, wait := l.next, make(chan linkLine, 1)
	l.waits[id] = wait
	order["id"] = id
	raw, err := json.Marshal(order)
	if err == nil {
		_, err = l.in.Write(append(raw, '\n'))
	}
	l.mu.Unlock()
	if err != nil {
		return linkLine{Error: err.Error()}
	}
	select {
	case line := <-wait:
		return line
	case <-time.After(70 * time.Second):
		return linkLine{Error: "no answer from the stand-in for the app"}
	}
}

func (l *appLink) connect(socket string) {
	l.t.Helper()
	if line := l.order(map[string]any{"do": "open", "socket": socket}); line.Error != "" {
		l.t.Fatalf("Misty's app couldn't reach the background program: %s", line.Error)
	}
	l.open = true
}

func (l *appLink) close() {
	l.order(map[string]any{"do": "close"})
	l.open = false
}

func (l *appLink) ask(message any) (json.RawMessage, error) {
	line := l.order(map[string]any{"do": "ask", "message": message})
	if line.Error != "" {
		return nil, fmt.Errorf("%s", line.Error)
	}
	return line.Reply, nil
}

func (l *appLink) must(message any) json.RawMessage {
	l.t.Helper()
	reply, err := l.ask(message)
	if err != nil {
		l.t.Fatalf("%v: %v", message, err)
	}
	return reply
}

// json asks for something the background program answers as JSON text.
func (l *appLink) json(message any, into any) {
	l.t.Helper()
	var reply struct{ JSON string }
	raw := l.must(message)
	if err := json.Unmarshal(raw, &reply); err != nil {
		l.t.Fatalf("%v answered %s", message, raw)
	}
	if err := json.Unmarshal([]byte(reply.JSON), into); err != nil {
		l.t.Fatalf("%v answered %s: %v", message, reply.JSON, err)
	}
}

func (l *appLink) answers(answer func(map[string]any) (any, error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answer = answer
}
