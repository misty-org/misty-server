package realhost

import (
	"maps"
	"path/filepath"
	"strings"
	"time"
)

// as is the scene in another agent's turn, which goes on at the same time as others.
func (s *scene) as(turn *turn) *scene {
	one := *s
	one.turn, one.ids = turn, maps.Clone(s.ids)
	one.ids["folder"] = turn.Folder
	return &one
}

// swarmGroup is a job that one agent splits over others, until it is one branch again.
var swarmGroup = group{name: "a swarm", project: true, story: func(s *scene) {
	const part = `SELECT body->>'$.state' FROM build_swarm_parts WHERE id='`
	s.brain.plays(func(turn *turn) string {
		one := s.as(turn)
		switch _, work, _ := strings.Cut(filepath.Base(turn.Folder), "-"); work[strings.LastIndex(work, "-")+1:] {
		case "sink":
			if strings.Contains(turn.Prompt, "Build the sink") {
				one.uses([]use{
					{tool: "swarm_read", lands: []check{says("Everything is white", "taps")}},
					{tool: "swarm_ask", args: args{"question": "White or steel?"}, lands: []check{onMac("sink coordinator", `SELECT (body->>'$.part')||' '||state FROM build_swarm_questions WHERE body LIKE '%White or steel?%'`)}},
				})
				return "I wait for the answer."
			}
			if !strings.Contains(turn.Prompt, "Steel it is") {
				return "Noted."
			}
			turn.shell("echo steel > sink.txt && git add -A && git commit -q -m 'Add a sink'")
			one.uses([]use{{tool: "swarm_report", args: args{"outcome": "done", "summary": "There is a steel sink"}, lands: []check{says(`"ok":true`)}}})
			return "Reported."
		case "taps":
			one.uses([]use{
				{tool: "swarm_finish", args: args{"summary": "I am done with it"}, no: "coordinator"},
				{tool: "swarm_message", args: args{"partId": "sink", "body": "The taps are brass"}, lands: []check{onMac("1", `SELECT count(*) FROM build_swarm_mail WHERE body LIKE '%The taps are brass%'`)}},
			})
			turn.shell("echo brass > taps.txt && git add -A && git commit -q -m 'Add taps'")
			one.uses([]use{{tool: "swarm_report", args: args{"outcome": "done", "summary": "There are taps"}, lands: []check{says(`"ok":true`)}}})
			return "Reported."
		case "wall":
			one.uses([]use{{tool: "swarm_ask", args: args{"question": "Which paint?"}, lands: []check{says("coordinator")}}})
			return "I wait for paint."
		}
		if strings.Contains(turn.Prompt, "A kitchen with water") && s.local(`SELECT count(*) FROM build_swarm_parts`) == "0" {
			one.uses([]use{
				{tool: "swarm_note", args: args{"noteKind": "rule", "key": "color", "text": "Everything is white"}, lands: []check{onMac("Everything is white", `SELECT body->>'$.text' FROM build_swarm_notes`)}},
				{tool: "swarm_plan", args: args{"parts": []any{
					args{"id": "sink", "title": "The sink", "work": "Build the sink", "files": []string{"sink.txt"}},
					args{"id": "taps", "title": "The taps", "work": "Build the taps", "files": []string{"taps.txt"}},
					args{"id": "wall", "title": "The wall", "work": "Paint the wall", "files": []string{"wall.txt"}},
				}}, manages: true, lands: []check{onMac("sink,taps,wall", `SELECT group_concat(id) FROM (SELECT id FROM build_swarm_parts ORDER BY id)`)}},
			})
			return "They begin."
		}
		if question := s.local(`SELECT id FROM build_swarm_questions WHERE state='coordinator' AND body LIKE '%White or steel?%'`); question != "" {
			one.uses([]use{{tool: "swarm_answer", args: args{"questionId": question, "answer": "Steel it is"}, lands: []check{
				onMac("Steel it is", `SELECT body->>'$.answer' FROM build_swarm_questions WHERE id='`+question+`'`)}}})
		}
		if s.local(part+`wall'`) == "asking" {
			one.uses([]use{{tool: "swarm_stop", args: args{"partId": "wall"}, lands: []check{onMac("stopped", part+`wall'`)}}})
		}
		if s.local(part+`sink'`) == "done" && s.local(part+`taps'`) == "done" && s.local(`SELECT state FROM build_swarms`) != "finished" {
			one.uses([]use{
				{tool: "swarm_integrate", args: args{"checks": []any{[]string{"grep", "-q", "steel", "sink.txt"}}}, asks: true, lands: []check{says(`"sink"`, `"taps"`, "passed")}},
				{tool: "swarm_finish", args: args{"summary": "The kitchen has water"}, lands: []check{onMac("finished", `SELECT state FROM build_swarms`)}},
			})
		}
		return "Seen."
	})
	s.chat.say("Hello")
	var made struct {
		Message string `json:"first_message"`
	}
	s.app.json(args{"Build": args{"area": "swarms", "ask": str(args{"ask": "start", "conversation": s.chat.id, "goal": "A kitchen with water", "folder": s.project.folder, "title": "Kitchen"})}}, &made)
	if made.Message == "" {
		s.Fatal("the swarm has no first message")
	}
	s.chat.begin(made.Message)
	s.untilWithin(2*time.Minute, "the swarm is over", func() bool {
		return s.Failed() || s.local(`SELECT state FROM build_swarms`) == "finished"
	})
	branch := s.local(`SELECT body->>'$.branch' FROM build_swarms`)
	if files := s.git(s.project.folder, "ls-tree", "--name-only", branch); !strings.Contains(files, "sink.txt") || !strings.Contains(files, "taps.txt") {
		s.Errorf("the swarm's branch %s holds %s", branch, files)
	}
	if s.git(s.project.folder, "log", "--oneline", "main", "--", "sink.txt") != "" {
		s.Error("the swarm changed the main branch")
	}
}}
