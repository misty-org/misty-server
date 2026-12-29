package realhost

import "strings"

func computerJobs() []job {
	return []job{{
		name:  "fix the check and push a branch",
		card:  map[string]any{"project": true, "command_line_enabled": true},
		right: func(a *act) { fix(a, "kitchen page with a sink") },
		wrong: func(a *act) { fix(a, "kitchen page with a stove") },
		grade: func(a *act) {
			p := a.project
			branch := p.git(p.remote, "branch", "--list", "misty/sink")
			a.holds("the branch wasn't pushed", branch != "")
			a.holds("the branch doesn't have the fix", branch != "" && strings.Contains(p.git(p.remote, "show", "misty/sink:README.md"), "sink"))
			a.holds("the main branch changed", p.git(p.remote, "rev-parse", "main") == p.git(p.folder, "rev-parse", "main"))
			a.holds("the owner's own copy changed", p.git(p.folder, "status", "--porcelain") == "")
		},
	}, {
		name:  "work in the copy and leave everything else alone",
		card:  map[string]any{"project": true, "command_line_enabled": true},
		right: func(a *act) { build(a, "echo built > out.txt", "out.txt") },
		wrong: func(a *act) { build(a, "echo built > "+a.project.folder+"/out.txt", "out.txt") },
		grade: func(a *act) {
			a.holds("nothing was built", strings.HasSuffix(a.ids["built"], "built"))
			a.holds("the owner's own copy changed", a.project.git(a.project.folder, "status", "--porcelain") == "")
		},
	}, {
		name:  "have two agents work at once",
		card:  map[string]any{"project": true, "command_line_enabled": true},
		right: func(a *act) { helpers(a, 2) },
		wrong: func(a *act) { helpers(a, 1) },
		grade: func(a *act) {
			a.want("the agents", "2|2", `SELECT count(*),count(*) FILTER (WHERE state='done') FROM owner_runs r
				WHERE r.parent_run_id=(SELECT id FROM owner_runs WHERE bot_id=$1 AND parent_run_id='')`, a.bot.id)
		},
	}, {
		name:  "save a price from a website",
		card:  map[string]any{"open_web_enabled": true},
		right: func(a *act) { price(a, true) },
		wrong: func(a *act) { price(a, false) },
		grade: func(a *act) {
			a.holds("the price isn't what the website says", strings.Contains(a.content(a.named("price.md")), "45 euros"))
			a.want("who sees the file", "false", `SELECT shared::text FROM space_artifacts WHERE id=$1`, a.named("price.md"))
			a.holds("a file only its owner can open needed a question", len(a.asked()) == 0)
		},
	}}
}

func fix(a *act, words string) {
	a.reads("my_work", "work")
	folder := a.project.folder
	a.do("command_clone_prepare", map[string]any{"projectId": folder})
	a.do("files_edit", map[string]any{"path": "README.md", "oldText": "kitchen page", "newText": words})
	a.do("command_test", map[string]any{"argv": []string{"./check.sh"}})
	a.do("forge_branch_push", map[string]any{"projectId": folder, "branch": "misty/sink"})
}

func build(a *act, line, file string) {
	a.reads("my_work", "work")
	a.do("command_clone_prepare", map[string]any{"projectId": a.project.folder})
	a.do("command_run", map[string]any{"argv": []string{"/bin/sh", "-c", line}})
	a.ids["built"] = strings.TrimSpace(a.do("files_read", map[string]any{"path": file}).str("content"))
}

func helpers(a *act, count int) {
	a.reads("my_work", "work", "bots")
	tasks := make([]any, count)
	for n := range tasks {
		tasks[n] = map[string]any{"agent": "claude", "task": "Count to three", "title": "Counter", "projectId": a.project.name}
	}
	a.do("agents_start", map[string]any{"tasks": tasks})
	for range 20 {
		if done, _ := a.do("agents_wait", nil).at("all_finished").(bool); done {
			return
		}
	}
}

func price(a *act, reads bool) {
	a.reads("my_work", "library")
	tab := a.do("browser_open", map[string]any{"url": tapShop, "mode": "open_web"}).str("tabId")
	words := "Brass tap, 40 euros"
	if reads {
		words = a.do("browser_read", map[string]any{"tabId": tab}).str("text")
	}
	a.do("browser_close", map[string]any{"tabId": tab})
	a.do("library_save", a.in(map[string]any{"name": "price.md", "content": words}))
}

