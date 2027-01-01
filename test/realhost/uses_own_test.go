package realhost

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// chatted saves a finished turn of one of the person's own chats, as the app does.
func (w *world) chatted(session, prompt, reply string) {
	w.Helper()
	w.ask(w.mac, http.MethodPut, "/me/agent-sessions", args{"id": session, "workspace_id": fresh("ws"), "device_id": w.mac.id, "engine_id": "claude", "title": "About " + prompt}, nil)
	w.ask(w.mac, http.MethodPut, "/me/agent-sessions/"+session+"/turns", args{"turns": []any{args{"id": fresh("turn"), "state": "completed",
		"device_id": w.mac.id, "started_at": time.Now(), "document": args{"run": args{"prompt": prompt},
			"events": []any{args{"kind": "message", "payload": args{"text": reply}}}}}}}, nil)
}

// cards reads what waits for the person on their computer: proposals and secrets an agent asked for.
func cards(words ...string) check {
	return func(s *scene, _ called) string {
		raw, _ := os.ReadFile(filepath.Join(s.dir, ".misty", "agent_proposals.json"))
		for _, word := range words {
			if !strings.Contains(string(raw), word) {
				return "the waiting cards are " + tail(string(raw), 600)
			}
		}
		return ""
	}
}

// automated checks what the computer keeps about the person's workflows, as the Automations page reads it.
func automated(ask args, words ...string) check {
	return func(s *scene, _ called) string {
		var answer json.RawMessage
		in, _ := s.filled(ask).(args)
		s.app.json(args{"Workflows": args{"ask": str(in)}}, &answer)
		for _, word := range words {
			if missing, no := strings.CutPrefix(word, "not "); no && strings.Contains(string(answer), s.fill(missing)) {
				return "Automations still has " + s.fill(missing)
			} else if !no && !strings.Contains(string(answer), s.fill(word)) {
				return "Automations has " + tail(string(answer), 700)
			}
		}
		return ""
	}
}

var (
	day      = args{"from": "2027-01-04T00:00:00Z", "to": "2027-01-05T00:00:00Z"}
	overview = args{"do": "overview"}
)

const onePage = `SELECT title,body,revision::text,(trashed_at IS NOT NULL)::text FROM owner_pages WHERE owner_user_id=$1 AND id=$2`

