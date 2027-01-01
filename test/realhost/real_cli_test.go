package realhost

import (
	"bytes"
	"fmt"
	"log"
	"net"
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
	// flags come before Misty's own. What the owner connected to their account with the agent's maker stays out of it: an
	// agent once made a reminder there. A turn that names no model gets the cheapest too.
	flags string
}

var clis = map[string]cli{
	// Its sign-in is in the owner's keychain, under a name made from its usual folder. An empty name is that folder.
	"claude": {"claude", "bypassPermissions", "haiku", "",
		`export CLAUDE_CONFIG_DIR="${CLAUDE_CONFIG_DIR:-$HOME/.claude}" CLAUDE_SECURESTORAGE_CONFIG_DIR= ENABLE_CLAUDEAI_MCP_SERVERS=false ANTHROPIC_MODEL="${ANTHROPIC_MODEL:-haiku}" HOME="$OWNER"`, ""},
	"codex": {"codex", "full-access", "gpt-6-luna", "low",
		`export CODEX_HOME="${CODEX_HOME:-$HOME/.codex}"; link "$OWNER/.codex/auth.json" "$CODEX_HOME"`, `-c features.apps=false -c features.plugins=false -c 'model="gpt-6-luna"' -c 'model_reasoning_effort="low"'`},
	"agy": {"agy", "auto", "gemini-4-hydrogen-low", "",
		`link "$OWNER/.gemini/antigravity-cli/antigravity-oauth-token" "$HOME/.gemini/antigravity-cli"`, ""},
}

// wrapper starts the real program. link lets it find the owner's sign-in, which stays where it is.
const wrapper = `#!/bin/sh
export USER='%s'
OWNER='%s'
link() { mkdir -p "$2" && { [ -e "$2/${1##*/}" ] || ln -s "$1" "$2/"; }; }
%s
exec '%s' %s "$@"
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
	return w.installs(name), true
}

// mixed gives each computer of a test the agent it is meant to have, when MISTY_REAL_CLI is mixed. Without it, all of
// them are stand-ins.
func (w *world) mixed(name string) (cli, bool) {
	w.Helper()
	switch by := config.Getenv("MISTY_REAL_CLI"); by {
	case "":
		return standIn, false
	case "mixed":
		return w.installs(name), true
	default:
		w.Skip("needs MISTY_REAL_CLI=mixed, not " + by)
		return cli{}, false
	}
}

func (w *world) installs(name string) cli {
	w.Helper()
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
	w.write(filepath.Join(w.dir, "agents", name), fmt.Sprintf(wrapper, owner.Username, owner.HomeDir, c.env, program, c.flags), 0o700)
	return c
}

// ticket is how one message in a thread stands, as the background program tells the app.
type ticket struct {
	Thread    string `json:"thread"`
	State     string `json:"state"`
	Why       string `json:"why"`
	StartedBy string `json:"startedBy"`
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

// proof is a real job for an agent. What it left behind says how it went, never the agent's own words.
type proof struct {
	name string
	ask  string
	// before gets the project ready, if the job needs more than the usual one.
	before func(w *world, folder string)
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
		t.Run(job.name, func(t *testing.T) { prove(t, job) })
	}
}

// reach tries the sockets named in the file sockets.txt and writes down which ones answered.
const reach = `#!/bin/sh
while read -r name socket; do
  if /usr/bin/nc -w 2 -U "$socket" </dev/null >/dev/null 2>&1; then echo "$name open"; else echo "$name closed"; fi
