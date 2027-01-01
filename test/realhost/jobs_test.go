package realhost

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// job is something a person asks a Bot to do. A stand-in plays it twice: once right, and once with a mistake an agent
// makes. The database says how it went, never what the agent claims, and it has to tell the two apart.
type job struct {
	name  string
	card  map[string]any
	owner string // How the owner answers a question. They say yes when it is empty.
	setup func(*act)
	right func(*act)
	wrong func(*act)
	// woken is what the Bot does when an answer it waited for wakes it.
	woken func(*act)
	grade func(*act)
}

// act is one job being played, in a Space of its own.
type act struct {
	*world
	job      job
	space    string
	bot      *bot
	project  *project
	day      time.Time
	ids      map[string]string
	turn     *turn
	mu       sync.Mutex
	steps    []string
	problems []string
}

var (
	// A signature is random letters, some of which look like an ID, so it goes first.
	signed = regexp.MustCompile(`eyJ[\w.-]+`)
	anID   = regexp.MustCompile(`\b[a-z_]+_[0-9a-zA-Z-]{8,}\b|[0-9a-f]{8}-[0-9a-f-]{27}|\b[0-9a-f]{12,64}\b`)
	aTime  = regexp.MustCompile(`\d{4}-\d\d-\d\d([T ]\d\d:\d\d[0-9:.]*(Z|[+-]\d\d:?\d\d)?)?`)
	aPlace = regexp.MustCompile(`/private/tmp/mr-\d+[^"\s]*`)
)

// everyones are the lists that also hold what other jobs of the same person made.
var everyones = []string{"spaces_list", "bots_list", "pages_list", "memory_recall", "calendar_", "projects_list", "chats_list", "agents_"}

// do has the agent use a tool, and keeps what came of it in words that are the same each time.
func (a *act) do(name string, args map[string]any) called {
	result := a.turn.tool(name, args)
	said := result.Text
	if slices.ContainsFunc(everyones, func(list string) bool { return strings.HasPrefix(name, list) }) {
		said = ""
	}
	said = aPlace.ReplaceAllString(aTime.ReplaceAllString(anID.ReplaceAllString(signed.ReplaceAllString(said, "<signed>"), "<id>"), "<time>"), "<place>")
	a.mu.Lock()
	defer a.mu.Unlock()
	a.steps = append(a.steps, fmt.Sprintf("%s ok=%v %s", name, result.OK, said))
	return result
}

// in adds the Space to a tool's input.
func (a *act) in(args map[string]any) map[string]any {
	args["spaceId"] = a.space
	return args
}

func (a *act) reads(pages ...string) {
	for _, page := range pages {
		a.do("permissions_read", a.in(map[string]any{"page": page}))
	}
}

// want is one line of a grade: a value in the database.
func (a *act) want(what, want, query string, args ...any) {
	if got := a.one(query, args...); got != want {
		a.problems = append(a.problems, fmt.Sprintf("%s is %q, not %q", what, got, want))
	}
}

func (a *act) holds(what string, ok bool) {
	if !ok {
		a.problems = append(a.problems, what)
	}
}

// asked is what the Bot asked its owner, in order.
func (a *act) asked() (actions []string) {
	for _, q := range a.questions("") {
		if q.BotID == a.bot.id {
			actions = append(actions, q.Action)
		}
	}
	return actions
}

func (a *act) hm(hour, minute int) string {
	return a.day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute).Format(time.RFC3339)
}

func (a *act) team(name, key string) string {
	return a.seed("/spaces/"+a.space+"/teams", map[string]any{"name": name, "key": key})
}

func (a *act) task(team, title string, more map[string]any) string {
	body := map[string]any{"team_id": team, "title": title}
	for name, value := range more {
		body[name] = value
	}
	return a.seed("/spaces/"+a.space+"/tasks", body)
}

func (a *act) channel(title string) string {
	return a.seed("/spaces/"+a.space+"/conversations", map[string]any{"title": title})
}

func (a *act) said(channel, text string) string {
	return a.seed("/spaces/"+a.space+"/conversations/"+channel+"/messages",
		map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "client_nonce": fresh("nonce")})
}

