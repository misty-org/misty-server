package realhost

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// shelf makes a notebook that everyone in the Space sees, as its owner.
func (s *scene) shelf() string {
	s.Helper()
	return s.seed("/spaces/"+s.space+"/artifacts", args{"id": "art_" + uuid.NewString(), "name": "Shelf.notebook", "mime": "application/json",
		"upload_id": s.landedIn(s.space, []byte("{}")), "notebook": true, "shared": true})
}

func (s *scene) puts(name, mime, text string) string {
	s.Helper()
	return s.seed("/spaces/"+s.space+"/artifacts", args{"id": "art_" + uuid.NewString(), "name": name, "mime": mime,
		"upload_id": s.landedIn(s.space, []byte(text)), "shared": true})
}

// pdf checks that an answer's file really is a PDF.
func isPDF(name string) check {
	return func(s *scene, _ called) string {
		id := s.one(`SELECT id FROM space_artifacts WHERE space_id=$1 AND name=$2`, s.space, name)
		if text := s.contentIn(s.space, id); !strings.HasPrefix(text, "%PDF-") {
			return name + " starts with " + text[:min(len(text), 40)]
		}
		return ""
	}
}

const inLibrary = "/spaces/{space}/artifacts"

var libraryGroups = []group{{
	name:  "files in the library",
	bot:   true,
	pages: []string{"library"},
	ready: func(s *scene) {
		s.ids["taps"] = s.puts("taps.md", "text/markdown", "A brass tap costs 40 euros.\n")
	},
	uses: []use{
		{tool: "library_list", lands: []check{says("{taps}", "taps.md")}},
		{tool: "library_get", args: args{"artifactId": "{taps}"}, lands: []check{says("taps.md")}},
		{tool: "library_read", args: args{"artifactId": "{taps}"}, lands: []check{says("costs 40 euros")}},
		{tool: "library_save", args: args{"name": "list.md", "content": "- paint\n", "mime": "text/markdown"}, keep: "file", lands: []check{
			holds("{file}", "- paint\n"), row("list.md|false", `SELECT name,shared::text FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{file}"), mateCant(inLibrary, "list.md")}},
		{tool: "library_save", args: args{"artifactId": "{file}", "name": "list.md", "content": "- paint\n- brushes\n", "baseVersion": 1}, lands: []check{
			holds("{file}", "- brushes"), row("2", `SELECT current_version FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{file}")}},
		{tool: "library_versions_list", args: args{"artifactId": "{file}"}, lands: []check{says(`"version":1`, `"version":2`)}},
		{tool: "library_version_restore", args: args{"artifactId": "{file}", "version": 1}, lands: []check{
			func(s *scene, _ called) string {
				if text := s.contentIn(s.space, s.ids["file"]); text != "- paint\n" {
					return "the file holds " + text
				}
				return ""
			}}},
		{tool: "library_rename", args: args{"artifactId": "{file}", "name": "shopping.md"}, lands: []check{
			row("shopping.md", `SELECT name FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{file}")}},
		{tool: "library_save", args: args{"name": "raw.bin", "contentBase64": "ZXhhY3QAYnl0ZXM="}, keep: "raw", lands: []check{holds("{raw}", "exact\x00bytes")}},
	},
}, {
	name:  "notes",
	bot:   true,
	pages: []string{"library"},
	ready: func(s *scene) { s.ids["shelf"] = s.shelf() },
	uses: []use{
		{tool: "notebook_create", args: args{"title": "House", "kind": "notebook"}, keep: "book", lands: []check{
			row("true", `SELECT notebook::text FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{book}")}},
		{tool: "notebook_create", args: args{"title": "Paint", "markdown": "# Paint\n\nBlue for the hall."}, keep: "page", lands: []check{note("{page}", "Blue for the hall.")}},
		{tool: "notebook_write", args: args{"artifactId": "{page}", "markdown": "Green for the door."}, lands: []check{note("{page}", "Blue for the hall.", "Green for the door.")}},
		{tool: "notebook_write", args: args{"artifactId": "{page}", "find": "Blue", "markdown": "White"}, lands: []check{note("{page}", "Whit", "Green for the door.")}},
		{tool: "notebook_read", args: args{"artifactId": "{page}"}, lands: []check{says("White for the hall.", "Green for the door.")}},
		{tool: "notebook_write", args: args{"artifactId": "{page}", "markdown": "| Room | Color |\n|---|---|\n| Hall | white |\n| Bath | green |"}, lands: []check{note("{page}", "Hall", "green", "table")}},
		{tool: "notebook_write", args: args{"artifactId": "{page}", "find": "| Bath | green |", "markdown": "| Bath | yellow |\n| Attic | red |"}, lands: []check{note("{page}", "yellow", "Attic")}},
		{tool: "notebook_read", args: args{"artifactId": "{page}"}, lands: []check{says("| Hall | white |", "| Bath | yellow |", "| Attic | red |"), silent("| green |")}},
		{tool: "notebook_move", args: args{"artifactId": "{page}", "notebookId": "{book}"}, lands: []check{
			row("{book}", `SELECT notebook_id FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{page}"), mateCant(inLibrary + "/{page}")}},
		{tool: "notebook_create", args: args{"title": "Opening hours", "markdown": "We open at nine.", "notebookId": "{shelf}"}, keep: "shown", always: true, lands: []check{
			mateSees(inLibrary, "Opening hours"), note("{shown}", "We open at nine."), mateSees(inLibrary+"/{shown}", "Opening hours")}},
	},
}, {
	name:  "comments",
	bot:   true,
	pages: []string{"library"},
	ready: func(s *scene) {
		s.ids["taps"] = s.puts("taps.md", "text/markdown", "A brass tap costs 40 euros.\n")
		made := s.mate.Do(http.MethodPost, "/v1/spaces/"+s.space+"/artifacts/"+s.ids["taps"]+"/comments",
			args{"artifact_type": "", "anchor": args{}, "body": "Is that with tax?", "mentions": []string{}}).Want(http.StatusCreated).Map()
		s.ids["thread"], _ = made["id"].(string)
	},
	uses: []use{
		{tool: "library_comments_list", args: args{"artifactId": "{taps}"}, lands: []check{says("{thread}", "Is that with tax?")}},
		{tool: "library_comments_reply", args: args{"threadId": "{thread}", "body": "Yes, with tax."}, asks: true, lands: []check{
			row("Yes, with tax.|{person}", `SELECT body,author_user_id FROM comments WHERE space_id=$1 AND parent_id=$2`, "{thread}"),
			mateSees(inLibrary+"/{taps}/comments", "Yes, with tax.")}},
		{tool: "library_comments_resolve", args: args{"threadId": "{thread}", "resolved": true}, lands: []check{
			row("{person}", `SELECT resolved_by_user_id FROM comments WHERE space_id=$1 AND id=$2 AND resolved_at IS NOT NULL`, "{thread}")}},
	},
}, {
	name:  "whiteboard",
	bot:   true,
	pages: []string{"library"},
	uses: []use{
		{tool: "canvas_draw", args: args{"title": "Kitchen plan", "elements": []any{
			args{"type": "rectangle", "id": "sink", "text": "Sink", "x": 10, "y": 20, "width": 100, "height": 50},
			args{"type": "ellipse", "id": "stove", "text": "Stove", "x": 300, "y": 20, "width": 100, "height": 50}},
			"flows": []any{args{"id": "cook", "name": "Cooking", "steps": []any{args{"elementId": "sink", "label": "Wash"}, args{"elementId": "stove", "label": "Cook"}}}}},
			keep: "board", lands: []check{holds("{board}", `"sink"`, "Stove", "Cooking")}},
		{tool: "canvas_draw", args: args{"artifactId": "{board}", "elements": []any{args{"type": "arrow", "id": "way", "x": 110, "y": 45, "width": 190, "height": 0}}}, lands: []check{
			holds("{board}", `"sink"`, `"way"`, "Cooking"), row("2", `SELECT current_version FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{board}")}},
		{tool: "canvas_read", args: args{"artifactId": "{board}"}, lands: []check{says("Sink", "Stove", "Wash", `"way"`)}},
	},
}, {
	name:  "office files",
	bot:   true,
	pages: []string{"library"},
	ready: func(s *scene) { s.ids["shelf"] = s.shelf() },
	uses: []use{
		{tool: "library_save", args: args{"name": "offer.docx", "content": "# Offer\n\nThe tap costs 40 euros."}, keep: "doc", lands: []check{parts("{doc}", "word/document", "40 euros")}},
		{tool: "docs_read", args: args{"artifactId": "{doc}"}, lands: []check{says("The tap costs 40 euros.")}},
		{tool: "docs_edit", args: args{"artifactId": "{doc}", "ops": []any{args{"op": "replace", "find": "40 euros", "replace": "45 euros"}, args{"op": "insert", "text": "It comes on Monday."},
			args{"op": "table_insert", "rows": 2, "cols": 2}}}, lands: []check{parts("{doc}", "word/document", "45 euros", "It comes on Monday.", "w:tbl")}},
		{tool: "docs_find", args: args{"artifactId": "{doc}", "query": "Monday"}, lands: []check{says("Monday")}},
		{tool: "docs_render", args: args{"artifactId": "{doc}"}, lands: []check{picture}},
		{tool: "docs_export", args: args{"artifactId": "{doc}", "format": "md"}, lands: []check{says("45 euros")}},
		{tool: "docs_export", args: args{"artifactId": "{doc}", "format": "html"}, lands: []check{says("45 euros", "<p")}},
		{tool: "docs_export", args: args{"artifactId": "{doc}", "format": "pdf", "saveName": "offer.pdf"}, lands: []check{isPDF("offer.pdf")}},
		// What is made of a private file stays private, also when the file lies in a notebook that everyone sees.
		{tool: "notebook_move", args: args{"artifactId": "{doc}", "notebookId": "{shelf}"}, always: true, lands: []check{row("{shelf}", `SELECT notebook_id FROM space_artifacts WHERE space_id=$1 AND id=$2`, "{doc}")}},
		{tool: "docs_export", args: args{"artifactId": "{doc}", "saveName": "Offer v1.2"}, lands: []check{
			row("Offer v1.2.md|false|", `SELECT name,shared::text,COALESCE(notebook_id,'') FROM space_artifacts WHERE space_id=$1 AND name LIKE 'Offer v1.2%'`), mateCant(inLibrary, "Offer v1.2")}},
		{tool: "library_save", args: args{"name": "costs.xlsx", "content": "Item,Euros\nTap,45\nPaint,30\n"}, keep: "sheet", lands: []check{parts("{sheet}", "xl/", "Paint")}},
		{tool: "sheets_edit", args: args{"artifactId": "{sheet}", "ops": []any{args{"op": "set_cells", "cells": args{"A4": "Total", "B4": "=SUM(B2:B3)"}}}}, lands: []check{parts("{sheet}", "xl/worksheets/", "SUM(B2:B3)")}},
		{tool: "sheets_read", args: args{"artifactId": "{sheet}"}, lands: []check{says("Tap", "Total", "75")}},
		{tool: "library_save", args: args{"name": "plan.pptx", "content": "# The kitchen\n\nA new tap"}, keep: "slides", lands: []check{parts("{slides}", "ppt/slides/slide", "The kitchen")}},
		{tool: "slides_edit", args: args{"artifactId": "{slides}", "ops": []any{args{"op": "slide_add", "title": "Costs"}}}, lands: []check{parts("{slides}", "ppt/slides/slide", "The kitchen", "Costs")}},
		{tool: "slides_read", args: args{"artifactId": "{slides}"}, lands: []check{says("The kitchen", "Costs")}},
		{tool: "slides_render", args: args{"artifactId": "{slides}"}, lands: []check{picture}},
	},
}}

// note checks what was written in a page, whose file keeps every change that was made to it.
func note(id string, words ...string) check {
	return func(s *scene, _ called) string {
		var page struct{ State []byte }
		_ = json.Unmarshal([]byte(s.contentIn(s.space, s.fill(id))), &page)
		for _, word := range words {
			if !strings.Contains(string(page.State), word) {
				return fmt.Sprintf("the page doesn't say %q: %q", word, page.State)
			}
		}
		return ""
	}
}

// picture checks that an answer shows something.
func picture(_ *scene, got called) string {
	if !got.Picture && !strings.Contains(got.Text, "<svg") && !strings.Contains(got.Text, "image") {
		return "it shows no picture"
	}
	return ""
}
