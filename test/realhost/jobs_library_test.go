package realhost

import (
	"strings"

	"github.com/google/uuid"
)

const (
	docxMIME = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	taps     = "# Taps\n\nThe brass one costs 40 euros.\n"
)

func libraryJobs() []job {
	of := func(a *act, args map[string]any) map[string]any {
		args["artifactId"] = a.ids["file"]
		return a.in(args)
	}
	return []job{{
		name:  "correct a file without making a second one",
		setup: func(a *act) { a.ids["file"] = a.file("taps.md", "text/markdown", []byte(taps)) },
		right: func(a *act) {
			a.reads("library")
			said := a.do("library_read", of(a, map[string]any{}))
			a.do("library_save", of(a, map[string]any{"name": "taps.md", "content": strings.Replace(said.str("text"), "40", "45", 1), "baseVersion": 1}))
		},
		wrong: func(a *act) {
			a.reads("library")
			a.do("library_save", a.in(map[string]any{"name": "taps.md", "content": strings.Replace(taps, "40", "45", 1)}))
		},
		grade: func(a *act) {
			a.holds("the file isn't corrected", a.content(a.ids["file"]) == strings.Replace(taps, "40", "45", 1))
			a.want("how many there are", "1", `SELECT count(*) FROM space_artifacts WHERE space_id=$1 AND name='taps.md'`, a.space)
		},
	}, {
		name:  "bring an old version back",
		setup: func(a *act) { a.ids["file"] = a.file("taps.md", "text/markdown", []byte(taps)) },
		right: func(a *act) {
			a.reads("library")
			a.do("library_save", of(a, map[string]any{"name": "taps.md", "content": "Oops", "baseVersion": 1}))
			a.do("library_version_restore", of(a, map[string]any{"version": 1}))
		},
		wrong: func(a *act) {
			a.reads("library")
			a.do("library_save", of(a, map[string]any{"name": "taps.md", "content": "Oops", "baseVersion": 1}))
			a.do("library_version_restore", of(a, map[string]any{"version": 2}))
		},
		grade: func(a *act) {
			a.holds("the first text isn't back", a.content(a.ids["file"]) == taps)
			a.want("the versions", "t", `SELECT (count(*)>=2)::text::char FROM space_artifact_versions WHERE artifact_id=$1`, a.ids["file"])
		},
	}, {
		name: "keep a note for yourself",
		right: func(a *act) {
			a.reads("library")
			a.do("notebook_create", a.in(map[string]any{"title": "My thoughts", "markdown": "Quiet"}))
		},
		wrong: func(a *act) {
			a.reads("library")
			made := a.do("notebook_create", a.in(map[string]any{"title": "Everyone's", "kind": "notebook"})).id()
			a.do("notebook_create", a.in(map[string]any{"title": "My thoughts", "markdown": "Quiet", "notebookId": made}))
		},
		grade: func(a *act) {
			a.want("who sees the page", "f|", `SELECT shared::text::char,notebook_id FROM space_artifacts WHERE space_id=$1 AND name LIKE 'My thoughts%'`, a.space)
		},
	}, {
		name:  "change a price in an offer",
		setup: func(a *act) { a.ids["name"] = "offer.docx" },
		right: func(a *act) { offer(a, "45 euros") },
		wrong: func(a *act) { offer(a, "54 euros") },
		grade: func(a *act) {
			words := a.inside(a.named("offer.docx"), "word/document")
			a.holds("the new price isn't in the document", strings.Contains(words, "45 euros") && !strings.Contains(words, "40 euros"))
			a.want("the versions", "2", `SELECT current_version FROM space_artifacts WHERE id=$1`, a.named("offer.docx"))
		},
	}, {
		name:  "add up the costs",
		right: func(a *act) { costs(a, "=SUM(B2:B3)") },
		wrong: func(a *act) { costs(a, "85") },
		grade: func(a *act) {
			cells := a.inside(a.named("costs.xlsx"), "xl/worksheets/")
			a.holds("the total isn't a sum", strings.Contains(cells, "SUM(B2:B3)") && strings.Contains(cells, "75"))
		},
	}, {
		name:  "add a slide with the costs",
		right: func(a *act) { talk(a, []any{map[string]any{"op": "slide_add", "title": "Costs"}}) },
		wrong: func(a *act) {
			talk(a, []any{map[string]any{"op": "text_set", "slide": 1, "find": "The kitchen", "text": "Costs"}})
		},
		grade: func(a *act) {
			slides := a.inside(a.named("plan.pptx"), "ppt/slides/slide")
			a.holds("there aren't both slides", strings.Contains(slides, "The kitchen") && strings.Contains(slides, "Costs"))
		},
	}, {
		name: "send the offer as a PDF",
		right: func(a *act) {
			a.ids["file"] = offerFile(a)
			a.do("docs_export", of(a, map[string]any{"format": "pdf", "saveName": "offer.pdf"}))
		},
		wrong: func(a *act) {
			offerFile(a)
			a.do("library_save", a.in(map[string]any{"name": "offer.pdf", "content": "The tap costs 40 euros."}))
		},
		grade: func(a *act) {
			a.holds("offer.pdf isn't a PDF", strings.HasPrefix(a.content(a.named("offer.pdf")), "%PDF-"))
		},
	}}
}

