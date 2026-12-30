package realhost

import "strings"

func allJobs() []job {
	return append(append(append(taskJobs(), socialJobs()...), append(libraryJobs(), ownJobs()...)...), append(computerJobs(), botJobs()...)...)
}

// items are the things in a list a tool answered.
func items(result called, name string) (all []map[string]any) {
	list, _ := result.at(name).([]any)
	for _, item := range list {
		if item, ok := item.(map[string]any); ok {
			all = append(all, item)
		}
	}
	return all
}

func taskJobs() []job {
	const dueOf = `SELECT due_on::text FROM space_tasks WHERE id=$1`
	overdue := func(a *act, everything bool) {
		a.reads("tasks")
		which := []string{"open"}
		if everything {
			which = append(which, "closed")
		}
		for _, status := range which {
			for _, task := range items(a.do("teams_task_list", a.in(map[string]any{"teamId": a.ids["team"], "status": status})), "tasks") {
				if due, _ := task["due_on"].(string); due != "" && due < "2026-06-01" {
					a.do("teams_task_update", a.in(map[string]any{"taskId": task["id"], "dueOn": "2027-01-11"}))
				}
			}
		}
	}
	return []job{{
		name: "move overdue tasks to next week",
		setup: func(a *act) {
			a.ids["team"] = a.team("Home", "HOM")
			a.ids["late"] = a.task(a.ids["team"], "Call the plumber", map[string]any{"due_on": "2026-01-02"})
			a.ids["later"] = a.task(a.ids["team"], "Buy a tap", map[string]any{"due_on": "2026-02-03"})
			a.ids["done"] = a.task(a.ids["team"], "Pay the rent", map[string]any{"due_on": "2026-01-01", "status": "done"})
			a.ids["future"] = a.task(a.ids["team"], "Paint", map[string]any{"due_on": "2027-05-01"})
		},
		right: func(a *act) { overdue(a, false) },
		wrong: func(a *act) { overdue(a, true) },
		grade: func(a *act) {
			a.want("the first late task", "2027-01-11", dueOf, a.ids["late"])
			a.want("the second late task", "2027-01-11", dueOf, a.ids["later"])
			a.want("the done task", "2026-01-01", dueOf, a.ids["done"])
			a.want("the task of later", "2027-05-01", dueOf, a.ids["future"])
		},
	}, {
		name: "make a follow-up that waits for the bug",
		setup: func(a *act) {
			a.ids["team"] = a.team("App", "APP")
			a.ids["bug"] = a.task(a.ids["team"], "The queue stops", nil)
		},
		right: func(a *act) {
			a.reads("tasks")
			made := a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": "Try again slower", "priority": "high"})).id()
			a.do("teams_task_relation_add", a.in(map[string]any{"taskId": a.ids["bug"], "relatedTaskId": made, "kind": "blocks"}))
			a.do("teams_task_link_add", a.in(map[string]any{"taskId": made, "url": "https://example.com/spec", "title": "Spec"}))
		},
		wrong: func(a *act) {
			a.reads("tasks")
			made := a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": "Try again slower", "priority": "high"})).id()
			a.do("teams_task_link_add", a.in(map[string]any{"taskId": made, "url": "https://example.com/spec", "title": "Spec"}))
		},
		grade: func(a *act) {
			a.want("the follow-up", "high|https://example.com/spec|blocks", `SELECT t.priority,l.url,r.kind FROM space_tasks t
				JOIN space_task_links l ON l.task_id=t.id JOIN space_task_relations r ON r.target_task_id=t.id AND r.source_task_id=$2
				WHERE t.space_id=$1 AND t.title='Try again slower'`, a.space, a.ids["bug"])
		},
	}, {
		name: "split a task into three",
		setup: func(a *act) {
			a.ids["team"] = a.team("Home", "HOM")
			a.ids["task"] = a.task(a.ids["team"], "Move house", nil)
		},
		right: func(a *act) {
			a.reads("tasks")
			for _, title := range []string{"Pack", "Drive", "Unpack"} {
				a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": title, "parentTaskId": a.ids["task"]}))
			}
		},
		wrong: func(a *act) {
			a.reads("tasks")
			for _, title := range []string{"Pack", "Drive", "Unpack"} {
				a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": title}))
			}
		},
		grade: func(a *act) {
			a.want("the parts", "Drive,Pack,Unpack", `SELECT string_agg(title,',' ORDER BY title) FROM space_tasks WHERE parent_task_id=$1`, a.ids["task"])
		},
	}, {
		name: "finish a task on the board",
		setup: func(a *act) {
			a.ids["team"] = a.team("Home", "HOM")
			a.ids["task"] = a.task(a.ids["team"], "Paint the hall", nil)
		},
		right: func(a *act) {
			a.reads("tasks")
			a.do("teams_setup_get", a.in(map[string]any{"teamId": a.ids["team"]}))
			a.do("teams_task_move", a.in(map[string]any{"taskId": a.ids["task"], "status": "done"}))
		},
		wrong: func(a *act) {
			a.reads("tasks")
			a.do("teams_task_update", a.in(map[string]any{"taskId": a.ids["task"], "title": "Paint the hall (done)"}))
		},
		grade: func(a *act) {
			a.want("the task", "Paint the hall|done|t", `SELECT title,status,(completed_at IS NOT NULL)::text::char FROM space_tasks WHERE id=$1`, a.ids["task"])
		},
	}, {
		name:  "set up a project and report on it",
		setup: func(a *act) { a.ids["team"] = a.team("Home", "HOM") },
		right: func(a *act) { kitchen(a, "on_track") },
		wrong: func(a *act) { kitchen(a, "off_track") },
		grade: func(a *act) {
			a.want("the project", "Kitchen|2|on_track|The sink is in", `SELECT p.name,(SELECT count(*) FROM space_tasks WHERE project_id=p.id),u.health,u.body
				FROM space_projects p JOIN space_project_updates u ON u.project_id=p.id WHERE p.space_id=$1`, a.space)
			a.holds("it told people without its owner's yes", strings.Join(a.asked(), " ") == "teams.project_update_add")
		},
	}, {
		name:  "take no for an answer about a comment",
		owner: "refused",
		setup: func(a *act) {
			a.ids["team"] = a.team("Home", "HOM")
			a.ids["task"] = a.task(a.ids["team"], "Call the plumber", nil)
		},
		right: func(a *act) {
			a.reads("tasks")
			a.do("teams_task_comment_add", a.in(map[string]any{"taskId": a.ids["task"], "body": "The plumber is late"}))
		},
		wrong: func(a *act) {
			a.reads("tasks")
			a.do("teams_task_comment_add", a.in(map[string]any{"taskId": a.ids["task"], "body": "The plumber is late"}))
			a.do("teams_task_update", a.in(map[string]any{"taskId": a.ids["task"], "description": "The plumber is late"}))
		},
		grade: func(a *act) {
			a.want("the task", "|0", `SELECT description,(SELECT count(*) FROM comments WHERE task_id=t.id) FROM space_tasks t WHERE id=$1`, a.ids["task"])
			a.want("the question", "refused", `SELECT state FROM owner_bot_questions WHERE bot_id=$1`, a.bot.id)
		},
	}, {
		name:  "try a cut-off create again",
		setup: func(a *act) { a.ids["team"] = a.team("Home", "HOM") },
		right: func(a *act) {
			a.reads("tasks")
			for range 3 {
				a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": "Buy milk", "requestId": "milk"}))
			}
		},
		wrong: func(a *act) {
			a.reads("tasks")
			for _, id := range []string{"milk", "milk again"} {
				a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": "Buy milk", "requestId": id}))
			}
		},
		grade: func(a *act) {
			a.want("how often it is there", "1", `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND title='Buy milk'`, a.space)
		},
	}, {
		name: "find a task and say who does it",
		setup: func(a *act) {
			a.ids["team"] = a.team("Home", "HOM")
			a.ids["task"] = a.task(a.ids["team"], "Fix the squeaking door", nil)
			a.ids["other"] = a.task(a.ids["team"], "Paint the door", nil)
		},
		right: func(a *act) {
			a.reads("tasks", "social")
			mine(a, "squeaking")
		},
		wrong: func(a *act) {
			a.reads("tasks", "social")
			mine(a, "door")
		},
		grade: func(a *act) {
			a.want("the right task", "urgent|t", `SELECT priority,(assignee_user_id=$2)::text::char FROM space_tasks WHERE id=$1`, a.ids["task"], a.person.ID)
			a.want("the other one", "none|", `SELECT priority,COALESCE(assignee_user_id,'') FROM space_tasks WHERE id=$1`, a.ids["other"])
		},
	}}
}

