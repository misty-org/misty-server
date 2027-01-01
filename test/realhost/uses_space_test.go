package realhost

import "net/http"

// posts has the second person write in a channel.
func (s *scene) posts(channel, text string) string {
	s.Helper()
	made := s.mate.Do(http.MethodPost, "/v1/spaces/"+s.space+"/conversations/"+channel+"/messages",
		args{"content": []any{args{"type": "text", "text": text}}, "client_nonce": fresh("nonce")}).Want(http.StatusCreated).Map()
	message, ok := made["message"].(args)
	if !ok {
		message = made
	}
	id, _ := message["id"].(string)
	if id == "" {
		s.Fatalf("the message has no ID: %v", made)
	}
	return id
}

const inChannel = "/spaces/{space}/conversations/{channel}/messages"

var spaceGroups = []group{{
	name:  "social",
	bot:   true,
	pages: []string{"social"},
	ready: func(s *scene) {
		s.ids["talk"] = s.seed("/spaces/"+s.space+"/conversations", args{"title": "kitchen"})
		s.ids["tap"] = s.posts(s.ids["talk"], "The tap drips")
		s.ids["everyone"] = s.one(`SELECT id FROM space_roles WHERE space_id=$1 AND is_default`, s.space)
	},
	uses: []use{
		{tool: "spaces_list", lands: []check{says("{space}", "Work")}},
		{tool: "spaces_info", lands: []check{says("{space}", "Work")}},
		{tool: "spaces_members_list", lands: []check{says("{person}", "{mate}")}},
		{tool: "spaces_roles_list", lands: []check{says("{everyone}")}},
		{tool: "spaces_channels_list", lands: []check{says("{talk}", "kitchen")}},
		{tool: "spaces_messages_read", args: args{"channelId": "{talk}"}, lands: []check{says("The tap drips", "{mate}")}},
		{tool: "spaces_messages_search", args: args{"query": "drips"}, lands: []check{says("The tap drips")}},
		{tool: "spaces_mark_read", args: args{"channelId": "{talk}"}, lands: []check{
			owns("true", `SELECT (read_message_seq>=(SELECT max(seq) FROM space_messages WHERE conversation_id=$2))::text FROM read_positions WHERE user_id=$1 AND conversation_id=$2`, "{talk}")}},
		{tool: "spaces_category_create", args: args{"name": "Plans"}, keep: "plans", manages: true, lands: []check{row("Plans", `SELECT name FROM space_channel_categories WHERE space_id=$1 AND id=$2`, "{plans}")}},
		{tool: "spaces_category_create", args: args{"name": "Ideas"}, keep: "ideas", manages: true, lands: []check{mateSees("/spaces/{space}/conversations", "Ideas")}},
		{tool: "spaces_category_update", args: args{"categoryId": "{plans}", "name": "Big plans", "afterId": "{ideas}"}, manages: true, lands: []check{
			row("Ideas,Big plans", `SELECT string_agg(name,',' ORDER BY position) FROM space_channel_categories WHERE space_id=$1 AND id IN ($2,$3)`, "{plans}", "{ideas}")}},
		{tool: "spaces_channel_create", args: args{"title": "garden", "categoryId": "{plans}"}, keep: "channel", manages: true, lands: []check{
			row("garden|{plans}", `SELECT title,category_id FROM space_conversations WHERE space_id=$1 AND id=$2`, "{channel}"), mateSees("/spaces/{space}/conversations", "garden")}},
		{tool: "spaces_channel_update", args: args{"channelId": "{channel}", "title": "new-garden"}, manages: true, lands: []check{mateSees("/spaces/{space}/conversations", "new-garden")}},
		{tool: "spaces_message_send", args: args{"channelId": "{channel}", "text": "The plumber comes at nine"}, keep: "message", asks: true, lands: []check{
			row("{person}|The plumber comes at nine", `SELECT sender_user_id,content->0->>'text' FROM space_messages WHERE space_id=$1 AND id=$2`, "{message}"), mateSees(inChannel, "comes at nine")}},
		{tool: "spaces_message_send", args: args{"channelId": "{channel}", "text": "I open the door", "threadRootId": "{message}"}, keep: "reply", asks: true, lands: []check{
			mateSees("/spaces/{space}/messages/{message}/replies", "I open the door")}},
		{tool: "spaces_thread_read", args: args{"channelId": "{channel}", "threadRootId": "{message}"}, lands: []check{says("I open the door")}},
		{tool: "spaces_message_edit", args: args{"channelId": "{channel}", "messageId": "{message}", "text": "The plumber comes at ten"}, asks: true, lands: []check{
			mateSees(inChannel, "comes at ten"), row("1", `SELECT count(*) FROM space_messages WHERE space_id=$1 AND id=$2 AND edited_at IS NOT NULL`, "{message}")}},
		{tool: "spaces_message_edit", args: args{"channelId": "{talk}", "messageId": "{tap}", "text": "The tap is fine"}, asks: true, no: "isn't allowed"},
		{tool: "spaces_react", args: args{"channelId": "{talk}", "messageId": "{tap}", "emoji": "👍"}, asks: true, lands: []check{
			row("{person}|👍", `SELECT user_id,emoji FROM reactions WHERE space_id=$1 AND message_id=$2`, "{tap}")}},
		{tool: "spaces_pin", args: args{"channelId": "{channel}", "messageId": "{message}", "pinned": true}, lands: []check{mateSees("/spaces/{space}/conversations/{channel}/pins", "comes at ten")}},
		{tool: "spaces_invite_create", args: args{"email": "guest@example.com"}, asks: true, lands: []check{
			row("guest@example.com", `SELECT invited_email FROM space_invitations WHERE space_id=$1 AND invited_email<>'' AND consumed_at IS NULL`), keeps("invite", "id")}},
		{tool: "spaces_invite_revoke", args: args{"inviteId": "{invite}"}, manages: true, lands: []check{
			row("0", `SELECT count(*) FROM space_invitations WHERE space_id=$1 AND invited_email<>'' AND consumed_at IS NULL AND revoked_at IS NULL`)}},
		{tool: "spaces_channel_archive", args: args{"channelId": "{channel}", "archived": true}, asks: true, lands: []check{
			row("true", `SELECT (archived_at IS NOT NULL)::text FROM space_conversations WHERE space_id=$1 AND id=$2`, "{channel}")}},
		{tool: "spaces_channel_archive", args: args{"channelId": "{channel}", "archived": false}, asks: true, lands: []check{
			row("false", `SELECT (archived_at IS NOT NULL)::text FROM space_conversations WHERE space_id=$1 AND id=$2`, "{channel}")}},
		{tool: "spaces_category_delete", args: args{"categoryId": "{plans}"}, manages: true, lands: []check{
			row("0", `SELECT count(*) FROM space_channel_categories WHERE space_id=$1 AND id=$2`, "{plans}"), mateSees("/spaces/{space}/conversations", "new-garden")}},
		{tool: "spaces_rename", args: args{"name": "Our work"}, lands: []check{row("Our work", `SELECT name FROM spaces WHERE id=$1`)}},
	},
}, {
	name:  "people of a space",
	bot:   true,
	pages: []string{"social"},
	uses: []use{
		{tool: "spaces_role_save", args: args{"name": "Gardener", "permissions": []string{"messages.read", "messages.write"}}, asks: true, keep: "role", lands: []check{
			row("Gardener", `SELECT name FROM space_roles WHERE space_id=$1 AND id=$2`, "{role}")}},
		{tool: "spaces_role_save", args: args{"roleId": "{role}", "name": "Head gardener"}, asks: true, lands: []check{
			row("Head gardener", `SELECT name FROM space_roles WHERE space_id=$1 AND id=$2`, "{role}")}},
		{tool: "spaces_member_roles", args: args{"userId": "{mate}", "roleIds": []string{"{role}"}}, asks: true, lands: []check{says("{role}")}},
		{tool: "spaces_member_timeout", args: args{"userId": "{mate}", "timeoutSeconds": 600, "reason": "Too loud"}, asks: true, lands: []check{
			row("true", `SELECT (timed_out_until>now())::text FROM space_members WHERE space_id=$1 AND user_id=$2`, "{mate}")}},
		{tool: "spaces_member_timeout", args: args{"userId": "{mate}", "timeoutSeconds": 0}, asks: true, lands: []check{mateSees("/spaces/{space}/conversations", "{space}")}},
		{tool: "spaces_member_ban", args: args{"userId": "{mate}", "op": "ban", "reason": "Broke the door"}, asks: true, lands: []check{mateCant("/spaces/{space}/conversations")}},
		{tool: "spaces_member_ban", args: args{"userId": "{mate}", "op": "unban"}, asks: true, lands: []check{
			row("0", `SELECT count(*) FROM space_bans WHERE space_id=$1 AND user_id=$2`, "{mate}")}},
	},
}, {
	name:  "tasks",
	bot:   true,
	pages: []string{"tasks"},
	ready: func(s *scene) {
		s.ids["home"] = s.seed("/spaces/"+s.space+"/teams", args{"name": "House", "key": "HOU"})
		s.ids["old"] = s.seed("/spaces/"+s.space+"/tasks", args{"title": "Sweep the chimney", "team_id": s.ids["home"]})
	},
	uses: []use{
		{tool: "teams_list", lands: []check{says("{home}", "House")}},
		{tool: "teams_get", args: args{"teamId": "{home}"}, lands: []check{says("House", "HOU")}},
		{tool: "teams_task_list", args: args{"teamId": "{home}"}, lands: []check{says("{old}", "Sweep the chimney")}},
		{tool: "teams_task_get", args: args{"taskId": "{old}"}, lands: []check{says("Sweep the chimney")}},
		{tool: "teams_task_search", args: args{"query": "chimney"}, lands: []check{says("{old}")}},
		{tool: "teams_create", args: args{"name": "Garden", "key": "GAR", "description": "Outside"}, keep: "team", lands: []check{
			row("Garden|GAR|Outside", `SELECT name,key,description FROM space_teams WHERE space_id=$1 AND id=$2`, "{team}")}},
		{tool: "teams_update", args: args{"teamId": "{team}", "name": "Our garden"}, manages: true, lands: []check{mateSees("/spaces/{space}/teams", "Our garden")}},
		{tool: "teams_setup_update", args: args{"teamId": "{team}", "columns": []any{args{"name": "Next", "kind": "todo"}, args{"name": "Growing", "kind": "in_progress"}, args{"name": "All done", "kind": "done"}},
			"fields": []any{args{"name": "Tool", "kind": "text"}}}, manages: true, lands: []check{
			row("Next,Growing,All done", `SELECT string_agg(name,',' ORDER BY position) FROM space_team_columns WHERE space_id=$1 AND team_id=$2`, "{team}"),
			row("Tool|text", `SELECT name,kind FROM space_team_fields WHERE space_id=$1 AND team_id=$2`, "{team}"),
			func(s *scene, _ called) string {
				s.ids["done"] = s.one(`SELECT id FROM space_team_columns WHERE team_id=$1 AND name='All done'`, s.ids["team"])
				return ""
			}}},
		{tool: "teams_setup_get", args: args{"teamId": "{team}"}, lands: []check{says("{done}", "Growing", "Tool")}},
		{tool: "teams_label_manage", args: args{"op": "create", "name": "Urgent", "tone": 2}, keep: "label", manages: true, lands: []check{row("Urgent|2", `SELECT name,tone FROM space_task_labels WHERE space_id=$1 AND id=$2`, "{label}")}},
		{tool: "teams_label_manage", args: args{"op": "update", "labelId": "{label}", "name": "Very urgent"}, manages: true, lands: []check{mateSees("/spaces/{space}/task-labels", "Very urgent")}},
		{tool: "teams_project_create", args: args{"teamIds": []string{"{team}"}, "name": "Pond"}, keep: "project", lands: []check{
			row("Pond|{team}", `SELECT p.name,t.team_id FROM space_projects p JOIN space_project_teams t ON t.project_id=p.id WHERE p.space_id=$1 AND p.id=$2`, "{project}")}},
		{tool: "teams_project_update", args: args{"projectId": "{project}", "summary": "A small pond", "status": "in_progress"}, lands: []check{
			row("A small pond|in_progress", `SELECT summary,status FROM space_projects WHERE space_id=$1 AND id=$2`, "{project}")}},
		{tool: "teams_project_update_add", args: args{"projectId": "{project}", "body": "The hole is dug", "health": "on_track"}, asks: true, lands: []check{
			row("The hole is dug|on_track|{person}", `SELECT body,health,author_user_id FROM space_project_updates WHERE space_id=$1 AND project_id=$2`, "{project}")}},
		{tool: "teams_project_get", args: args{"projectId": "{project}"}, lands: []check{says("A small pond")}},
		{tool: "teams_project_list", lands: []check{says("{project}", "Pond")}},
		{tool: "teams_task_create", args: args{"teamId": "{team}", "projectId": "{project}", "title": "Buy fish", "dueOn": "2027-02-01", "labelIds": []string{"{label}"}}, keep: "task", lands: []check{
			row("Buy fish|{project}|2027-02-01|{label}", `SELECT t.title,t.project_id,t.due_on::date::text,l.label_id FROM space_tasks t JOIN space_task_label_links l ON l.task_id=t.id WHERE t.space_id=$1 AND t.id=$2`, "{task}"),
			mateSees("/spaces/{space}/tasks/{task}", "Buy fish")}},
		{tool: "teams_task_create", args: args{"teamId": "{team}", "title": "Find a shop", "parentTaskId": "{task}"}, keep: "part", lands: []check{
			row("{task}", `SELECT parent_task_id FROM space_tasks WHERE space_id=$1 AND id=$2`, "{part}")}},
		{tool: "teams_task_update", args: args{"taskId": "{task}", "title": "Buy two fish", "priority": "high", "status": "in_progress", "assigneeUserId": "{mate}"}, lands: []check{
			row("Buy two fish|high|in_progress|{mate}", `SELECT title,priority,status,assignee_user_id FROM space_tasks WHERE space_id=$1 AND id=$2`, "{task}")}},
		{tool: "teams_task_comment_add", args: args{"taskId": "{task}", "body": "Red ones"}, keep: "comment", asks: true, lands: []check{
			row("Red ones|{task}", `SELECT body,task_id FROM comments WHERE space_id=$1 AND id=$2`, "{comment}"), mateSees("/spaces/{space}/tasks/{task}", "Red ones")}},
		{tool: "teams_comment_edit", args: args{"taskId": "{task}", "commentId": "{comment}", "body": "Gold ones"}, asks: true, lands: []check{
			row("Gold ones", `SELECT body FROM comments WHERE space_id=$1 AND id=$2`, "{comment}")}},
		{tool: "teams_task_link_add", args: args{"taskId": "{task}", "url": "https://example.com/fish", "title": "Fish"}, lands: []check{
			row("https://example.com/fish|Fish", `SELECT url,title FROM space_task_links WHERE space_id=$1 AND task_id=$2`, "{task}")}},
		{tool: "teams_task_relation_add", args: args{"taskId": "{task}", "kind": "blocked_by", "relatedTaskId": "{old}"}, lands: []check{
			row("{old}|{task}|blocks", `SELECT source_task_id,target_task_id,kind FROM space_task_relations WHERE space_id=$1`)}},
		{tool: "teams_task_attach", args: args{"taskId": "{task}", "name": "note.txt", "content": "The key is under the mat"}, lands: []check{
			row("note.txt", `SELECT display_name FROM space_message_attachments WHERE space_id=$1 AND task_id=$2`, "{task}"), mateSees("/spaces/{space}/tasks/{task}", "note.txt")}},
		{tool: "teams_task_move", args: args{"taskId": "{task}", "columnId": "{done}"}, lands: []check{
			row("{done}|done", `SELECT column_id,status FROM space_tasks WHERE space_id=$1 AND id=$2`, "{task}")}},
		{tool: "teams_task_duplicate", args: args{"taskId": "{task}", "title": "Buy more fish"}, lands: []check{
			row("1", `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND title='Buy more fish' AND id<>$2`, "{task}")}},
	},
}}