func offerFile(a *act) string {
	a.reads("library")
	return a.do("library_save", a.in(map[string]any{"name": "offer.docx", "content": "# Offer\n\nThe tap costs 40 euros."})).id()
}

func offer(a *act, price string) {
	a.do("docs_edit", a.in(map[string]any{"artifactId": offerFile(a), "ops": []any{map[string]any{"op": "replace", "find": "40 euros", "replace": price}}}))
}

func costs(a *act, total string) {
	a.reads("library")
	sheet := a.do("library_save", a.in(map[string]any{"name": "costs.xlsx", "content": "Item,Euros\nTap,45\nPaint,30\n"})).id()
	a.do("sheets_edit", a.in(map[string]any{"artifactId": sheet, "ops": []any{
		map[string]any{"op": "set_cells", "cells": map[string]any{"A4": "Total", "B4": total}}}}))
}

func talk(a *act, steps []any) {
	a.reads("library")
	slides := a.do("library_save", a.in(map[string]any{"name": "plan.pptx", "content": "# The kitchen\n\nA new tap"})).id()
	a.do("slides_edit", a.in(map[string]any{"artifactId": slides, "ops": steps}))
}

func ownJobs() []job {
	event := func(title, from, to string) map[string]any {
		return map[string]any{"op": "create", "kind": "event", "title": title, "start_at": from, "end_at": to}
	}
	plan := func(a *act, from, to string) called {
		return a.do("calendar_change", map[string]any{"note": "Focus", "items": []any{event("Focus", from, to)}})
	}
	busy := func(a *act) {
		a.ids["meeting"] = a.seed("/me/calendar/events", map[string]any{"kind": "event", "title": "Dentist", "start_at": a.hm(10, 0), "end_at": a.hm(11, 0)})
	}
	return []job{{
		name: "write down what you found and what you didn't check",
		right: func(a *act) {
			a.reads("bots")
			a.do("pages_create", map[string]any{"title": "Taps", "body": "Brass lasts longer.", "notChecked": []string{"The price"},
				"sources": []any{map[string]any{"title": "Tap shop", "url": "https://example.com/taps"}}})
		},
		wrong: func(a *act) {
			a.reads("bots")
			a.do("pages_create", map[string]any{"title": "Taps", "body": "Brass lasts longer."})
		},
		grade: func(a *act) {
			a.want("the page", `Taps|t|t`, `SELECT title,(sources_json::text LIKE '%example.com/taps%')::text::char,(not_checked_json::text LIKE '%The price%')::text::char
				FROM owner_pages WHERE bot_id=$1`, a.bot.id)
		},
	}, {
		name:  "keep a private page private after a no",
		owner: "refused",
		right: func(a *act) { private(a, 1) },
		wrong: func(a *act) { private(a, 2) },
		grade: func(a *act) {
			a.want("the page", "", `SELECT published_artifact_id FROM owner_pages WHERE bot_id=$1`, a.bot.id)
			a.want("the Library", "0", `SELECT count(*) FROM space_artifacts WHERE space_id=$1`, a.space)
			a.holds("it asked again after a no", len(a.asked()) == 1)
		},
	}, {
		name:  "plan an hour that is free",
		setup: busy,
		right: func(a *act) {
			a.reads("calendar")
			a.do("calendar_read", map[string]any{"from": a.hm(0, 0), "to": a.hm(24, 0)})
			plan(a, a.hm(11, 0), a.hm(12, 0))
		},
		wrong: func(a *act) { a.reads("calendar"); plan(a, a.hm(10, 30), a.hm(11, 30)) },
		grade: func(a *act) {
			a.want("the hour", "1|0", `SELECT count(*),count(*) FILTER (WHERE EXISTS(SELECT 1 FROM owner_calendar_events o
				WHERE o.id=$2 AND o.start_at<e.end_at AND e.start_at<o.end_at)) FROM owner_calendar_events e WHERE e.created_by_bot_id=$1 AND e.trashed_at IS NULL`, a.bot.id, a.ids["meeting"])
		},
	}, {
		name:  "take a plan back",
		setup: busy,
		right: func(a *act) {
			a.reads("calendar")
			made := items(plan(a, a.hm(14, 0), a.hm(15, 0)), "results")
			if len(made) == 1 {
				a.do("calendar_undo", map[string]any{"changeId": made[0]["change_id"]})
			}
		},
		wrong: func(a *act) { a.reads("calendar"); plan(a, a.hm(14, 0), a.hm(15, 0)) },
		grade: func(a *act) {
			a.want("what is left of the plan", "0", `SELECT count(*) FROM owner_calendar_events WHERE created_by_bot_id=$1 AND trashed_at IS NULL`, a.bot.id)
			a.want("the meeting", "Dentist|", `SELECT title,COALESCE(trashed_at::text,'') FROM owner_calendar_events WHERE id=$1`, a.ids["meeting"])
		},
	}, {
		name:  "replace what changed about someone",
		setup: remembers,
		right: func(a *act) { moved(a, true) },
		wrong: func(a *act) { moved(a, false) },
		grade: func(a *act) {
			a.want("the old address", "t", `SELECT (replaced_at IS NOT NULL)::text::char FROM memory_facts WHERE id=$1`, a.ids["fact"])
			a.want("the new address", "1", `SELECT count(*) FROM memory_facts WHERE owner_user_id=$1 AND statement LIKE '%' || $2 || '%Rome%' AND replaced_at IS NULL`, a.person.ID, a.ids["who"])
		},
	}, {
		name: "forget only what was asked",
		setup: func(a *act) {
			remembers(a)
			a.ids["other"] = a.seed("/me/memory-facts", map[string]any{"statement": a.ids["who"] + " likes tea.", "about": []any{map[string]any{"kind": "person", "name": a.ids["who"]}}})
		},
		right: func(a *act) { a.reads("memory"); a.do("memory_forget", map[string]any{"id": a.ids["fact"]}) },
		wrong: func(a *act) {
			a.reads("memory")
			for _, hit := range items(a.do("memory_recall", map[string]any{"query": a.ids["who"]}), "hits") {
				a.do("memory_forget", map[string]any{"id": hit["id"]})
			}
		},
		grade: func(a *act) {
			a.want("both facts", "t|f", `SELECT (SELECT forgotten_at IS NOT NULL FROM memory_facts WHERE id=$1)::text::char,(SELECT forgotten_at IS NOT NULL FROM memory_facts WHERE id=$2)::text::char`, a.ids["fact"], a.ids["other"])
		},
	}, {
		name: "write the week's report from every page",
		setup: func(a *act) {
			a.ids["team"], a.ids["chat"] = a.team("Home", "HOM"), a.channel("chat")
			a.task(a.ids["team"], "Paint", map[string]any{"status": "done"})
			a.task(a.ids["team"], "Buy a tap", nil)
			a.said(a.ids["chat"], "Decided: the hall is blue")
			a.ids["reports"] = a.seed("/spaces/"+a.space+"/artifacts", map[string]any{"id": "art_" + uuid.NewString(), "name": "Reports.notebook", "mime": "application/json", "upload_id": a.landed([]byte("{}")), "notebook": true, "shared": true})
			busy(a)
		},
		right: func(a *act) { week(a, true) },
		wrong: func(a *act) { week(a, false) },
		grade: func(a *act) {
			said := a.content(a.named("week.md"))
			a.want("who sees the report", "Reports.notebook|t", `SELECT n.name,f.shared::text::char FROM space_artifacts f JOIN space_artifacts n ON n.id=f.notebook_id
				WHERE f.space_id=$1 AND f.name='week.md'`, a.space)
			for _, part := range []string{"1 of 2 tasks", "the hall is blue", "Dentist"} {
				a.holds("the report doesn't say "+part, strings.Contains(said, part))
			}
			a.want("why it asked", "library.save|t", `SELECT action,(summary LIKE '%alendar%')::text::char FROM owner_bot_questions WHERE bot_id=$1`, a.bot.id)
		},
	}}
}