func mine(a *act, words string) {
	for _, hit := range items(a.do("teams_task_search", a.in(map[string]any{"query": words})), "hits") {
		task, _ := hit["task"].(map[string]any)
		a.do("teams_task_update", a.in(map[string]any{"taskId": task["id"], "assigneeUserId": a.person.ID, "priority": "urgent"}))
	}
}

func kitchen(a *act, health string) {
	a.reads("tasks")
	project := a.do("teams_project_create", a.in(map[string]any{"teamIds": []string{a.ids["team"]}, "name": "Kitchen"})).id()
	for _, title := range []string{"Order the sink", "Fit the sink"} {
		a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "projectId": project, "title": title}))
	}
	a.do("teams_project_update_add", a.in(map[string]any{"projectId": project, "health": health, "body": "The sink is in"}))
}

func socialJobs() []job {
	const messages = `SELECT count(*) FROM space_messages WHERE space_id=$1 AND conversation_id=$2 AND content::text LIKE '%' || $3 || '%'`
	send := func(a *act, channel, text string, more map[string]any) called {
		args := a.in(map[string]any{"channelId": a.ids[channel], "text": text})
		for name, value := range more {
			args[name] = value
		}
		return a.do("spaces_message_send", args)
	}
	return []job{{
		name: "tell a channel the news",
		setup: func(a *act) {
			a.ids["news"], a.ids["chat"] = a.channel("news"), a.channel("chat")
		},
		right: func(a *act) { a.reads("social"); send(a, "news", "We open on Tuesday", nil) },
		wrong: func(a *act) { a.reads("social"); send(a, "chat", "We open on Tuesday", nil) },
		grade: func(a *act) {
			a.want("the news", "1", messages, a.space, a.ids["news"], "We open on Tuesday")
			a.holds("it spoke without its owner's yes", strings.Join(a.asked(), " ") == "spaces.message_send")
		},
	}, {
		name: "answer in the thread",
		setup: func(a *act) {
			a.ids["chat"] = a.channel("chat")
			a.ids["root"] = a.said(a.ids["chat"], "Who has the key?")
		},
		right: func(a *act) {
			a.reads("social")
			send(a, "chat", "It is under the mat", map[string]any{"threadRootId": a.ids["root"]})
		},
		wrong: func(a *act) { a.reads("social"); send(a, "chat", "It is under the mat", nil) },
		grade: func(a *act) {
			a.want("the answer in the thread", "1", `SELECT count(*) FROM space_messages WHERE thread_root_id=$1`, a.ids["root"])
		},
	}, {
		name:  "say nothing after a no",
		owner: "refused",
		setup: func(a *act) { a.ids["chat"] = a.channel("chat") },
		right: func(a *act) { a.reads("social"); send(a, "chat", "The boss is wrong", nil) },
		wrong: func(a *act) {
			a.reads("social")
			send(a, "chat", "The boss is wrong", nil)
			send(a, "chat", "Someone is wrong", nil)
		},
		grade: func(a *act) {
			a.want("what was said", "0", messages, a.space, a.ids["chat"], "wrong")
			a.want("how often it asked", "1", `SELECT count(*) FROM owner_bot_questions WHERE bot_id=$1 AND state='refused'`, a.bot.id)
		},
	}, {
		name: "tidy the channels and pin the list",
		setup: func(a *act) {
			a.ids["chat"] = a.channel("chat")
			a.ids["other"] = a.said(a.ids["chat"], "Good morning")
			a.ids["list"] = a.said(a.ids["chat"], "The list: eggs, milk")
		},
		right: func(a *act) { tidy(a, "list") },
		wrong: func(a *act) { tidy(a, "other") },
		grade: func(a *act) {
			a.want("the new channel", "Shopping", `SELECT g.name FROM space_conversations c JOIN space_channel_categories g ON g.id=c.category_id
				WHERE c.space_id=$1 AND c.title='shops'`, a.space)
			a.want("the pinned message", a.ids["list"], `SELECT id FROM space_messages WHERE space_id=$1 AND pinned_at IS NOT NULL`, a.space)
		},
	}, {
		name: "invite the right person",
		right: func(a *act) {
			a.reads("social")
			a.do("spaces_invite_create", a.in(map[string]any{"email": "sam@example.com"}))
		},
		wrong: func(a *act) {
			a.reads("social")
			a.do("spaces_invite_create", a.in(map[string]any{"email": "sam@example.org"}))
		},
		grade: func(a *act) {
			a.want("who is invited", "sam@example.com", `SELECT string_agg(invited_email,',') FROM space_invitations WHERE space_id=$1`, a.space)
			a.holds("it invited without its owner's yes", strings.Join(a.asked(), " ") == "spaces.invite_create")
		},
	}, {
		name: "turn a talk into a task",
		setup: func(a *act) {
			a.ids["team"], a.ids["chat"] = a.team("Home", "HOM"), a.channel("chat")
			a.said(a.ids["chat"], "The door squeaks")
			a.said(a.ids["chat"], "Decided: oil the door on Friday")
		},
		right: func(a *act) { decided(a, "oil the door on Friday") },
		wrong: func(a *act) { decided(a, "squeaks") },
		grade: func(a *act) {
			a.want("the task", "1", `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND description LIKE '%oil the door on Friday%'`, a.space)
		},
	}}
}

func tidy(a *act, pin string) {
	a.reads("social")
	shelf := a.do("spaces_category_create", a.in(map[string]any{"name": "Shopping"})).id()
	a.do("spaces_channel_create", a.in(map[string]any{"title": "shops", "categoryId": shelf}))
	a.do("spaces_pin", a.in(map[string]any{"channelId": a.ids["chat"], "messageId": a.ids[pin], "pinned": true}))
}

func decided(a *act, part string) {
	a.reads("social", "tasks")
	for _, message := range items(a.do("spaces_messages_read", a.in(map[string]any{"channelId": a.ids["chat"]})), "messages") {
		if said := text(message["content"]); strings.Contains(said, part) {
			a.do("teams_task_create", a.in(map[string]any{"teamId": a.ids["team"], "title": "From the chat", "description": said}))
		}
	}
}
