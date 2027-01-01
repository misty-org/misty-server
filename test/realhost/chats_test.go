package realhost

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// chat is one of the person's own threads, used the way Misty's app uses one: it sends a message, and looks at what
// becomes of it. The background program runs every turn.
type chat struct {
	*world
	id, folder string
	cli        cli
	// with goes into what the app asks for with each message, such as the Space that is open.
	with map[string]any
	// seen are the turns the test knows already.
	seen []string
}

// ownChat is a chat without a project. Like the app, it gives the agent a folder of its own.
func (w *world) ownChat(with map[string]any) *chat {
	w.Helper()
	c := &chat{world: w, id: fresh("chat"), cli: standIn, with: with}
	c.folder = filepath.Join(w.dir, ".misty", "dev", "default", "data", "chats", c.id)
	if err := os.MkdirAll(filepath.Join(c.folder, "outputs"), 0o700); err != nil {
		w.Fatal(err)
	}
	return c
}

// ownChatIn is a chat in a project that is open in Misty.
func (w *world) ownChatIn(p *project) *chat {
	return &chat{world: w, id: fresh("chat"), folder: p.folder, cli: standIn, with: map[string]any{"space_id": w.space}}
}

// begin sends a message and answers its turn, which is also the name of its run.
func (c *chat) begin(text string) string {
	c.Helper()
	id := fresh("run")
	request := map[string]any{"account": c.person.ID, "conversation_id": c.id, "prompt": text, "engine_mode": c.cli.full,
		"engine": map[string]any{"id": c.cli.engine, "model": c.cli.cheapest, "effort": c.cli.effort}}
	maps.Copy(request, c.with)
	var sent ticket
	c.threads(map[string]any{"ask": "submit", "id": id, "account": c.person.ID, "thread": c.id, "engine": c.cli.engine,
		"folder": c.folder, "shown": text, "text": text, "request": request}, &sent)
	c.seen = append(c.seen, id)
	return id
}

// steers adds to what the agent does right now, and says whether it was taken.
func (c *chat) steers(turn, text string) (taken bool) {
	c.Helper()
	c.threads(map[string]any{"ask": "steer", "id": turn, "text": text, "message": fresh("msg"), "skills": []any{}}, &taken)
	return taken
}

// outcome is how a turn went, or nothing while it goes on.
func (c *chat) outcome(turn string) string {
	if now := c.app.ticket(turn); now.over() {
		return now.State
	}
	return ""
}

func (c *chat) ends(turn string) string {
	c.Helper()
	c.untilWithin(2*stepLimit, "the chat's turn ends", func() bool { return c.outcome(turn) != "" })
	if now := c.app.ticket(turn); now.Why != "" {
		c.Logf("the chat's turn %s: %s", now.State, now.Why)
	}
	return c.outcome(turn)
}

func (c *chat) say(text string) string {
	c.Helper()
	return c.ends(c.begin(text))
}

// follows waits for the next turn the chat takes by itself.
func (c *chat) follows() (turn string) {
	c.Helper()
	c.until("the chat goes on by itself", func() bool {
		turn = ""
		for id, now := range c.app.turns(c.id) {
			if now.StartedBy != "person" && !slices.Contains(c.seen, id) {
				turn = id
			}
		}
		return turn != ""
	})
	c.seen = append(c.seen, turn)
	return turn
}

func str(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