// file puts a file into the Space's Library as the person, where everyone sees it.
func (a *act) file(name, mime string, content []byte) string {
	a.Helper()
	return a.seed("/spaces/"+a.space+"/artifacts", map[string]any{"id": "art_" + uuid.NewString(), "name": name, "mime": mime, "upload_id": a.landed(content), "shared": true})
}

func (a *act) landed(content []byte) string { return a.landedIn(a.space, content) }

// landedIn sends bytes to a Space's Library, ready to become a file.
func (w *world) landedIn(space string, content []byte) string {
	w.Helper()
	sum := sha256.Sum256(content)
	var started struct {
		ID      string `json:"upload_id"`
		Present bool   `json:"present"`
		Single  struct {
			URL, Method string
			Headers     map[string]string
		} `json:"single"`
	}
	w.ask(w.mac, http.MethodPost, "/spaces/"+space+"/artifacts/uploads", map[string]any{"sha256": hex.EncodeToString(sum[:]), "size": len(content)}, &started)
	if !started.Present {
		request, err := http.NewRequestWithContext(w.Context(), started.Single.Method, started.Single.URL, bytes.NewReader(content))
		if err != nil {
			w.Fatal(err)
		}
		for name, value := range started.Single.Headers {
			request.Header.Set(name, value)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			w.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode >= 300 {
			w.Fatalf("sending w file = %d", response.StatusCode)
		}
	}
	return started.ID
}

// content is a Library file as the person downloads it.
func (a *act) content(id string) string { return a.contentIn(a.space, id) }

func (w *world) contentIn(space, id string) string {
	w.Helper()
	status, text := w.send(w.mac, http.MethodGet, "/spaces/"+space+"/artifacts/"+id+"/content", nil)
	if status != http.StatusOK {
		return fmt.Sprintf("(%d)", status)
	}
	return string(text)
}

// named finds a Library file by its name.
func (a *act) named(name string) string {
	return a.one(`SELECT id FROM space_artifacts WHERE space_id=$1 AND name=$2 AND trashed_at IS NULL ORDER BY created_at LIMIT 1`, a.space, name)
}

func (a *act) inside(id, prefix string) string { return partsOf(a.content(id), prefix) }

// partsOf is the text of every part of an Office file whose name starts with a prefix.
func partsOf(raw, prefix string) string {
	files, err := zip.NewReader(strings.NewReader(raw), int64(len(raw)))
	if err != nil {
		return ""
	}
	var all strings.Builder
	for _, file := range files.File {
		if !strings.HasPrefix(file.Name, prefix) {
			continue
		}
		part, err := file.Open()
		if err != nil {
			return ""
		}
		_, _ = io.Copy(&all, part)
		_ = part.Close()
	}
	return all.String()
}

// stage plays many jobs at once in one world, each in its own Space with its own Bot.
type stage struct {
	*world
	mu     sync.Mutex
	acts   map[string]*act
	byBot  map[string]*act
	script map[string]func(*act)
	days   int
}

func newStage(w *world) *stage {
	s := &stage{world: w, acts: map[string]*act{}, byBot: map[string]*act{}, script: map[string]func(*act){}}
	s.app.answers(s.browserStandIn())
	s.answers(s.mac, func(q question) string {
		s.mu.Lock()
		defer s.mu.Unlock()
		if a := s.byBot[q.BotID]; a != nil && a.job.owner != "" {
			return a.job.owner
		}
		return "allowed_once"
	})
	s.brain.plays(func(turn *turn) (said string) {
		// What a schedule asks comes after what the person asked before.
		if strings.Contains(turn.Prompt, "Look around") {
			return "All is well."
		}
		key, _, _ := strings.Cut(after(turn.Prompt, "[job "), "]")
		s.mu.Lock()
		a, script := s.acts[key], s.script[key]
		// A Bot works in a folder of its own, also when something wakes it. What woke it comes after what it was asked.
		if a == nil || strings.Contains(turn.Prompt, "[WAKE EVENTS") {
			a, script = nil, nil
			for bot, one := range s.byBot {
				if strings.Contains(turn.Folder, bot) {
					a, script = one, one.job.woken
				}
			}
		}
		s.mu.Unlock()
		if a == nil || script == nil {
			return "Fine, it is 42."
		}
		a.turn = turn
		script(a)
		return "I did what you asked."
	})
	return s
}

func after(text, mark string) string {
	_, rest, _ := strings.Cut(text, mark)
	return rest
}

// enter gets a job ready: its Space, its Bot and what is there already.
func (s *stage) enter(j job, variant string) (key string, a *act) {
	s.Helper()
	s.days++
	// One address may make only so many Spaces in a minute.
	maker := *s.person
	maker.Address = fmt.Sprintf("10.9.%d.%d:4000", names.Add(1)%250, s.days%250)
	a = &act{world: s.world, job: j, space: maker.Space("Job"), ids: map[string]string{},
		day: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, s.days)}
	s.openAll(a.space)
	card := map[string]any{"allowed_spaces": []string{a.space}}
	for name, value := range j.card {
		card[name] = value
	}
	if card["project"] == true {
		delete(card, "project")
		a.project = s.newProject(fmt.Sprintf("site%d", s.days))
		card["allowed_projects"] = []string{a.project.folder}
	}
	a.bot = s.newBot("Bot "+j.name, card)
	if j.setup != nil {
		j.setup(a)
	}
	key = j.name + " " + variant
	script := j.right
	if variant == "wrong" {
		script = j.wrong
	}
	s.mu.Lock()
	s.acts[key], s.script[key], s.byBot[a.bot.id] = a, script, a
	s.mu.Unlock()
	return key, a
}