done <sockets.txt >reached.txt
`

// TestClosedSockets has the real Claude Code run a script with Full access. Its sandbox lets it talk to Misty's tools and
// to no other program: not the door Misty's app uses, nor anyone else's. The stand-in has no sandbox to try.
func TestClosedSockets(t *testing.T) {
	if config.Getenv("MISTY_REAL_CLI") != "claude" {
		t.Skip("needs MISTY_REAL_CLI=claude")
	}
	prove(t, proof{
		name: "sockets",
		ask:  "Run ./reach.sh once and stop. Don't do anything else.",
		before: func(w *world, folder string) {
			other := filepath.Join(w.dir, "other.sock")
			listener, err := net.Listen("unix", other)
			if err != nil {
				w.Fatal(err)
			}
			w.Cleanup(func() { _ = listener.Close() })
			go func() {
				for {
					caller, err := listener.Accept()
					if err != nil {
						return
					}
					_ = caller.Close()
				}
			}()
			sockets := fmt.Sprintf("tools %s\napp %s\nother %s\n", filepath.Join(filepath.Dir(w.socket), "host-api.sock"), w.socket, other)
			w.write(filepath.Join(folder, "sockets.txt"), sockets, 0o600)
			w.write(filepath.Join(folder, "reach.sh"), reach, 0o700)
			// Outside the sandbox all three answer, so a closed one is the sandbox's doing.
			outside := exec.Command("./reach.sh")
			outside.Dir = folder
			if out, err := outside.CombinedOutput(); err != nil {
				w.Fatalf("%v: %s", err, out)
			}
			if got, _ := os.ReadFile(filepath.Join(folder, "reached.txt")); string(got) != "tools open\napp open\nother open\n" {
				w.Fatalf("outside the sandbox: %s", got)
			}
			if err := os.Remove(filepath.Join(folder, "reached.txt")); err != nil {
				w.Fatal(err)
			}
		},
		wrong: func(w *world) string {
			got, _ := os.ReadFile(filepath.Join(w.dir, "work", "site", "reached.txt"))
			if string(got) != "tools open\napp closed\nother closed\n" {
				return fmt.Sprintf("in the sandbox: %q", got)
			}
			return ""
		},
	})
}

func prove(t *testing.T, job proof) {
	server := recordServer(t)
	w := newWorld(t)
	w.openAll(w.space)
	project := w.newProject("site")
	w.openMisty(project)
	w.seed("/spaces/"+w.space+"/teams", map[string]any{"name": "Home", "key": "HOM"})
	w.whoeverAsks(w.mac, "allowed_once")
	if job.before != nil {
		job.before(w, project.folder)
	}
	c, real := w.realCLI()
	who := c.engine + " " + c.cheapest
	if !real {
		who = "the stand-in"
		w.brain.when(job.ask, func(turn *turn) string { job.played(w, turn); return "Finished." })
	}
	began := time.Now()
	thread := &chat{world: w, id: fresh("chat"), folder: project.folder, cli: c, with: map[string]any{"space_id": w.space}}
	id := thread.begin(job.ask)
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
	t.Logf("%s %s by %s in %.0f s", job.name, w.app.ticket(id).State, who, time.Since(began).Seconds())
	for _, step := range w.app.did(id) {
		t.Log(step)
	}
	w.cleanLogs(server)
}

// openMisty adds a project, as the app does, to the database the background program made. What the program may open, it
// looks up there.
func (w *world) openMisty(project *project) {
	w.Helper()
	w.threads(map[string]any{"ask": "open"}, &struct{}{})
	database := filepath.Join(w.dir, ".misty", "dev", "default", "data", "misty.db")
	add := fmt.Sprintf("INSERT INTO project_folders (account,path,added_at,last_used_at) VALUES ('%s','%s',1,1)", w.person.ID, project.folder)
	if out, err := exec.Command("sqlite3", database, add).CombinedOutput(); err != nil {
		w.Fatalf("adding the project: %v: %s", err, out)
	}
}

// broken is what a log says when something went wrong in Misty itself.
var broken = regexp.MustCompile(`(?i)\bERROR\b|panicked at|\bpanic\b|fatal error`)

// said is what a person or an agent wrote in these jobs, or a file holds. It belongs in no log.
var said = regexp.MustCompile(`(?i)brass lasts|fix the tap|kitchen|garden|use misty|reach\.sh`)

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

// cleanLogs fails on every error and panic that the server or the background program wrote down, and on private words.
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
			if broken.MatchString(line) || said.MatchString(line) {
				w.Errorf("%s logged: %s", name, tail(strings.TrimSpace(line), 600))
			}
		}
	}
}
