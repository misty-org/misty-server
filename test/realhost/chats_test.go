package realhost

import (
	"encoding/json"
	"maps"
	"path/filepath"
)

// chat is one of the person's own chats, run the way Misty's app runs one: it registers the run, opens the agent with
// the tools the background program gives it, and ends the run when the turn is over.
type chat struct {
	*world
	id string
	// with goes into what the app says about each run, such as the Spaces or the mode.
	with map[string]any
	// from is the run that started this chat's agent.
	from string
}

func (w *world) ownChat(with map[string]any) *chat {
	return &chat{world: w, id: fresh("chat"), with: with}
}

func (c *chat) session(run string) string { return "claude\n" + c.person.ID + "\n" + c.id + "\n" + run }

// begin starts a turn and answers its run.
func (c *chat) begin(text string) string {
	c.Helper()
	run := fresh("run")
	c.beginAs(run, text)
	return run
}

func (c *chat) beginAs(run, text string) {
	c.Helper()
	told := map[string]any{"run_id": run, "account": c.person.ID, "session_id": c.id, "title": "A chat", "engine": "claude",
		"mode": "ask", "folder": c.folder, "parent_run_id": c.from}
	maps.Copy(told, c.with)
	raw, err := json.Marshal(told)
	if err != nil {
		c.Fatal(err)
	}
	var started struct {
		Ready bool   `json:"ready"`
		Why   string `json:"why"`
		Port  int    `json:"mcp_port"`
		Token string `json:"mcp_token"`
	}
	c.app.json(map[string]any{"AgentRunStart": map[string]any{"run": string(raw)}}, &started)
	if !started.Ready {
		c.Fatalf("a chat has no tools: %s", started.Why)
	}
	spec, err := json.Marshal(map[string]any{
		"engine": map[string]any{"engine": "claude"}, "thread": c.id, "folder": c.folder,
		"binary": filepath.Join(c.dir, "agents", "claude"),
		"env":    [][]string{{"PATH", "/usr/bin:/bin"}, {"HOME", c.dir}},
		"policy": map[string]any{"runtime": "supervised", "interaction": "default", "sandboxed": false},
		"mcp": map[string]any{"misty": map[string]any{"type": "http", "url": "http://127.0.0.1:" + str(started.Port) + "/mcp",
			"headers": map[string]any{"Authorization": "Bearer " + started.Token}, "timeout": 600000}},
	})
	if err != nil {
		c.Fatal(err)
	}
	c.app.must(map[string]any{"EngineOpen": map[string]any{"session": c.session(run), "run_id": run, "account": c.person.ID,
		"spec": string(spec), "grants": []any{[]any{c.folder, true}}, "wake": false}})
	input, _ := json.Marshal(map[string]any{"turn": run, "text": text, "attachments": []any{}, "sender": c.person.ID, "intent": "turn_start"})
	c.app.must(map[string]any{"EngineSend": map[string]any{"session": c.session(run), "run_id": run, "input": string(input),
		"client_message_id": run, "skills": []any{}}})
}

// outcome is how a turn went, or nothing while it goes on.
func (c *chat) outcome(run string) string {
	c.app.mu.Lock()
	defer c.app.mu.Unlock()
	return c.app.ended[c.session(run)]
}

// ends waits for a turn and tells the background program that it is over, as the app does.
func (c *chat) ends(run string) string {
	c.Helper()
	c.until("the chat's turn ends", func() bool { return c.outcome(run) != "" })
	how := c.outcome(run)
	state := map[string]string{"completed": "done", "failed": "failed"}[how]
	if state == "" {
		state = "stopped"
	}
	c.end(run, state)
	return how
}

func (c *chat) end(run, state string) {
	c.Helper()
	raw, _ := json.Marshal(map[string]any{"run_id": run, "state": state, "seconds_used": 1, "cents_used": 0})
	c.app.must(map[string]any{"EngineClose": map[string]any{"session": c.session(run)}})
	c.app.must(map[string]any{"AgentRunEnd": map[string]any{"ended": string(raw)}})
}

func (c *chat) say(text string) string {
	c.Helper()
	return c.ends(c.begin(text))
}

func str(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// turns asks about the turns chats take by themselves.
func (w *world) chatTurns(ask map[string]any, into any) {
	w.Helper()
	w.app.json(map[string]any{"ChatTurns": map[string]any{"ask": str(ask)}}, into)
}

// follows runs the chat's waiting turn in a window, as the app does when it hears that one waits.
func (c *chat) follows() string {
	c.Helper()
	var waits struct{ Turn, Prompt string }
	c.until("something waits for the chat", func() bool {
		waits.Turn = ""
		c.chatTurns(map[string]any{"ask": "take", "session_id": c.id}, &waits)
		return waits.Turn != ""
	})
	run := fresh("run")
	var mine bool
	c.chatTurns(map[string]any{"ask": "run", "turn": waits.Turn, "run_id": run}, &mine)
	if !mine {
		c.Fatal("the window may not run the turn it took")
	}
	c.beginAs(run, waits.Prompt)
	return run
}
