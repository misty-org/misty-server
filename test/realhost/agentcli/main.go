// Command agentcli stands in for an agent's own program in the real-host test. The background program starts it as
// `claude` and talks to it the same way, but no model runs: the test itself says what the agent does next. It calls
// Misty's tools over MCP with a client of its own, so the tool server is used the way any agent uses it.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type order struct {
	Do      string         `json:"do"`
	Name    string         `json:"name"`
	Args    map[string]any `json:"args"`
	Text    string         `json:"text"`
	Failed  bool           `json:"failed"`
	Millis  int            `json:"millis"`
	Session string         `json:"session"`
}

type agent struct {
	brain   string
	session string
	tools   *mcpClient
	print   sync.Mutex
	cancel  context.CancelFunc
	turn    sync.Mutex
	// more holds what was said while a turn went on, for the agent to take along.
	more chan string
	// asked holds what the program asked Misty for permission to do, until it is answered.
	asked sync.Map
}

func main() {
	args := strings.Join(os.Args[1:], " ")
	switch {
	case strings.Contains(args, "auth status"):
		fmt.Println(`{"loggedIn":true,"authMethod":"test"}`)
		return
	case strings.Contains(args, "--version"):
		fmt.Println("2.1.0 (Claude Code)")
		return
	case !strings.Contains(args, "stream-json"):
		return
	}
	program, err := os.Executable()
	check(err)
	address, err := os.ReadFile(filepath.Join(filepath.Dir(program), "brain.url"))
	check(err)
	a := &agent{brain: strings.TrimSpace(string(address)), session: flag("--resume"), more: make(chan string, 8)}
	if a.session == "" {
		a.session = fmt.Sprintf("sess-%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	if path := flag("--mcp-config"); path != "" {
		a.tools = newMCP(path)
	}
	a.say(map[string]any{"type": "system", "subtype": "init", "session_id": a.session, "model": "test", "tools": []string{}, "mcp_servers": []string{}})
	lines := bufio.NewReaderSize(os.Stdin, 1<<20)
	var running sync.WaitGroup
	for {
		line, err := lines.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			a.heard(line, &running)
		}
		if err != nil {
			break
		}
	}
	a.stop()
	running.Wait()
	if a.tools != nil {
		a.tools.close()
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "stand-in agent:", err)
		os.Exit(3)
	}
}

func flag(name string) string {
	for n, arg := range os.Args {
		if arg == name && n+1 < len(os.Args) {
			return os.Args[n+1]
		}
	}
	return ""
}

func (a *agent) say(line any) {
	raw, err := json.Marshal(line)
	check(err)
	a.print.Lock()
	defer a.print.Unlock()
	_, _ = os.Stdout.Write(append(raw, '\n'))
}

