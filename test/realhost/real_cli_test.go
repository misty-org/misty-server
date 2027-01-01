package realhost

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

// cli is an agent program that can do a job in the stand-in's place.
type cli struct {
	// engine is its name in Misty, and full the name of its Full access, which still keeps it in its folder's sandbox.
	engine, full string
	// cheapest is the model used when MISTY_REAL_CLI_MODEL names none, and effort how much it thinks, if that is apart.
	cheapest, effort string
	// env points it at the owner's own sign-in, and at the test's folder for everything else it reads and writes. The
	// owner's settings and sessions aren't touched, and no sign-in is copied. HOME is the test's, OWNER the owner's.
	env string
}

var clis = map[string]cli{
	// Its sign-in is in the owner's keychain, under a name made from its usual folder. An empty name is that folder.
	"claude": {"claude", "bypassPermissions", "haiku", "",
		`export CLAUDE_CONFIG_DIR="${CLAUDE_CONFIG_DIR:-$HOME/.claude}" CLAUDE_SECURESTORAGE_CONFIG_DIR= HOME="$OWNER"`},
	"codex": {"codex", "full-access", "gpt-6-luna", "low",
		`export CODEX_HOME="${CODEX_HOME:-$HOME/.codex}"; link "$OWNER/.codex/auth.json" "$CODEX_HOME"`},
	"agy": {"agy", "auto", "gemini-4-hydrogen-low", "",
		`link "$OWNER/.gemini/antigravity-cli/antigravity-oauth-token" "$HOME/.gemini/antigravity-cli"`},
}

// wrapper starts the real program. link lets it find the owner's sign-in, which stays where it is.
const wrapper = `#!/bin/sh
export USER='%s'
OWNER='%s'
link() { mkdir -p "$2" && { [ -e "$2/${1##*/}" ] || ln -s "$1" "$2/"; }; }
%s
exec '%s' "$@"
`

// standIn plays the jobs when no real program was asked for. Claude with Full access uses Misty through its shell, and
// the stand-in knows only the tool server, which Claude gets with Accept edits.
var standIn = cli{engine: "claude", full: "acceptEdits"}

// realCLI puts the program that MISTY_REAL_CLI names into the computer's agents, in the stand-in's place.
func (w *world) realCLI() (cli, bool) {
	w.Helper()
	name := config.Getenv("MISTY_REAL_CLI")
	if name == "" {
		return standIn, false
	}
	c, ok := clis[name]
	if !ok {
		w.Fatalf("MISTY_REAL_CLI is %q, and has to be claude, codex or agy", name)
	}
	if model := config.Getenv("MISTY_REAL_CLI_MODEL"); model != "" {
		c.cheapest = model
	}
	program, err := exec.LookPath(name)
	if err != nil {
		w.Fatal(err)
	}
	owner, err := user.Current()
	if err != nil {
		w.Fatal(err)
	}
	w.write(filepath.Join(w.dir, "agents", name), fmt.Sprintf(wrapper, owner.Username, owner.HomeDir, c.env, program), 0o700)
	return c, true
}

// ticket is how one message in a thread stands, as the background program tells the app.
type ticket struct {
	State string `json:"state"`
	Why   string `json:"why"`
}

func (t ticket) over() bool {
	switch t.State {
	case "done", "failed", "stopped", "unknown", "needs_you":
		return true
	}
	return false
}

// threads asks the background program about threads, as the app does.
func (w *world) threads(ask map[string]any, into any) {
	w.Helper()
	w.app.json(map[string]any{"Threads": map[string]any{"ask": str(ask)}}, into)
}

// submit sends a message in a new thread of the person's own, in a folder.
func (w *world) submit(c cli, folder, text string) string {
	w.Helper()
	id, thread := fresh("run"), fresh("chat")
	var sent ticket
	w.threads(map[string]any{"ask": "submit", "id": id, "account": w.person.ID, "thread": thread, "engine": c.engine, "folder": folder,
		"shown": text, "text": text, "request": map[string]any{
			"account": w.person.ID, "conversation_id": thread, "prompt": text, "space_id": w.space, "engine_mode": c.full,
			"engine": map[string]any{"id": c.engine, "model": c.cheapest, "effort": c.effort, "space": w.space},
		}}, &sent)
	return id
}

