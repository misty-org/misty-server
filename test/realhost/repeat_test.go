package realhost

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// newEachTime is what is made up anew for every Space, Bot and page: names, places in a list,
// numbers of messages, names of facts, and links.
var newEachTime = regexp.MustCompile(`127\.0\.0\.1:\d+|"(position|seq)":[0-9.]+|open/invite/[\w-]+|misty/bot/main-\w+|(?i:person)[0-9A-Fa-f]{6}|time \d+\]|bot-page-\d+|\bf\d+_[0-9a-f]{6}\b`)

// repeats is how often each job is done.
const repeats = 3

// TestRepeatsAreTheSame has the same person's Bots do every job several times, all at once. An agent that asks for the
// same things gets the same answers in the same words, however busy its computer is.
func TestRepeatsAreTheSame(t *testing.T) {
	server, base, door := startServer(t)
	jobs := allJobs()
	t.Run("people", func(t *testing.T) {
		for n := range people {
			t.Run(fmt.Sprint(n+1), func(t *testing.T) {
				t.Parallel()
				var mine []job
				for at := n; at < len(jobs); at += people {
					mine = append(mine, jobs[at])
				}
				var variants []string
				for again := range repeats {
					variants = append(variants, fmt.Sprint("time ", again+1))
				}
				first := map[string]*played{}
				for _, p := range newStage(joinWorld(t, server, base, door, fmt.Sprint("again", n))).play(mine, variants...) {
					if len(p.problems) > 0 {
						t.Errorf("%s:\n    %s", p.key, strings.Join(p.problems, "\n    "))
					}
					before := first[p.act.job.name]
					if before == nil {
						first[p.act.job.name] = p
						continue
					}
					if where := firstDifference(before.act.steps, p.act.steps); where != "" {
						t.Errorf("%s went differently from %s:\n%s", p.key, before.key, where)
					}
				}
			})
		}
	})
}

// firstDifference shows where two plays of a job part. Agents that work at the same time may take turns differently, so
// the order of the steps doesn't count, only the steps.
func firstDifference(before, after []string) string {
	plain := func(steps []string) (out []string) {
		for _, step := range steps {
			out = append(out, newEachTime.ReplaceAllString(step, "<new>"))
		}
		slices.Sort(out)
		return out
	}
	before, after = plain(before), plain(after)
	if len(before) != len(after) {
		return fmt.Sprintf("%d steps, then %d", len(before), len(after))
	}
	for n := range before {
		if before[n] == after[n] {
			continue
		}
		at := 0
		for at < min(len(before[n]), len(after[n])) && before[n][at] == after[n][at] {
			at++
		}
		from := max(0, at-80)
		return fmt.Sprintf("    %.60s\n    …%.200s\n    …%.200s", before[n], before[n][from:], after[n][from:])
	}
	return ""
}

// TestAgentsAlwaysGetTheSameTools compares, letter by letter, the list of tools that agents get in one conversation after
// the other, in two at once and after a restart. A list that changes confuses a model and makes it slower and dearer.
func TestAgentsAlwaysGetTheSameTools(t *testing.T) {
	w := newWorld(t)
	b := w.newBot("Ada", nil)
	lists := make(chan string, 16)
	w.brain.when("Show your tools", func(turn *turn) string {
		lists <- string(turn.step(map[string]any{"do": "list"}).Result)
		return "Shown"
	})
	next := func(from string) string {
		t.Helper()
		select {
		case list := <-lists:
			return list
		case <-time.After(stepLimit):
			t.Fatalf("no tools for %s", from)
			return ""
		}
	}
	same := func(from, want, got string) {
		t.Helper()
		if want != got {
			t.Errorf("%s has other tools: %d letters, not %d", from, len(got), len(want))
		}
	}
	w.tell(w.mac, b, "Show your tools")
	bot := next("the Bot")
	c := w.ownChat(nil)
	c.say("Show your tools")
	own := next("the chat")
	var listed struct{ Tools []struct{ Name string } }
	if err := json.Unmarshal([]byte(bot), &listed); err != nil || len(listed.Tools) < 10 {
		t.Fatalf("a Bot has %d tools, %v", len(listed.Tools), err)
	}

	w.tellIn(w.mac, b, b.chat, "Show your tools", nil)
	w.tellIn(w.mac, b, b.chat, "Show your tools", nil)
	same("a Bot in two more conversations", bot, next("the Bot"))
	same("a Bot in two more conversations", bot, next("the Bot"))
	c.say("Show your tools")
	same("the same chat", own, next("the chat"))
	w.crash()
	w.restart()
	w.tell(w.mac, b, "Show your tools")
	same("the Bot after a restart", bot, next("the Bot"))
}
