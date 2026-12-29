package realhost

import (
	"encoding/base64"
	"strings"

	"github.com/google/uuid"
)

func socialChapter(c *chapter) {
	c.refused("spaces_members_list", c.in(map[string]any{}), "Read the permissions for Social")
	c.reads("social", "tasks", "library", "my_work", "bots", "calendar", "memory", "hub", "settings")
	c.has(c.does("spaces_list", nil), c.space)
	c.does("spaces_info", c.in(map[string]any{}))
	c.has(c.does("spaces_members_list", c.in(map[string]any{})), c.person.ID)
	c.does("spaces_roles_list", c.in(map[string]any{}))
	first := c.does("spaces_category_create", c.in(map[string]any{"name": "Plans"})).id()
	second := c.does("spaces_category_create", c.in(map[string]any{"name": "Ideas"})).id()
	c.does("spaces_category_update", c.in(map[string]any{"categoryId": first, "name": "Big plans", "afterId": second}))
	c.saved("Big plans", `SELECT name FROM space_channel_categories WHERE id=$1`, first)
	channel := c.does("spaces_channel_create", c.in(map[string]any{"title": "kitchen", "categoryId": first})).id()
	c.does("spaces_channel_update", c.in(map[string]any{"channelId": channel, "title": "new-kitchen"}))
	c.has(c.does("spaces_channels_list", c.in(map[string]any{})), "new-kitchen", "Big plans")
	in := func(args map[string]any) map[string]any {
		args["channelId"] = channel
		return c.in(args)
	}
	root := c.does("spaces_message_send", in(map[string]any{"text": "The plumber comes at nine"})).id()
	c.does("spaces_message_send", in(map[string]any{"text": "I will open the door", "threadRootId": root}))
	c.has(c.does("spaces_thread_read", in(map[string]any{"threadRootId": root})), "open the door")
	c.does("spaces_message_edit", in(map[string]any{"messageId": root, "text": "The plumber comes at ten"}))
	c.does("spaces_react", in(map[string]any{"messageId": root, "emoji": "👍"}))
	c.does("spaces_pin", in(map[string]any{"messageId": root, "pinned": true}))
	c.has(c.does("spaces_messages_read", in(map[string]any{})), "comes at ten")
	c.has(c.does("spaces_messages_search", c.in(map[string]any{"query": "plumber"})), "comes at ten")
	c.does("spaces_mark_read", in(map[string]any{}))
	c.does("spaces_invite_create", c.in(map[string]any{"email": "guest@example.com"}))
	c.saved("1", `SELECT count(*) FROM space_invitations WHERE space_id=$1`, c.space)
}

func tasksChapter(c *chapter) {
	c.reads("tasks")
	team := c.does("teams_create", c.in(map[string]any{"name": "Home", "key": "HOM", "description": "The house"})).id()
	c.does("teams_update", c.in(map[string]any{"teamId": team, "name": "Our home"}))
	c.has(c.does("teams_list", c.in(map[string]any{})), "Our home")
	c.has(c.does("teams_get", c.in(map[string]any{"teamId": team})), "Our home")
	setup := c.does("teams_setup_get", c.in(map[string]any{"teamId": team}))
	columns, _ := setup.at("setup", "columns").([]any)
	if len(columns) < 2 {
		c.stop("a new team has no columns: %s", setup.Text)
	}
	columns[len(columns)-1].(map[string]any)["name"] = "All done"
	c.does("teams_setup_update", c.in(map[string]any{"teamId": team, "columns": columns}))
	done := c.one(`SELECT id FROM space_team_columns WHERE team_id=$1 AND name='All done'`, team)
	c.has(c.does("teams_setup_get", c.in(map[string]any{"teamId": team})), done)
	label := c.does("teams_label_manage", c.in(map[string]any{"op": "create", "name": "Urgent", "tone": 2})).id()
	c.does("teams_label_manage", c.in(map[string]any{"op": "update", "labelId": label, "name": "Very urgent"}))
	project := c.does("teams_project_create", c.in(map[string]any{"teamIds": []string{team}, "name": "Kitchen"})).id()
	c.does("teams_project_update", c.in(map[string]any{"projectId": project, "summary": "A new kitchen", "status": "in_progress"}))
	c.does("teams_project_update_add", c.in(map[string]any{"projectId": project, "body": "The sink is in", "health": "on_track"}))
	c.has(c.does("teams_project_get", c.in(map[string]any{"projectId": project})), "A new kitchen")
	c.has(c.does("teams_project_list", c.in(map[string]any{})), "Kitchen")
	task := c.does("teams_task_create", c.in(map[string]any{"teamId": team, "projectId": project, "title": "Call the plumber", "dueOn": "2027-02-01"})).id()
	other := c.does("teams_task_create", c.in(map[string]any{"teamId": team, "title": "Buy a tap", "parentTaskId": task})).id()
	of := func(args map[string]any) map[string]any {
		args["taskId"] = task
		return c.in(args)
	}
	c.does("teams_task_update", of(map[string]any{"title": "Call the plumber today", "priority": "high", "status": "in_progress"}))
	comment := c.does("teams_task_comment_add", of(map[string]any{"body": "Called twice"})).id()
	c.does("teams_comment_edit", of(map[string]any{"commentId": comment, "body": "Called three times"}))
	c.saved("Called three times", `SELECT body FROM space_task_comments WHERE id=$1`, comment)
	c.does("teams_task_link_add", of(map[string]any{"url": "https://example.com/plumber", "title": "Plumber"}))
	c.does("teams_task_relation_add", of(map[string]any{"kind": "related", "relatedTaskId": other}))
	c.does("teams_task_attach", of(map[string]any{"name": "note.txt", "content": "The key is under the mat"}))
	c.does("teams_task_move", of(map[string]any{"columnId": done}))
	c.does("teams_task_duplicate", of(map[string]any{}))
	c.has(c.does("teams_task_get", of(map[string]any{})), "Call the plumber today", "Called three times", "note.txt")
	c.has(c.does("teams_task_list", c.in(map[string]any{"teamId": team})), "Buy a tap")
	c.has(c.does("teams_task_search", c.in(map[string]any{"query": "plumber"})), "Call the plumber today")
}

