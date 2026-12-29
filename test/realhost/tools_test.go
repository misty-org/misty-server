package realhost

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// chapter is one job of a Bot that may do everything, played with Misty's real tools. Each one happens in a
// conversation of its own, so what one reads doesn't change what the next one may do.
type chapter struct {
	*world
	bot  *bot
	turn *turn
	book *book
}

// book remembers which tools worked, over all chapters.
type book struct {
	mu     sync.Mutex
	listed map[string]bool
	worked map[string]bool
}

func (b *book) works(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.worked[name] = true
}

// does calls a tool that has to work.
func (c *chapter) does(name string, args map[string]any) called {
	c.Helper()
	result := c.turn.tool(name, args)
	if !result.OK {
		c.Errorf("%s %v\n    -> %s", name, args, tail(result.String(), 1200))
	} else {
		c.book.works(name)
	}
	return result
}

// chapterOver ends a chapter that can't go on.
type chapterOver struct{}

func (c *chapter) stop(why string, args ...any) {
	c.Helper()
	c.Errorf(why, args...)
	panic(chapterOver{})
}

// until waits for something, and ends the chapter when it never comes.
func (c *chapter) until(what string, done func() bool) {
	c.Helper()
	for end := time.Now().Add(stepLimit); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			c.stop("never happened: %s", what)
		}
	}
}

// reads has the Bot read what a page's permissions say, which it has to do before it uses the page.
func (c *chapter) reads(pages ...string) {
	c.Helper()
	for _, page := range pages {
		c.does("permissions_read", c.in(map[string]any{"page": page}))
	}
}

// refused calls a tool that has to say no, and why.
func (c *chapter) refused(name string, args map[string]any, why string) {
	c.Helper()
	result := c.turn.tool(name, args)
	if result.OK || !strings.Contains(result.Error+result.Text, why) {
		c.Errorf("%s %v should be refused with %q\n    -> %s", name, args, why, tail(result.String(), 1200))
	}
}

// has checks that an answer says something.
func (c *chapter) has(result called, parts ...string) {
	c.Helper()
	for _, part := range parts {
		if result.OK && !strings.Contains(result.Text, part) {
			c.Errorf("the answer doesn't say %q:\n    %s", part, tail(result.Text, 1200))
		}
	}
}

// saved checks one value in the database.
func (c *chapter) saved(want, query string, args ...any) {
	c.Helper()
	if got := c.one(query, args...); got != want {
		c.Errorf("the database has %q, not %q\n    %s", got, want, query)
	}
}

// in adds the Space to a tool's input.
func (c *chapter) in(args map[string]any) map[string]any {
	args["spaceId"] = c.space
	return args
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

// everyTool is a Bot with every power there is.
func (w *world) everyTool(more map[string]any) *bot {
	w.Helper()
	card := map[string]any{"open_web_enabled": true, "command_line_enabled": true}
	maps.Copy(card, more)
	return w.newBot("Handy", card)
}

// play runs one chapter as a job of the Bot, and waits for it to end.
func (w *world) play(name string, b *bot, book *book, chapterOf func(*chapter)) {
	w.Helper()
	var played atomic.Bool
	w.brain.plays(func(turn *turn) (said string) {
		// A Bot that is woken by an answer reads the chapter's name again. It plays it once.
		if !strings.Contains(turn.Prompt, "Chapter "+name) || played.Swap(true) {
			return "Fine, it is 42."
		}
		book.mu.Lock()
		first := book.listed == nil
		book.mu.Unlock()
		if first {
			listed := map[string]bool{}
			for name := range turn.toolNames() {
				listed[name] = true
			}
			book.mu.Lock()
			book.listed = listed
			book.mu.Unlock()
		}
		defer func() {
			if why := recover(); why != nil {
				if _, ok := why.(chapterOver); !ok {
					panic(why)
				}
				said = "FAILED it couldn't go on"
			}
		}()
		chapterOf(&chapter{world: w, bot: b, turn: turn, book: book})
		return "Finished " + name + "."
	})
	chat := w.newChat(b)
	message := w.tellIn(w.mac, b, chat, "Chapter "+name, nil)
	w.untilWithin(2*stepLimit, "the chapter "+name+" ends", func() bool {
		state := w.jobState(message)
		return state != "" && state != "running" && state != "queued" && state != "waiting"
	})
	if state := w.jobState(message); state != "completed" {
		w.Errorf("the chapter %s ended %s", name, state)
	}
}

// TestEveryTool has a Bot use each of its tools for real: the real background program, the real server and its
// database, real files, Git and the command lock. A tool that nobody used fails the test, so a new one needs a place.
func TestEveryTool(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	project := w.newProject("site")
	b := w.everyTool(map[string]any{"allowed_projects": []string{project.folder}})
	w.newBot("Scout", nil)
	w.whoeverAsks(w.mac, "allowed_once")
	w.app.answers(w.browserStandIn())
	book := &book{worked: map[string]bool{}}
	w.play("social", b, book, socialChapter)
	w.play("tasks", b, book, tasksChapter)
	w.play("library", b, book, libraryChapter)
	w.play("office", b, book, officeChapter)
	w.play("own pages", b, book, ownPagesChapter)
	w.play("files", b, book, project.filesChapter)
	w.play("project", b, book, project.chapter)
	w.play("bots", b, book, project.botsChapter)
	w.play("browser", b, book, (*chapter).browser)
	for _, name := range slices.Sorted(maps.Keys(book.listed)) {
		if !book.worked[name] {
			t.Errorf("no chapter shows that %s works", name)
		}
	}
	t.Logf("%d tools listed, %d worked", len(book.listed), len(book.worked))
	var asked []string
	for _, q := range w.questions("") {
		asked = append(asked, q.Action)
	}
	if !slices.Equal(asked, stillAsks) {
		t.Errorf("a Bot that may do everything asked about\n%v\nand should have about\n%v", asked, stillAsks)
	}
}

// stillAsks is what TestEveryTool's Bot asks about, in this order, although its owner allowed everything that can be
// allowed ahead.
var stillAsks = []string{
	// Words to other people.
	"spaces.message_send", "spaces.message_send", "spaces.message_edit", "spaces.react", "spaces.invite_create",
	"teams.project_update_add", "teams.task_comment_add", "teams.comment_edit",
	// It read a private page, and these change what the Space sees.
	"notebook.move", "library.version_restore", "library.rename", "notebook.move",
	// A private page that everyone will see.
	"pages.add_to_library",
	// Code from outside, and what leaves the computer.
	"command.install", "forge.branch_push", "forge.pr_create_draft", "forge.issue_create", "forge.issue_comment",
	"worktree.create", "worktree.remove",
	// It read words other people wrote, and these start work or change the Bot.
	"bots.delegate", "bots.update_self",
	"automations.save", "automations.set_enabled", "automations.set_enabled", "automations.run_now", "automations.restore",
	"agents.start",
	// A website its card doesn't cover, and private things on the way out.
	"browser.click", "browser.search", "browser.sign_in", "library.rename",
}