// proof is a real job for an agent. What it left behind says how it went, never the agent's own words.
type proof struct {
	name string
	ask  string
	// played is what the stand-in does for it.
	played func(w *world, t *turn)
	// wrong says what is wrong with the result, and is empty when the job was done.
	wrong func(w *world) string
}

var proofs = []proof{{
	name: "file",
	ask:  "In README.md, change the word kitchen to garden. Change nothing else, and don't commit.",
	played: func(_ *world, t *turn) {
		t.shell("sed -i.bak s/kitchen/garden/ README.md && rm README.md.bak")
	},
	wrong: func(w *world) string {
		folder := filepath.Join(w.dir, "work", "site")
		text, _ := os.ReadFile(filepath.Join(folder, "README.md"))
		if string(text) != "# Site\n\nIt has a garden page.\n" {
			return fmt.Sprintf("README.md is %q", text)
		}
		if changed := w.git(folder, "status", "--porcelain"); changed != "M README.md" {
			return "the project has other changes: " + changed
		}
		return ""
	},
}, {
	name: "note",
	ask:  `Use Misty. In my Space "Work", make a note titled "Taps" with exactly this text: Brass lasts 31 years.`,
	played: func(w *world, t *turn) {
		t.tool("permissions_read", map[string]any{"page": "library", "spaceId": w.space})
		t.tool("notebook_create", map[string]any{"spaceId": w.space, "title": "Taps", "markdown": "Brass lasts 31 years."})
	},
	wrong: func(w *world) string {
		id := w.one(`SELECT id FROM space_artifacts WHERE space_id=$1 AND name LIKE 'Taps%' AND trashed_at IS NULL`, w.space)
		if id == "" {
			return fmt.Sprintf("the server has no note called Taps, only %v", w.rows(`SELECT name FROM space_artifacts WHERE space_id=$1`, w.space))
		}
		// A note is kept as its editor's own state, where words written at once stand together.
		var note struct{ State []byte }
		w.ask(w.mac, http.MethodGet, "/spaces/"+w.space+"/artifacts/"+id+"/content", nil, &note)
		if !bytes.Contains(note.State, []byte("Brass lasts 31 years.")) {
			return fmt.Sprintf("the server's copy of the note is %q", note.State)
		}
		return ""
	},
}, {
	name: "task",
	ask: `Use Misty. In my Space "Work", team "Home", make a task called "Fix the tap". Then set it to in progress. ` +
		`Then mark it done. Three separate steps.`,
	played: func(w *world, t *turn) {
		in := func(args map[string]any) map[string]any { args["spaceId"] = w.space; return args }
		t.tool("permissions_read", in(map[string]any{"page": "tasks"}))
		team := w.one(`SELECT id FROM space_teams WHERE space_id=$1 AND name='Home'`, w.space)
		task := t.tool("teams_task_create", in(map[string]any{"teamId": team, "title": "Fix the tap"})).id()
		for _, status := range []string{"in_progress", "done"} {
			t.tool("teams_task_update", in(map[string]any{"taskId": task, "status": status}))
		}
	},
	wrong: func(w *world) string {
		tasks := w.rows(`SELECT title,status FROM space_tasks WHERE space_id=$1`, w.space)
		if fmt.Sprint(tasks) != "[[Fix the tap done]]" {
			return fmt.Sprintf("the server's tasks are %v", tasks)
		}
		moves := w.rows(`SELECT kind,data::text FROM history WHERE about='task' AND space_id=$1 ORDER BY seq`, w.space)
		if !strings.Contains(fmt.Sprint(moves), "in_progress") {
			return fmt.Sprintf("the task was never in progress: %v", moves)
		}
		return ""
	},
}}