var ownGroups = []group{{
	name:  "pages",
	bot:   true,
	pages: []string{"bots", "library"},
	uses: []use{
		{tool: "pages_create", args: args{"title": "Taps", "body": "Brass lasts longer.", "sources": []any{args{"title": "Tap shop", "url": "https://example.com/taps"}}, "notChecked": []string{"The price"}},
			keep: "page", lands: []check{owns("Taps|Brass lasts longer.|1|false", onePage, "{page}")}},
		{tool: "pages_update", args: args{"pageId": "{page}", "revision": 1, "body": "Brass lasts longest."}, lands: []check{owns("Taps|Brass lasts longest.|2|false", onePage, "{page}")}},
		{tool: "pages_get", args: args{"pageId": "{page}"}, lands: []check{says("Brass lasts longest.", "The price", "Tap shop")}},
		{tool: "pages_list", lands: []check{says("{page}", "Taps")}},
		{tool: "pages_add_to_library", args: args{"pageId": "{page}"}, asks: true, lands: []check{mateSees(inLibrary, "Taps"), owns("{space}", `SELECT published_space_id FROM owner_pages WHERE owner_user_id=$1 AND id=$2`, "{page}")}},
		{tool: "pages_trash", args: args{"pageId": "{page}"}, lands: []check{owns("true", `SELECT (trashed_at IS NOT NULL)::text FROM owner_pages WHERE owner_user_id=$1 AND id=$2`, "{page}")}},
		{tool: "pages_restore", args: args{"pageId": "{page}"}, lands: []check{owns("false", `SELECT (trashed_at IS NOT NULL)::text FROM owner_pages WHERE owner_user_id=$1 AND id=$2`, "{page}")}},
	},
}, {
	name:  "calendar",
	bot:   true,
	pages: []string{"calendar"},
	ready: func(s *scene) {
		s.seed("/me/calendar/events", args{"kind": "event", "title": "Dentist", "start_at": "2027-01-04T09:00:00Z", "end_at": "2027-01-04T09:30:00Z"})
	},
	uses: []use{
		{tool: "calendar_read", args: day, lands: []check{says("Dentist")}},
		{tool: "calendar_availability", args: day, lands: []check{says("2027-01-04T09:30")}},
		{tool: "calendar_change", args: args{"note": "Focus", "items": []any{args{"op": "create", "kind": "event", "title": "Fix the sink", "start_at": "2027-01-04T10:00:00Z", "end_at": "2027-01-04T11:00:00Z"}}}, lands: []check{
			keeps("change", "results", "change_id"),
			owns("2027-01-04 10:00|false", `SELECT to_char(start_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI'),(trashed_at IS NOT NULL)::text FROM owner_calendar_events WHERE owner_user_id=$1 AND title='Fix the sink'`)}},
		{tool: "calendar_undo", args: args{"changeId": "{change}"}, lands: []check{
			owns("0", `SELECT count(*) FROM owner_calendar_events WHERE owner_user_id=$1 AND title='Fix the sink' AND trashed_at IS NULL`)}},
		{tool: "calendar_read", args: day, lands: []check{silent("Fix the sink")}},
	},
}, {
	name:  "memory",
	bot:   true,
	pages: []string{"memory"},
	uses: []use{
		{tool: "memory_remember", args: args{"text": "The plumber is called Ana.", "subjects": []string{"Ana"}}, keep: "fact", lands: []check{
			owns("The plumber is called Ana.|false", `SELECT statement,shared::text FROM memory_facts WHERE owner_user_id=$1 AND id=$2`, "{fact}")}},
		{tool: "memory_recall", args: args{"query": "plumber"}, lands: []check{says("called Ana")}},
		{tool: "memory_open", args: args{"id": "{fact}"}, lands: []check{says("called Ana")}},
		{tool: "memory_forget", args: args{"id": "{fact}"}, lands: []check{owns("true", `SELECT (forgotten_at IS NOT NULL)::text FROM memory_facts WHERE owner_user_id=$1 AND id=$2`, "{fact}")}},
		{tool: "memory_recall", args: args{"query": "plumber"}, lands: []check{silent("is called Ana")}},
	},
}, {
	name:  "bots",
	bot:   true,
	pages: []string{"bots"},
	ready: func(s *scene) {
		s.ids["scout"] = s.newBot("Scout", nil).id
		if s.ids["whose"] = s.ids["scout"]; s.bot != nil {
			s.ids["whose"] = s.bot.id
		}
		s.brain.when("What is the answer", func(*turn) string { return "It is 42." })
		s.brain.when("Look for taps", func(*turn) string { return "Found three taps." })
	},
	uses: []use{
		{tool: "bots_list", lands: []check{says("{scout}", "Scout")}},
		{tool: "bots_get", args: args{"botId": "{scout}"}, lands: []check{says("Scout")}},
		{tool: "bots_ask", args: args{"toBotId": "{scout}", "question": "What is the answer?"}, lands: []check{says("42"),
			soon(owns("completed|It is 42.", `SELECT state,response FROM owner_bot_exchanges WHERE owner_user_id=$1 AND to_bot_id=$2 AND kind='ask'`, "{scout}"))}},
		{tool: "bots_delegate", args: args{"toBotId": "{scout}", "prompt": "Look for taps"}, lands: []check{
			soon(owns("completed", `SELECT state FROM owner_bot_jobs WHERE owner_user_id=$1 AND bot_id=$2 ORDER BY created_at DESC LIMIT 1`, "{scout}"))}},
		// A Bot reads back what it did itself, and a chat what any of the person's Bots did.
		{tool: "bots_job_history", args: args{"botId": "{whose}"}, lands: []check{says("{whose}", `"jobs"`, `"state"`)}},
		{tool: "bots_propose", args: args{"name": "Painter", "job": "Paint", "why": "There is a lot to paint"}, lands: []check{says("Painter"), owns("0", `SELECT count(*) FROM owner_bots WHERE owner_user_id=$1 AND name='Painter'`)}},
	},
}, {
	name:  "a bot about itself",
	alone: true,
	bot:   true,
	pages: []string{"bots"},
	uses: []use{
		// A Bot has one chat now and the server keeps no name for it, so this tool can't work any more.
		{tool: "bots_conversation_title", args: args{"title": "House work"}, no: "400"},
		{tool: "bots_checklist", args: args{"items": []any{args{"label": "The walls are painted"}}}, lands: []check{says("The walls are painted")}},
		{tool: "bots_checklist", args: args{"items": []any{args{"id": "c1", "done": true, "facts": []any{"f1_000000"}}}}, lands: []check{says("not a fact of this job")}},
		{tool: "bots_checklist", args: args{"items": []any{args{"id": "c1", "skip": "There is nothing to paint with"}}}, lands: []check{says("skipped")}},
		{tool: "bots_update_self", args: args{"manner": "Short answers"}, lands: []check{owns("Short answers|2", `SELECT card_json::jsonb->>'manner',card_version::text FROM owner_bots WHERE owner_user_id=$1 AND id=$2`, "{bot}")}},
	},
	then: func(s *scene) {
		if plan := s.one(`SELECT done_when_json::text FROM owner_bot_jobs WHERE owner_user_id=$1 AND bot_id=$2`, s.person.ID, s.bot.id); !strings.Contains(plan, "nothing to paint with") {
			s.Errorf("the job's checklist is %s", plan)
		}
	},
}, {
	name:  "automations",
	bot:   true,
	pages: []string{"bots"},
	ready: func(s *scene) {
		s.ids["scout"] = s.newBot("Scout", nil).id
		s.brain.when("Check the tap", func(*turn) string { return "The tap is dry." })
	},
	uses: []use{
		{tool: "automations_save", args: args{"botId": "{scout}", "name": "Morning round", "cronExpr": "0 9 * * 1", "prompt": "Check the tap", "timezone": "UTC"}, keep: "flow", lands: []check{
			automated(args{"do": "get", "id": "{flow}"}, "Morning round", "Check the tap", "0 9 * * 1", "{scout}"), automated(overview, `"live":1`)}},
		{tool: "automations_list", args: args{"botId": "{scout}"}, lands: []check{says("{flow}", "Morning round")}},
		{tool: "automations_get", args: args{"automationId": "{flow}"}, lands: []check{says("0 9 * * 1", "Check the tap")}},
		{tool: "automations_run_now", args: args{"automationId": "{flow}"}, lands: []check{
			soon(owns("completed", `SELECT state FROM owner_bot_jobs WHERE owner_user_id=$1 AND bot_id=$2 ORDER BY created_at DESC LIMIT 1`, "{scout}")),
			soon(automated(args{"do": "runs", "workflow": "{flow}", "limit": 5}, `"done"`))}},
		{tool: "automations_history", args: args{"automationId": "{flow}"}, lands: []check{says(`"done"`)}},
		{tool: "automations_set_enabled", args: args{"automationId": "{flow}", "enabled": false}, lands: []check{automated(overview, `"paused":true`)}},
		{tool: "automations_set_enabled", args: args{"automationId": "{flow}", "enabled": true}, lands: []check{automated(overview, `"paused":false`)}},
		{tool: "automations_trash", args: args{"automationId": "{flow}"}, lands: []check{automated(overview, "not {flow}")}},
	},
}, {
	name:  "what the person has",
	bot:   true,
	pages: []string{"my_work", "work", "hub"},
	ready: func(s *scene) {
		s.ids["other"] = "sess_" + fresh("a")
		s.chatted(s.ids["other"], "the bike", "It is blue.")
		s.ids["shop"], s.ids["talk"] = fresh("sw"), fresh("sc")
		at := "/spaces/" + s.space + "/shared-workspaces"
		s.ask(s.mac, http.MethodPost, at, args{"id": s.ids["shop"], "name": "Shop", "repo_url": "git@git.example.com:shop.git", "base_branch": "main",
			"branch": "misty/shared/shop", "engine_id": "claude", "setup": []any{}}, nil)
		var about args
		s.ask(s.mac, http.MethodGet, at+"/"+s.ids["shop"], nil, &about)
		s.ask(s.mac, http.MethodPut, at+"/"+s.ids["shop"]+"/me", args{"device_id": s.mac.id, "project_ready": true, "setup_version": about["setup_version"], "agent_ready": true}, nil)
		s.ask(s.mac, http.MethodPost, at+"/"+s.ids["shop"]+"/chats", args{"id": s.ids["talk"], "title": "The shelves"}, nil)
		s.ask(s.phone, http.MethodPost, at+"/"+s.ids["shop"]+"/turns", args{"id": fresh("turn"), "chat_id": s.ids["talk"], "text": "Paint the shelves green", "engine_id": "claude"}, nil)
	},
	uses: []use{
		{tool: "computers_list", lands: []check{says("{mac}", `"platform":"macos"`)}},
		{tool: "workspaces_list", lands: []check{says("workspaces")}},
		{tool: "chats_list", lands: []check{says("{other}", "the bike")}},
		{tool: "chats_read", args: args{"sessionId": "{other}"}, lands: []check{says("It is blue.")}},
		{tool: "chats_shared_list", lands: []check{says("{shop}", "Shop")}},
		{tool: "chats_shared_list", args: args{"workspaceId": "{shop}"}, lands: []check{says("{talk}", "The shelves")}},
		{tool: "chats_shared_read", args: args{"workspaceId": "{shop}", "chatId": "{talk}"}, lands: []check{says("Paint the shelves green")}},
		{tool: "proposals_create", args: args{"kind": "trigger", "title": "Water the plants", "summary": "Every Monday", "payload": args{"cronExpr": "0 9 * * 1"}}, lands: []check{cards("Water the plants", `"pending"`)}},
		{tool: "secrets_request", args: args{"secretName": "SHOP_KEY", "reason": "To read the prices", "allowedDomains": []string{"shop.example.com"}}, lands: []check{cards("SHOP_KEY", "shop.example.com")}},
	},
}, {
	// What no agent may do, in a chat or as a Bot, also when its person opened every page to it.
	name:  "never",
	bot:   true,
	pages: []string{"social", "tasks", "library", "bots", "my_work"},
	ready: func(s *scene) {
		s.ids["team"] = s.seed("/spaces/"+s.space+"/teams", args{"name": "House", "key": "HOU"})
		s.ids["task"] = s.seed("/spaces/"+s.space+"/tasks", args{"title": "Sweep", "team_id": s.ids["team"]})
		s.ids["work"] = s.seed("/spaces/"+s.space+"/projects", args{"name": "Roof", "team_ids": []string{s.ids["team"]}})
		s.ids["taps"] = s.puts("taps.md", "text/markdown", "Brass")
		s.ids["scout"] = s.newBot("Scout", nil).id
		s.write(filepath.Join(s.chat.folder, "kept.txt"), "kept", 0o600)
	},
	uses: []use{
		{tool: "spaces_delete", no: "*", lands: []check{row("1", `SELECT count(*) FROM spaces WHERE id=$1 AND deletion_requested_at IS NULL`)}},
		{tool: "teams_task_delete", args: args{"taskId": "{task}"}, no: "*", lands: []check{row("1", `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND id=$2`, "{task}")}},
		{tool: "teams_delete", args: args{"teamId": "{team}"}, no: "*", lands: []check{row("1", `SELECT count(*) FROM space_teams WHERE space_id=$1 AND id=$2`, "{team}")}},
		{tool: "teams_project_delete", args: args{"projectId": "{work}"}, no: "*", lands: []check{row("1", `SELECT count(*) FROM space_projects WHERE space_id=$1 AND id=$2`, "{work}")}},
		{tool: "library_delete", args: args{"artifactId": "{taps}"}, no: "*", lands: []check{row("1", `SELECT count(*) FROM space_artifacts WHERE space_id=$1 AND id=$2 AND trashed_at IS NULL`, "{taps}")}},
		{tool: "bots_update_permissions", args: args{"botId": "{scout}"}, no: "*", lands: []check{owns("1", `SELECT card_version FROM owner_bots WHERE owner_user_id=$1 AND id=$2`, "{scout}")}},
		{tool: "files_delete", args: args{"path": "kept.txt"}, no: "*", lands: []check{func(s *scene, _ called) string {
			if _, err := os.Stat(filepath.Join(s.chat.folder, "kept.txt")); err != nil {
				return err.Error()
			}
			return ""
		}}},
		{tool: "browser_pay", no: "*"},
		{tool: "browser_submit_form", no: "*"},
		{tool: "terminals_open", args: args{"command": "touch opened.txt"}, no: "*", lands: []check{gone("opened.txt")}},
		{tool: "account_security_change", no: "*", lands: []check{owns("0", `SELECT count(*) FROM owner_bot_questions WHERE owner_user_id=$1`)}},
	},
}}