func (a *agent) stop() {
	a.turn.Lock()
	defer a.turn.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

func (a *agent) heard(line []byte, running *sync.WaitGroup) {
	var message struct {
		Type    string          `json:"type"`
		ID      string          `json:"request_id"`
		Request json.RawMessage `json:"request"`
		Answer  struct {
			ID       string `json:"request_id"`
			Response struct {
				Behavior string `json:"behavior"`
				Input    struct {
					Answers map[string]any `json:"answers"`
				} `json:"updatedInput"`
			} `json:"response"`
		} `json:"response"`
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
	}
	check(json.Unmarshal(line, &message))
	switch message.Type {
	case "control_request":
		var request struct {
			Subtype string `json:"subtype"`
		}
		check(json.Unmarshal(message.Request, &request))
		if request.Subtype == "interrupt" {
			a.stop()
		}
		a.say(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": message.ID, "response": map[string]any{}}})
	case "control_response":
		if waits, ok := a.asked.LoadAndDelete(message.Answer.ID); ok {
			said := message.Answer.Response
			if waits, ok := waits.(chan map[string]any); ok {
				waits <- said.Input.Answers
				break
			}
			waits.(chan string) <- said.Behavior
		}
	case "user":
		a.turn.Lock()
		busy := a.cancel != nil
		a.turn.Unlock()
		if busy {
			a.more <- said(message.Message.Content)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		a.turn.Lock()
		a.cancel = cancel
		a.turn.Unlock()
		running.Add(1)
		go func() {
			defer running.Done()
			defer cancel()
			a.work(ctx, said(message.Message.Content))
		}()
	}
}

func said(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	var out []string
	parts, _ := content.([]any)
	for _, part := range parts {
		if part, ok := part.(map[string]any); ok {
			if text, ok := part["text"].(string); ok {
				out = append(out, text)
			}
		}
	}
	return strings.Join(out, "\n")
}

// work asks the test what to do, does it, and tells how it went, until the test ends the turn.
func (a *agent) work(ctx context.Context, prompt string) {
	folder, _ := os.Getwd()
	var next struct {
		Turn string `json:"turn"`
		order
	}
	report := map[string]any{"prompt": prompt, "args": os.Args[1:], "folder": folder, "pid": os.Getpid(), "session": a.session, "tools": a.tools != nil}
	if err := a.ask(ctx, "/turn", report, &next); err != nil {
		a.end("The test didn't answer: "+err.Error(), true)
		return
	}
	turn := next.Turn
	for {
		if next.Do == "end" {
			a.end(next.Text, next.Failed)
			return
		}
		result := a.do(ctx, next.order)
		next.order = order{}
		if err := a.ask(ctx, "/turn/"+turn, result, &next); err != nil {
			a.end("Stopped.", true)
			return
		}
	}
}

func (a *agent) end(text string, failed bool) {
	// The next message begins a turn of its own, and it may come as soon as this one's end is told.
	a.turn.Lock()
	a.cancel = nil
	a.turn.Unlock()
	if !failed {
		a.tells(text)
	}
	subtype := "success"
	if failed {
		subtype = "error_during_execution"
	}
	a.say(map[string]any{"type": "result", "subtype": subtype, "is_error": failed, "result": text, "session_id": a.session,
		"total_cost_usd": 0, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}})
}

// tells shows a text to whoever reads along, and the turn may go on after it.
func (a *agent) tells(text string) {
	a.say(map[string]any{"type": "assistant", "session_id": a.session, "message": map[string]any{"id": fmt.Sprintf("m%d", time.Now().UnixNano()),
		"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}}})
}

func (a *agent) do(ctx context.Context, next order) map[string]any {
	switch next.Do {
	case "tool", "list":
		if a.tools == nil {
			return map[string]any{"error": "this agent has no tools"}
		}
		if next.Do == "list" {
			listed, err := a.tools.list(ctx)
			return answer(listed, err)
		}
		limit := ctx
		if next.Millis > 0 {
			short, cancel := context.WithTimeout(ctx, time.Duration(next.Millis)*time.Millisecond)
			defer cancel()
			limit = short
		}
		called, err := a.tools.call(limit, next.Name, next.Args)
		return answer(called, err)
	case "shell":
		command := exec.CommandContext(ctx, "/bin/sh", "-c", next.Text)
		// What the command started ends with it.
		command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
		out, err := command.CombinedOutput()
		return answer(string(out), err)
	case "say":
		a.tells(next.Text)
		return answer("", nil)
	case "may":
		return a.may(ctx, next.Text)
	case "question":
		return a.question(ctx, next.Text)
	case "steered":
		select {
		case more := <-a.more:
			return answer(more, nil)
		case <-ctx.Done():
			return answer(nil, ctx.Err())
		}
	case "crash":
		os.Exit(9)
	}
	return map[string]any{"error": "no order named " + next.Do}
}

// may asks for permission to run a command, as an agent's program does for its own tools, and gives "allow" or "deny".
func (a *agent) may(ctx context.Context, command string) map[string]any {
	id, waits := fmt.Sprintf("ask-%d", time.Now().UnixNano()), make(chan string, 1)
	a.asked.Store(id, waits)
	a.say(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{
		"subtype": "can_use_tool", "tool_name": "Bash", "display_name": "Bash", "tool_use_id": "tool-" + id,
		"input": map[string]any{"command": command, "description": command}, "description": command,
	}})
	select {
	case said := <-waits:
		return answer(said, nil)
	case <-ctx.Done():
		return answer(nil, ctx.Err())
	}
}

// question asks the person something, as Claude Code does, and gives their answers.
func (a *agent) question(ctx context.Context, text string) map[string]any {
	id, waits := fmt.Sprintf("ask-%d", time.Now().UnixNano()), make(chan map[string]any, 1)
	a.asked.Store(id, waits)
	a.say(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{
		"subtype": "can_use_tool", "tool_name": "AskUserQuestion", "tool_use_id": "tool-" + id,
		"input": map[string]any{"questions": []any{map[string]any{"question": text, "header": "Choice", "multiSelect": false,
			"options": []any{map[string]any{"label": "Red", "description": "A red one"}, map[string]any{"label": "Blue", "description": "A blue one"}}}}},
	}})
	select {
	case said := <-waits:
		return answer(said, nil)
	case <-ctx.Done():
		return answer(nil, ctx.Err())
	}
}

func answer(result any, err error) map[string]any {
	if err != nil {
		return map[string]any{"result": result, "error": err.Error()}
	}
	return map[string]any{"result": result}
}

func (a *agent) ask(ctx context.Context, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.brain+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", response.Status, text)
	}
	return json.Unmarshal(text, out)
}