func libraryChapter(c *chapter) {
	c.reads("library")
	of := func(id string, args map[string]any) map[string]any {
		args["artifactId"] = id
		return c.in(args)
	}
	notebook := c.does("notebook_create", c.in(map[string]any{"title": "House", "kind": "notebook"})).id()
	page := c.does("notebook_create", c.in(map[string]any{"title": "Paint", "markdown": "# Paint\n\nBlue for the hall."})).id()
	c.does("notebook_write", of(page, map[string]any{"markdown": "Green for the door."}))
	c.does("notebook_write", of(page, map[string]any{"find": "Blue", "markdown": "White"}))
	c.has(c.does("notebook_read", of(page, map[string]any{})), "White for the hall.", "Green for the door.")
	c.does("notebook_move", of(page, map[string]any{"notebookId": notebook}))
	file := c.does("library_save", c.in(map[string]any{"name": "list.md", "content": "- paint\n", "mime": "text/markdown"})).id()
	c.does("library_save", of(file, map[string]any{"name": "list.md", "content": "- paint\n- brushes\n", "baseVersion": 1}))
	c.has(c.does("library_read", of(file, map[string]any{})), "brushes")
	c.has(c.does("library_versions_list", of(file, map[string]any{})), "2")
	c.does("library_version_restore", of(file, map[string]any{"version": 1}))
	if text := c.does("library_read", of(file, map[string]any{})).Text; strings.Contains(text, "brushes") {
		c.Errorf("the first version isn't back: %s", text)
	}
	c.does("library_rename", of(file, map[string]any{"name": "shopping.md"}))
	c.has(c.does("library_get", of(file, map[string]any{})), "shopping.md")
	c.has(c.does("library_list", c.in(map[string]any{})), "shopping.md", "Paint")
	raw := base64.StdEncoding.EncodeToString([]byte("exact\x00bytes"))
	c.does("library_save", c.in(map[string]any{"name": "raw.bin", "contentBase64": raw}))
}