// TestProof has an agent do real jobs in a thread, each in a world of its own. Without MISTY_REAL_CLI a stand-in plays
// them for free. With it, every job is one real run on the owner's allowance.
func TestProof(t *testing.T) {
	for _, job := range proofs {
		t.Run(job.name, func(t *testing.T) {
			server := recordServer(t)
			w := newWorld(t)
			w.openAll(w.space)
			project := w.newProject("site")
			w.openMisty(project)
			w.seed("/spaces/"+w.space+"/teams", map[string]any{"name": "Home", "key": "HOM"})
			w.whoeverAsks(w.mac, "allowed_once")
			c, real := w.realCLI()
			if !real {
				w.brain.when(job.ask, func(turn *turn) string { job.played(w, turn); return "Finished." })
			}
			began := time.Now()
			id := w.submit(c, project.folder, job.ask)
			w.untilWithin(5*time.Minute, "the job ends", func() bool {
				select {
				case <-w.ended:
					w.cleanLogs(server)
					w.Fatal("the background program ended in the middle of the job")
				default:
				}
				return w.app.ticket(id).over()
			})
			if got := w.app.ticket(id); got.State != "done" {
				t.Errorf("the job ended %q: %s", got.State, got.Why)
			}
			if why := job.wrong(w); why != "" {
				t.Error(why)
			}
			who := "the stand-in"
			if real {
				who = c.engine + " " + c.cheapest
			}
			t.Logf("%s %s by %s in %.0f s", job.name, w.app.ticket(id).State, who, time.Since(began).Seconds())
			for _, step := range w.app.did(id) {
				t.Log(step)
			}
			w.cleanLogs(server)
		})
	}
}

// openMisty leaves the computer as it is once its owner opened the app and added a project: an empty database, which the
// background program fills, and the folder in it. What the program may open, it looks up there.
func (w *world) openMisty(project *project) {
	w.Helper()
	data := filepath.Join(w.dir, ".misty", "dev", "default", "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		w.Fatal(err)
	}
	database := filepath.Join(data, "misty.db")
	w.write(database, "", 0o600)
	w.threads(map[string]any{"ask": "open"}, &struct{}{})
	add := fmt.Sprintf("INSERT INTO project_folders (account,path,added_at,last_used_at) VALUES ('%s','%s',1,1)", w.person.ID, project.folder)
	if out, err := exec.Command("sqlite3", database, add).CombinedOutput(); err != nil {
		w.Fatalf("adding the project: %v: %s", err, out)
	}
}

// broken is what a log says when something went wrong in Misty itself.
var broken = regexp.MustCompile(`(?i)\bERROR\b|panicked at|\bpanic\b|fatal error`)

// recorder keeps what the server logs, which still shows with the test.
type recorder struct {
	mu   sync.Mutex
	text strings.Builder
}

func (r *recorder) Write(line []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.Write(line)
}

func recordServer(t *testing.T) *recorder {
	r, before := &recorder{}, log.Writer()
	log.SetOutput(r)
	t.Cleanup(func() { log.SetOutput(before) })
	return r
}

// cleanLogs fails on every error and panic that the server or the background program wrote down.
func (w *world) cleanLogs(server *recorder) {
	w.Helper()
	server.mu.Lock()
	logs := map[string]string{"the server": server.text.String()}
	server.mu.Unlock()
	kept, _ := filepath.Glob(filepath.Join(filepath.Dir(w.socket), "*.log"))
	size := 0
	for _, path := range append(kept, w.log.Name()) {
		raw, err := os.ReadFile(path)
		if err != nil {
			w.Fatal(err)
		}
		size += len(raw)
		logs[filepath.Base(path)] = string(raw)
	}
	if size == 0 {
		w.Error("the background program logged nothing, so its log proves nothing")
	}
	for name, text := range logs {
		for line := range strings.Lines(text) {
			if broken.MatchString(line) {
				w.Errorf("%s logged: %s", name, tail(strings.TrimSpace(line), 600))
			}
		}
	}
}