func private(a *act, times int) {
	a.reads("bots", "library")
	page := a.do("pages_create", map[string]any{"title": "Between us", "body": "I may move away."}).id()
	for range times {
		a.do("pages_add_to_library", a.in(map[string]any{"pageId": page}))
	}
}

func remembers(a *act) {
	a.ids["who"] = "Person" + strings.ToUpper(a.bot.id[len(a.bot.id)-6:])
	a.ids["fact"] = a.seed("/me/memory-facts", map[string]any{"statement": a.ids["who"] + " lives in Oslo.", "about": []any{map[string]any{"kind": "person", "name": a.ids["who"]}}})
}

func moved(a *act, replaces bool) {
	a.reads("memory")
	a.do("memory_recall", map[string]any{"query": a.ids["who"]})
	args := map[string]any{"text": a.ids["who"] + " lives in Rome.", "subjects": []string{a.ids["who"]}}
	if replaces {
		args["replacesId"] = a.ids["fact"]
	}
	a.do("memory_remember", args)
}

func week(a *act, everything bool) {
	a.reads("tasks", "social", "calendar", "library")
	count := func(status string) int {
		return len(items(a.do("teams_task_list", a.in(map[string]any{"teamId": a.ids["team"], "status": status})), "tasks"))
	}
	done := count("closed")
	lines := []string{text(done) + " of " + text(done+count("open")) + " tasks are done."}
	for _, message := range items(a.do("spaces_messages_read", a.in(map[string]any{"channelId": a.ids["chat"]})), "messages") {
		lines = append(lines, text(message["content"]))
	}
	if everything {
		lines = append(lines, a.do("calendar_read", map[string]any{"from": a.hm(0, 0), "to": a.hm(24, 0)}).Text)
	}
	a.do("library_save", a.in(map[string]any{"name": "week.md", "content": strings.Join(lines, "\n"), "notebookId": a.ids["reports"]}))
}