func officeChapter(c *chapter) {
	c.reads("library")
	of := func(id string, args map[string]any) map[string]any {
		args["artifactId"] = id
		return c.in(args)
	}
	doc := c.does("library_save", c.in(map[string]any{"name": "offer.docx", "content": "# Offer\n\nThe tap costs 40 euros."})).id()
	c.has(c.does("docs_read", of(doc, map[string]any{})), "The tap costs 40 euros.")
	c.does("docs_edit", of(doc, map[string]any{"ops": []any{
		map[string]any{"op": "replace", "find": "40 euros", "replace": "45 euros"},
		map[string]any{"op": "insert", "text": "It comes on Monday."},
	}}))
	c.has(c.does("docs_read", of(doc, map[string]any{})), "45 euros", "It comes on Monday.")
	c.has(c.does("docs_find", of(doc, map[string]any{"query": "Monday"})), "Monday")
	c.does("docs_render", of(doc, map[string]any{}))
	for _, format := range []string{"md", "txt", "html"} {
		c.has(c.does("docs_export", of(doc, map[string]any{"format": format})), "45 euros")
	}
	c.does("docs_export", of(doc, map[string]any{"format": "odt", "saveName": "offer.odt"}))
	c.does("docs_export", of(doc, map[string]any{"format": "pdf", "saveName": "offer.pdf"}))
	c.saved("application/pdf", `SELECT mime FROM space_artifacts WHERE space_id=$1 AND name='offer.pdf'`, c.space)
	// A private file in a notebook that everyone sees: what is made of it stays private, so it goes beside the notebook.
	shelf := c.seed("/spaces/"+c.space+"/artifacts", map[string]any{"id": "art_" + uuid.NewString(), "name": "Shelf.notebook", "mime": "application/json", "upload_id": c.landedIn(c.space, []byte("{}")), "notebook": true, "shared": true})
	c.does("notebook_move", of(doc, map[string]any{"notebookId": shelf}))
	c.does("docs_export", of(doc, map[string]any{"saveName": "Offer v1.2"}))
	c.saved("Offer v1.2.md|false|", `SELECT name||'|'||shared::text||'|'||COALESCE(notebook_id,'') FROM space_artifacts WHERE space_id=$1 AND name LIKE 'Offer v1.2%'`, c.space)
	sheet := c.does("library_save", c.in(map[string]any{"name": "costs.xlsx", "content": "Item,Euros\nTap,45\nPaint,30\n"})).id()
	c.does("sheets_edit", of(sheet, map[string]any{"ops": []any{
		map[string]any{"op": "set_cells", "cells": map[string]any{"A4": "Total", "B4": "=SUM(B2:B3)"}},
	}}))
	c.has(c.does("sheets_read", of(sheet, map[string]any{})), "Tap", "75")
	slides := c.does("library_save", c.in(map[string]any{"name": "plan.pptx", "content": "# The kitchen\n\nA new tap"})).id()
	c.does("slides_edit", of(slides, map[string]any{"ops": []any{map[string]any{"op": "slide_add", "title": "Costs"}}}))
	c.has(c.does("slides_read", of(slides, map[string]any{})), "The kitchen", "Costs")
	c.does("slides_render", of(slides, map[string]any{}))
}

func ownPagesChapter(c *chapter) {
	c.reads("bots", "calendar", "memory", "library")
	page := c.does("pages_create", map[string]any{"title": "Taps", "body": "Brass lasts longer.",
		"sources": []any{map[string]any{"title": "Tap shop", "url": "https://example.com/taps"}}, "notChecked": []string{"The price"}}).id()
	c.does("pages_update", map[string]any{"pageId": page, "revision": 1, "body": "Brass lasts longest."})
	c.has(c.does("pages_get", map[string]any{"pageId": page}), "Brass lasts longest.", "The price")
	c.has(c.does("pages_list", map[string]any{}), "Taps")
	c.does("pages_add_to_library", c.in(map[string]any{"pageId": page}))
	c.does("pages_trash", map[string]any{"pageId": page})
	c.does("pages_restore", map[string]any{"pageId": page})
	day := map[string]any{"from": "2027-01-04T00:00:00Z", "to": "2027-01-05T00:00:00Z"}
	c.does("calendar_availability", day)
	made := c.does("calendar_change", map[string]any{"note": "Focus", "items": []any{map[string]any{"op": "create", "kind": "event",
		"title": "Fix the sink", "start_at": "2027-01-04T10:00:00Z", "end_at": "2027-01-04T11:00:00Z"}}})
	change := ""
	if results, _ := made.at("results").([]any); len(results) == 1 {
		change, _ = results[0].(map[string]any)["change_id"].(string)
	}
	if change == "" {
		c.stop("the change has no ID: %s", made.Text)
	}
	c.has(c.does("calendar_read", day), "Fix the sink")
	c.does("calendar_undo", map[string]any{"changeId": change})
	if text := c.does("calendar_read", day).Text; strings.Contains(text, "Fix the sink") {
		c.Errorf("the calendar still has what was undone: %s", text)
	}
	memory := c.does("memory_remember", map[string]any{"text": "The plumber is called Ana.", "subjects": []string{"Ana"}}).id()
	c.has(c.does("memory_recall", map[string]any{"query": "plumber"}), "Ana")
	c.has(c.does("memory_open", map[string]any{"id": memory}), "Ana")
	c.does("memory_forget", map[string]any{"id": memory})
	if text := c.does("memory_recall", map[string]any{"query": "plumber"}).Text; strings.Contains(text, "is called Ana") {
		c.Errorf("the memory still has what was forgotten: %s", text)
	}
}