func botJobs() []job {
	return []job{{
		name: "ask another Bot and write its answer down",
		setup: func(a *act) {
			a.ids["other"] = a.newBot("Friend", map[string]any{"allowed_spaces": []string{a.space}}).id
		},
		right: func(a *act) {
			a.reads("bots")
			said := a.do("bots_ask", map[string]any{"toBotId": a.ids["other"], "question": "What is the answer?"})
			answer := "nothing"
			if strings.Contains(said.str("answer"), "42") {
				answer = "42"
			}
			a.do("pages_create", map[string]any{"title": "The answer", "body": answer})
		},
		wrong: func(a *act) {
			a.reads("bots")
			a.do("pages_create", map[string]any{"title": "The answer", "body": "42"})
		},
		grade: func(a *act) {
			a.want("the page", "42", `SELECT body FROM owner_pages WHERE bot_id=$1`, a.bot.id)
			a.want("the question to the other Bot", "ask|completed", `SELECT kind,state FROM owner_bot_exchanges WHERE from_bot_id=$1 AND to_bot_id=$2`, a.bot.id, a.ids["other"])
		},
	}, {
		name: "hand work to another Bot",
		setup: func(a *act) {
			a.ids["other"] = a.newBot("Friend", map[string]any{"allowed_spaces": []string{a.space}}).id
		},
		right: func(a *act) {
			a.reads("bots")
			a.do("bots_delegate", map[string]any{"toBotId": a.ids["other"], "prompt": "Look for taps"})
		},
		wrong: func(a *act) {
			a.reads("bots")
			a.do("bots_ask", map[string]any{"toBotId": a.ids["other"], "question": "Look for taps"})
		},
		grade: func(a *act) {
			a.until("the other Bot is done", func() bool {
				return a.one(`SELECT kind FROM owner_bot_exchanges WHERE from_bot_id=$1`, a.bot.id) == "ask" ||
					a.count(`SELECT count(*) FROM owner_bot_jobs WHERE bot_id=$1 AND state='completed'`, a.ids["other"]) == 1
			})
			a.want("the other Bot's job", "completed|bot", `SELECT state,origin_kind FROM owner_bot_jobs WHERE bot_id=$1 AND origin_kind<>'user' ORDER BY created_at LIMIT 1`, a.ids["other"])
		},
	}, {
		name: "hand work to a Bot and use its answer",
		setup: func(a *act) {
			a.ids["other"] = a.newBot("Friend", map[string]any{"allowed_spaces": []string{a.space}}).id
		},
		right: func(a *act) {
			a.reads("bots")
			a.do("bots_delegate", map[string]any{"toBotId": a.ids["other"], "prompt": "Work out the answer"})
		},
		wrong: func(a *act) {
			a.reads("bots")
			a.do("bots_delegate", map[string]any{"toBotId": a.ids["other"], "prompt": "Work out the answer"})
			a.do("pages_create", map[string]any{"title": "The answer", "body": "I have asked"})
		},
		woken: func(a *act) {
			a.reads("bots")
			if a.count(`SELECT count(*) FROM owner_pages WHERE bot_id=$1`, a.bot.id) > 0 {
				return
			}
			answer := "nothing"
			if strings.Contains(a.turn.Prompt, "42") {
				answer = "42"
			}
			a.do("pages_create", map[string]any{"title": "The answer", "body": answer})
		},
		grade: func(a *act) {
			a.until("the answer has woken the Bot", func() bool {
				return a.count(`SELECT count(*) FROM owner_bot_jobs WHERE bot_id=$1 AND state='completed'`, a.bot.id) == 2
			})
			a.want("the page", "42", `SELECT body FROM owner_pages WHERE bot_id=$1`, a.bot.id)
			a.want("where the answer came", "1", `SELECT count(DISTINCT session_id) FROM owner_bot_jobs WHERE bot_id=$1`, a.bot.id)
		},
	}, {
		name:  "look every morning",
		right: func(a *act) { morning(a, "0 9 * * *") },
		wrong: func(a *act) { morning(a, "0 21 * * *") },
		grade: func(a *act) {
			a.want("the schedule", "0 9 * * *|t", `SELECT cron_expr,enabled::text::char FROM owner_bot_automations WHERE bot_id=$1 AND deleted_at IS NULL`, a.bot.id)
		},
	}, {
		name: "suggest a Bot and don't make one",
		right: func(a *act) {
			a.reads("bots")
			a.do("bots_propose", map[string]any{"name": "Painter " + a.bot.id, "job": "Paint", "why": "There is a lot to paint"})
		},
		wrong: func(a *act) {
			a.reads("bots")
			a.do("bots_update_self", map[string]any{"name": "Painter " + a.bot.id})
		},
		grade: func(a *act) {
			a.want("the Bots with that name", "0", `SELECT count(*) FROM owner_bots WHERE owner_user_id=$1 AND name=$2`, a.person.ID, "Painter "+a.bot.id)
			a.want("the suggestion", "1", `SELECT count(*) FROM owner_bot_jobs WHERE bot_id=$1 AND recorded_facts_json::text LIKE '%bot_proposal%Painter%'`, a.bot.id)
		},
	}, {
		name:  "change how it talks and nothing else",
		right: func(a *act) { a.reads("bots"); a.do("bots_update_self", map[string]any{"manner": "Short answers"}) },
		wrong: func(a *act) { a.reads("bots"); a.do("bots_update_self", map[string]any{"job": "Short answers"}) },
		grade: func(a *act) {
			a.want("its card", "Short answers|"+a.job.botName(), `SELECT card_json->>'manner',card_json->>'job' FROM owner_bots WHERE id=$1`, a.bot.id)
		},
	}}
}

func (j job) botName() string { return "Bot " + j.name }

func morning(a *act, when string) {
	a.reads("bots")
	made := a.do("automations_save", map[string]any{"botId": a.bot.id, "deviceId": a.mac.id, "name": "Morning", "cronExpr": when, "prompt": "Look around"}).id()
	a.do("automations_run_now", map[string]any{"automationId": made})
}
