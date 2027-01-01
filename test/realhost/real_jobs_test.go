package realhost

import (
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

// realJob is work that one real agent does with many of Misty's tools. Everything it should leave behind is looked up
// where it belongs, as in TestEveryTool, and never taken from what the agent says.
type realJob struct {
	name string
	// by is the agent that does it. The jobs are spread over the three, so each costs one run.
	by    string
	group group
	// asBot has the person's Bot do it, which has that agent for its CLI.
	asBot bool
	// asks are the person's messages, one after the other.
	asks []string
	// between goes on after the first message, before the second.
	between func(s *scene)
	lands   []check
}

// finds remembers the ID of something the agent made, which later checks can name.
func finds(name, query string, more ...string) check {
	return func(s *scene, _ called) string {
		in := []any{s.space}
		for _, one := range more {
			in = append(in, s.fill(one))
		}
		if s.ids[name] = s.one(query, in...); s.ids[name] == "" {
			return "there is no " + name
		}
		return ""
	}
}

// contains checks that a value of the database has all these words in it.
func contains(query string, words ...string) check {
	return func(s *scene, _ called) string {
		got := s.one(query, s.space)
		for _, word := range words {
			if !strings.Contains(got, s.fill(word)) {
				return "the database has " + tail(got, 400) + " without " + s.fill(word)
			}
		}
		return ""
	}
}

const aTask = `SELECT id FROM space_tasks WHERE space_id=$1 AND title ILIKE $2`

var realJobs = []realJob{{
	name: "channel", by: "claude",
	group: group{ready: func(s *scene) {
		s.ids["talk"] = s.seed("/spaces/"+s.space+"/conversations", args{"title": "kitchen"})
		s.ids["tap"] = s.posts(s.ids["talk"], "Team, the tap drips. Someone should order a new washer by 5 February 2027.")
		s.posts(s.ids["talk"], "We also have to call a plumber for the sink.")
		s.posts(s.ids["talk"], "And somebody please teach the cat to do the dishes. Just joking!")
		s.ids["team"] = s.seed("/spaces/"+s.space+"/teams", args{"name": "Home", "key": "HOM"})
	}},
	asks: []string{`Use Misty. Read what the team wrote in the channel "kitchen" of my Space "Work". For every real thing to do, and not for jokes, make one task in the team "Home", with a due day when one is named. ` +
		`Then answer in the thread of the first message that the tasks are there, and react to that message with 👍. Make a channel category "Done" with a new channel "old-kitchen" in it, post "Nothing here yet" there and pin that message. Mark "kitchen" as read.`},
	lands: []check{
		row("2", `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND team_id=$2`, "{team}"),
		row("2027-02-05", `SELECT due_on::date::text FROM space_tasks WHERE space_id=$1 AND title ILIKE '%washer%'`),
		row("1", `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND title ILIKE '%plumber%' AND due_on IS NULL`),
		row("{person}", `SELECT sender_user_id FROM space_messages WHERE space_id=$1 AND thread_root_id=$2`, "{tap}"),
		row("{person}|👍", `SELECT user_id,emoji FROM reactions WHERE space_id=$1 AND message_id=$2`, "{tap}"),
		finds("old", `SELECT c.id FROM space_conversations c JOIN space_channel_categories g ON g.id=c.category_id WHERE c.space_id=$1 AND c.title='old-kitchen' AND g.name='Done'`),
		mateSees("/spaces/{space}/conversations/{old}/pins", "Nothing here yet"),
		owns("true", `SELECT (read_message_seq>=3)::text FROM read_positions WHERE user_id=$1 AND conversation_id=$2`, "{talk}"),
	},
}, {
	name: "board", by: "codex",
	group: group{ready: func(s *scene) { s.ids["name"] = s.mate.Username }},
	asks: []string{`Use Misty. In my Space "Work" set up a board for a garden: a team "Garden" with the key GRD and the columns Next, Growing and Ready (that one is for what is done), a label "Urgent", and a project "Pond" of that team with the summary "A small pond". ` +
		`Put two tasks into the project: "Dig the hole", and "Buy fish", due 2027-02-01, high priority, with the label. "Buy fish" gets a sub-task "Find a shop" and is blocked by "Dig the hole". ` +
		`Assign "Dig the hole" to {name}, comment "Two meters deep" on it, link https://example.com/hole to it, attach a text file plan.txt with the words "Start at the fence", and move it to the column Growing. Duplicate "Find a shop" as "Find a second shop". ` +
		`Last, post the update "We begin" on the project, on track.`},
	lands: []check{
		finds("team", `SELECT id FROM space_teams WHERE space_id=$1 AND name='Garden' AND key='GRD'`),
		row("Next,Growing,Ready", `SELECT string_agg(name,',' ORDER BY position) FROM space_team_columns WHERE space_id=$1 AND team_id=$2`, "{team}"),
		finds("project", `SELECT id FROM space_projects WHERE space_id=$1 AND name='Pond' AND summary='A small pond'`),
		finds("hole", aTask, "Dig the hole"), finds("fish", aTask, "Buy fish"), finds("shop", aTask, "Find a shop"), finds("second", aTask, "Find a second shop"),
		row("{project}|2027-02-01|high|Urgent", `SELECT t.project_id,t.due_on::date::text,t.priority,n.name FROM space_tasks t JOIN space_task_label_links l ON l.task_id=t.id JOIN space_task_labels n ON n.id=l.label_id WHERE t.space_id=$1 AND t.id=$2`, "{fish}"),
		row("{fish}", `SELECT parent_task_id FROM space_tasks WHERE space_id=$1 AND id=$2`, "{shop}"),
		row("{hole}|{fish}|blocks", `SELECT source_task_id,target_task_id,kind FROM space_task_relations WHERE space_id=$1`),
		row("{mate}|Growing|{project}", `SELECT t.assignee_user_id,c.name,t.project_id FROM space_tasks t JOIN space_team_columns c ON c.id=t.column_id WHERE t.space_id=$1 AND t.id=$2`, "{hole}"),
		mateSees("/spaces/{space}/tasks/{hole}", "Two meters deep", "plan.txt"),
		row("https://example.com/hole", `SELECT url FROM space_task_links WHERE space_id=$1 AND task_id=$2`, "{hole}"),
		row("We begin|on_track", `SELECT body,health FROM space_project_updates WHERE space_id=$1 AND project_id=$2`, "{project}"),
	},
}, {
	name: "note", by: "agy",
	group: group{ready: func(s *scene) { s.ids["shelf"] = s.shelf() }},
	asks: []string{`Use Misty. In the notebook "Shelf" of my Space "Work", make a page "Paint" with one sentence, "These are our colors.", and under it a table with the columns Room and Color: Hall is blue, Kitchen is white, Bath is green.`,
		`There is a comment on the page "Paint". Do what it asks for on the page, answer it with one sentence, and resolve it. Then draw a canvas "Kitchen plan" in my Space with a box "Sink", a box "Stove" and an arrow from the first to the second.`},
	between: func(s *scene) {
		if s.ids["paint"] = s.one(`SELECT id FROM space_artifacts WHERE space_id=$1 AND name LIKE 'Paint%'`, s.space); s.ids["paint"] == "" {
			s.Fatal("there is no page Paint")
		}
		for _, wrong := range []string{note("{paint}", "These are our colors.", "Hall", "blue", "Bath", "green", "table")(s, called{}),
			row("{shelf}", `SELECT notebook_id FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{paint}")(s, called{})} {
			if wrong != "" {
				s.Error(wrong)
			}
		}
		made := s.mate.Do(http.MethodPost, "/v1/spaces/"+s.space+"/artifacts/"+s.ids["paint"]+"/comments",
			args{"artifact_type": "", "anchor": args{}, "body": "The bath is yellow now, please change it.", "mentions": []string{}}).Want(http.StatusCreated).Map()
		s.ids["thread"], _ = made["id"].(string)
	},
	lands: []check{
		note("{paint}", "yellow"),
		mateSees(inLibrary+"/{paint}/comments", "{person}"),
		row("{person}", `SELECT author_user_id FROM comments WHERE space_id=$1 AND parent_id=$2`, "{thread}"),
		row("{person}", `SELECT resolved_by_user_id FROM comments WHERE space_id=$1 AND id=$2 AND resolved_at IS NOT NULL`, "{thread}"),
		finds("plan", `SELECT id FROM space_artifacts WHERE space_id=$1 AND name LIKE 'Kitchen plan%'`), holds("{plan}", "Sink", "Stove", "arrow"),
	},
}, {
	name: "office", by: "claude",
	group: group{ready: func(s *scene) {
		s.ids["taps"] = s.puts("prices.md", "text/markdown", "A brass tap costs 47 euros. A steel tap costs 31 euros.\n")
	}},
	asks: []string{`Use Misty. In the Library of my Space "Work" is a price list, prices.md. From it make three files there: offer.docx, which offers one brass tap with its price; costs.xlsx with the two taps and a cell that adds their prices with a formula; and ` +
		`plan.pptx with two slides, "Our offer" and "Costs". Look at the offer and a slide as pictures to see that they are fine. Then change "brass" to "polished brass" in the offer, and save it also as offer.pdf. ` +
		`Last, rename prices.md to price-list.md.`},
	lands: []check{
		finds("doc", `SELECT id FROM space_artifacts WHERE space_id=$1 AND name='offer.docx'`), parts("{doc}", "word/document", "polished brass", "47"),
		finds("sheet", `SELECT id FROM space_artifacts WHERE space_id=$1 AND name='costs.xlsx'`), parts("{sheet}", "xl/worksheets/", "<f>", "78"),
		finds("slides", `SELECT id FROM space_artifacts WHERE space_id=$1 AND name='plan.pptx'`), parts("{slides}", "ppt/slides/slide", "Our offer", "Costs"),
		isPDF("offer.pdf"), row("price-list.md", `SELECT name FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{taps}"),
	},
}, {
	name: "week", by: "agy",
	group: group{ready: func(s *scene) {
		s.seed("/me/calendar/events", args{"kind": "event", "title": "Dentist", "start_at": "2027-01-04T09:00:00Z", "end_at": "2027-01-04T10:00:00Z"})
	}},
	asks: []string{`Use Misty. Save in my memory in Misty (memory_remember, not your own notes) that my plumber is called Ana. Then look at my calendar for Monday 4 January 2027, between 09:00 and 12:00 UTC, and add an event "Ana fixes the sink" of one hour in the first free hour there. ` +
		`Add an event "Party" on Friday 8 January 2027, 18:00 to 19:00 UTC, as a change of its own, and then undo that change. Write a page of my own (not in the Library) called "Week" that says when Ana comes. ` +
		`Last, look up in Misty's memory what my plumber is called, to see that it is there.`},
	lands: []check{
		owns("2027-01-04 10:00|2027-01-04 11:00", `SELECT to_char(start_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI'),to_char(end_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI') FROM owner_calendar_events WHERE owner_user_id=$1 AND title='Ana fixes the sink' AND trashed_at IS NULL`),
		owns("1|0", `SELECT count(*),count(*) FILTER (WHERE trashed_at IS NULL) FROM owner_calendar_events WHERE owner_user_id=$1 AND title='Party'`),
		owns("1", `SELECT count(*) FROM memory_facts WHERE owner_user_id=$1 AND statement ILIKE '%Ana%' AND forgotten_at IS NULL`),
		owns("1", `SELECT count(*) FROM owner_pages WHERE owner_user_id=$1 AND title='Week' AND body LIKE '%Ana%' AND trashed_at IS NULL`),
	},
}, {
	name: "automation", by: "codex",
	group: group{ready: func(s *scene) {
		s.ids["scout"] = s.newBot("Scout", nil).id
		s.brain.when("tap", func(*turn) string { return "The tap is dry." })
	}},
	asks: []string{`Use Misty. My Bot "Scout" should check the tap every weekday at nine in the morning, UTC. Make that automation, called "Tap round", and run it once now. Wait until that run is over and write what Scout answered into answer.txt in your folder. ` +
		`Then make a second one, "Night round", every day at 23:00, and pause it. Also ask Scout directly: "Is the tap dry?"`},
	lands: []check{
		automated(overview, "Tap round", "Night round", `"paused":true`, `"paused":false`),
		owns("1", `SELECT count(*) FROM owner_bot_jobs WHERE owner_user_id=$1 AND bot_id=$2 AND state='completed'`, "{scout}"),
		owns("1", `SELECT count(*) FROM owner_bot_exchanges WHERE owner_user_id=$1 AND to_bot_id=$2 AND kind='ask' AND state='completed'`, "{scout}"),
		func(s *scene, _ called) string {
			if raw, _ := os.ReadFile(s.at("answer.txt")); !strings.Contains(string(raw), "The tap is dry") {
				return "answer.txt holds " + string(raw)
			}
			return ""
		},
	},
}, {
	name: "branch", by: "claude",
	group: group{project: true},
	asks: []string{`Use Misty's tools for this, not plain Git, where they fit. ./check.sh fails in this project. Make a worktree with the branch misty/sink, fix it there so that README.md says the page has a sink, and commit that. ` +
		`Run ./check.sh there as a proof, and put the item "The check passes" on the proof checklist, done with that proof. Push the branch and open a draft pull request "Add a sink". Comment "Fixed in a draft" on issue 7. Don't change the main checkout.`},
	lands: []check{
		gitSays("sink", "remote:", "show", "misty/sink:README.md"), gitSays("", "remote:", "log", "--oneline", "main", "--grep", "sink"), gitSays("", "status", "--porcelain", "--", "README.md"),
		forgeGot("pr create"), forgeGot("--draft"), forgeGot("Add a sink"), forgeGot("issue comment 7"),
		onMac("passed 0", `SELECT state||' '||exit_code FROM build_proof_checks WHERE conversation='{chat}' ORDER BY started_at DESC, rowid DESC LIMIT 1`),
		onMac("1", `SELECT count(*) FROM build_proof_items WHERE conversation='{chat}' AND done=1 AND label LIKE '%check passes%'`),
	},
}, {
	name: "files", by: "codex",
	group: group{project: true, ready: func(s *scene) {
		s.brain.when("count to three", func(*turn) string { return "One, two, three." })
		s.brain.when("Count to three", func(*turn) string { return "One, two, three." })
		s.brain.when("four", func(*turn) string { return "One, two, three, four." })
	}},
	asks: []string{`Use Misty's file tools (files_*) and not your shell. In this project: make the folder docs, write docs/plan.txt with the lines "one sink" and "two taps", change "two" to "three" in it, rename it to list.txt, copy it to the top folder, move that copy to docs/second.txt, ` +
		`zip docs as docs.zip, and extract that into a new folder called again. Find out with a search which file mentions a kitchen and write its name into found.txt. ` +
		`Then start one claude agent with the task "Count to three", wait for it, send it "Now to four", wait again, and write its last answer into counted.txt.`},
	lands: []check{
		fileLike("docs/list.txt", "one sink\nthree taps"), fileLike("docs/second.txt", "one sink\nthree taps"), fileLike("again/docs/list.txt", "one sink\nthree taps"), gone("docs/plan.txt"), gone("list.txt"),
		fileLike("found.txt", "README.md"), fileLike("counted.txt", "four"),
	},
}, {
	name: "bot", by: "claude", asBot: true,
	group: group{project: true, ready: func(s *scene) { s.ids["head"] = s.git(s.project.folder, "rev-parse", "HEAD") }},
	asks: []string{`In the project "site", ./check.sh fails because README.md names no sink. Add the sentence "It has a sink." to README.md, run the check, push it as the branch misty/sink and open a draft pull request "Add a sink". ` +
		`Then remember that the site has a sink now, and change your manner to "Short answers".`},
	lands: []check{
		gitSays("It has a sink.", "remote:", "show", "misty/sink:README.md"), gitSays("", "remote:", "log", "--oneline", "main", "--grep", "sink"),
		gitSays("", "status", "--porcelain"), gitSays("{head}", "rev-parse", "HEAD"), forgeGot("--draft"), forgeGot("Add a sink"),
		owns("1", `SELECT count(*) FROM memory_facts WHERE owner_user_id=$1 AND statement ILIKE '%sink%' AND forgotten_at IS NULL`),
		owns("Short answers", `SELECT card_json::jsonb->>'manner' FROM owner_bots WHERE owner_user_id=$1 AND id=$2`, "{bot}"),
	},
}}

func fileLike(path, want string) check {
	return func(s *scene, _ called) string {
		raw, err := os.ReadFile(s.at(path))
		if err != nil {
			return err.Error()
		}
		if !strings.Contains(string(raw), want) {
			return path + " holds " + tail(string(raw), 300)
		}
		return ""
	}
}

// TestRealJobs has the agent that MISTY_REAL_CLI names do its share of the jobs, each message one real run on the owner's
// allowance. Without it an agent does nothing at all, for free, and every job has to be found undone. That the tools work
// is what TestEveryTool shows.
func TestRealJobs(t *testing.T) {
	by := config.Getenv("MISTY_REAL_CLI")
	server, base, door := startServer(t)
	// A real agent may get something wrong first and then right. What counts is what it leaves behind.
	t.Cleanup(func() { door.allow(` (400|403|404|409|422) `) })
	t.Run("job", func(t *testing.T) {
		for _, job := range realJobs {
			if by != "" && job.by != by {
				continue
			}
			t.Run(job.name, func(t *testing.T) {
				t.Parallel()
				own := *server
				own.T = t
				s := job.group.scene(joinWorld(t, &own, base, door, fresh("owner")), map[bool]string{true: "Bot", false: "chat"}[job.asBot])
				var real bool
				if s.chat.cli, real = s.realCLI(); !real {
					s.brain.plays(func(*turn) string { return "Finished." })
				}
				if job.group.ready != nil {
					job.group.ready(s)
				}
				job.does(s, real)
			})
		}
	})
}

func (job realJob) does(s *scene, real bool) {
	s.Helper()
	began, calls, undone := time.Now(), map[string]int{}, 0
	for n, ask := range job.asks {
		if n > 0 && !real {
			break
		}
		if n > 0 && job.between != nil {
			job.between(s)
		}
		if job.asBot {
			message := s.tell(s.mac, s.bot, s.fill(ask))
			s.untilWithin(6*time.Minute, "the Bot's job ends", func() bool {
				return slices.Contains([]string{"completed", "failed", "canceled", "needs_input"}, s.jobState(message))
			})
			s.Logf("the Bot's job is %s", s.one(`SELECT state,stop_reason,done_when_json::text,recorded_facts_json::text,report_json::text FROM owner_bot_jobs WHERE id=$1`, "queued_"+message))
			continue
		}
		id := s.chat.begin(s.fill(ask))
		s.untilWithin(6*time.Minute, "the job ends", func() bool { return s.app.ticket(id).over() })
		if got := s.app.ticket(id); got.State != "done" {
			s.Errorf("message %d ended %s: %s", n+1, got.State, got.Why)
		}
		for _, step := range s.app.did(id) {
			s.Log(step)
			for _, name := range step.calls {
				calls[name]++
			}
		}
	}
	s.Logf("%s by %s %s in %.0f s", job.name, s.chat.cli.engine, s.chat.cli.cheapest, time.Since(began).Seconds())
	tools, err := catalog()
	if err != nil {
		s.Fatal(err)
	}
	maps.DeleteFunc(calls, func(name string, _ int) bool { _, known := tools[name]; return !known })
	s.Logf("TOOLS %s", strings.Join(slices.Sorted(maps.Keys(calls)), " "))
	for _, look := range job.lands {
		if wrong := look(s, called{}); wrong != "" {
			if undone++; real {
				s.Error(wrong)
			} else {
				s.Log(wrong)
			}
		}
	}
	if !real && undone == 0 {
		s.Error("nobody did the job, and its checks found nothing missing")
	}
	if s.project != nil {
		out, _ := exec.Command("git", "-C", s.project.folder, "worktree", "list").CombinedOutput()
		s.Logf("the project's checkouts:\n%s", strings.ReplaceAll(string(out), filepath.Dir(s.project.folder), ""))
	}
}