// over waits for a job and says what is wrong with what it left behind.
func (s *stage) over(key string, a *act, message string) []string {
	s.Helper()
	s.untilWithin(3*stepLimit, "the job "+key+" ends", func() bool {
		state := s.jobState(message)
		return state != "" && state != "running" && state != "queued" && state != "waiting"
	})
	if state := s.jobState(message); state != "completed" {
		a.problems = append(a.problems, "the job ended "+state)
	}
	a.job.grade(a)
	return a.problems
}

// played is how one job went.
type played struct {
	key, variant, message string
	act                   *act
	problems              []string
}

// play has every job done at once, and says how each went.
func (s *stage) play(jobs []job, variants ...string) []*played {
	s.Helper()
	var all []*played
	for _, j := range jobs {
		for _, variant := range variants {
			key, a := s.enter(j, variant)
			all = append(all, &played{key: key, variant: variant, act: a})
		}
	}
	for _, p := range all {
		p.message = s.tell(s.mac, p.act.bot, "Please do it. [job "+p.key+"]")
	}
	for _, p := range all {
		p.problems = s.over(p.key, p.act, p.message)
	}
	return all
}

// people is how many share the jobs, each with a computer of their own.
const people = 4

var onlyJob = flag.String("job", "", "play only the jobs with these words in their name")

// TestJobs plays every job right and wrong, all of them at once.
func TestJobs(t *testing.T) {
	jobs, names := slices.DeleteFunc(allJobs(), func(j job) bool { return !strings.Contains(j.name, *onlyJob) }), map[string]bool{}
	for _, j := range jobs {
		if names[j.name] {
			t.Fatalf("two jobs are called %s", j.name)
		}
		names[j.name] = true
	}
	server, base, door := startServer(t)
	var right, caught atomic.Int64
	t.Run("people", func(t *testing.T) {
		for n := range people {
			t.Run(fmt.Sprint(n+1), func(t *testing.T) {
				t.Parallel()
				var mine []job
				for at := n; at < len(jobs); at += people {
					mine = append(mine, jobs[at])
				}
				for _, p := range newStage(joinWorld(t, server, base, door, fmt.Sprint("person", n))).play(mine, "right", "wrong") {
					steps := tail(strings.Join(p.act.steps, "\n    "), 4000)
					switch {
					case p.variant == "right" && len(p.problems) > 0:
						t.Errorf("%s:\n    %s\n    %s", p.key, strings.Join(p.problems, "\n    "), steps)
					case p.variant == "right":
						right.Add(1)
					case len(p.problems) == 0:
						t.Errorf("%s: nobody noticed the mistake\n    %s", p.key, steps)
					default:
						caught.Add(1)
					}
				}
			})
		}
	})
	t.Logf("%d jobs: %d done right, %d mistakes caught", len(jobs), right.Load(), caught.Load())
}

func text(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
