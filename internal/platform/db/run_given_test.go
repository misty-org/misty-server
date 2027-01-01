package db

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
)

var strictness = map[string]int{agentrules.DecidedYes: 0, agentrules.DecidedAsk: 1, agentrules.DecidedLimit: 2, agentrules.DecidedNo: 2}

// Every tool an agent may ever use, and every rule of every page, as an agent would ask for it.
func everyCall() []agentrules.Tool {
	calls := []agentrules.Tool{}
	for _, name := range agentrules.ToolNames() {
		if tool, _ := agentrules.FindTool(name); !tool.Never {
			calls = append(calls, tool)
		}
	}
	for _, id := range []string{agentrules.Social, agentrules.Tasks, agentrules.Library, agentrules.Work, agentrules.MyWork, agentrules.Bots,
		agentrules.Calendar, agentrules.Memory, agentrules.Hub, agentrules.Settings} {
		page, _ := agentrules.FindPage(id)
		calls = append(calls, agentrules.Tool{Page: id, Rule: agentrules.Read})
		for _, group := range page.Groups {
			calls = append(calls, agentrules.Tool{Page: id, Rule: group.ID})
		}
	}
	return calls
}

func rightOf(tool agentrules.Tool) string {
	if tool.Right != "" {
		return tool.Right
	}
	return agentrules.RightOf(tool.Page, tool.Rule)
}

func TestWhatARunIsGivenOnlyEverHoldsItBack(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 2027))
	pick := func(words ...string) string { return words[random.IntN(len(words))] }
	calls, tighter := everyCall(), 0
	given := func() permit.Given {
		given := permit.Open()
		if random.IntN(3) == 0 {
			return given // what an app that holds nothing back sends
		}
		given.Mode = permit.Mode(pick("plan", "ask", "edits", "auto", "full", "", "other"))
		given.Reach[permit.Space] = []permit.Only{{Any: true}, {These: []string{"s1"}}, {These: []string{"s2"}}, {}}[random.IntN(4)]
		if random.IntN(6) == 0 {
			delete(given.Reach, permit.Space)
		}
		for _, group := range []permit.Group{permit.See, permit.Make, permit.Change, permit.Run} {
			if random.IntN(5) == 0 {
				given.Rules.Groups = map[permit.Group]permit.Answer{group: []permit.Answer{permit.Yes, permit.Ask, permit.No}[random.IntN(3)]}
			}
		}
		return given
	}
	for range 400_000 {
		tool := calls[random.IntN(len(calls))]
		page, _ := agentrules.FindPage(tool.Page)
		old := agentrules.Answer{Decision: pick(agentrules.DecidedYes, agentrules.DecidedAsk, agentrules.DecidedNo, agentrules.DecidedLimit), Reason: "before"}
		run := OwnerRun{OwnerUserID: "u1", DeviceID: "mac", permit: permit.Permit{Person: "u1"}}
		open := true
		for range 1 + random.IntN(3) {
			one := given()
			open = open && fmt.Sprint(one) == fmt.Sprint(permit.Open())
			run.permit.Runs = append(run.permit.Runs, one)
		}
		if random.IntN(3) == 0 {
			card := []string{`{"allowed_spaces":[]}`, `{"allowed_spaces":["*"]}`, `{}`, `{"allowed_spaces":["s1"]}`, `{"allowed_spaces":["s2"]}`, `not a card`}[random.IntN(6)]
			reach, rules := cardPermit("b1", []byte(card))
			run.permit.Bot, run.cards = "b1", rules
			run.permit.Runs, open = append(run.permit.Runs, reach), open && (card == `{"allowed_spaces":[]}` || card == `{"allowed_spaces":["*"]}`)
		}
		space := ""
		if page.Space {
			space = "s1"
		}
		now := stricter(old, run.says(rightOf(tool), tool.Page, space, tool.Speaks))
		if strictness[now.Decision] < strictness[old.Decision] {
			t.Fatalf("%+v got wider: %q, then %q with %+v", tool, old.Decision, now.Decision, run.permit)
		}
		// A Bot asks before it pushes, or manages people.
		group := permit.Rights()[rightOf(tool)]
		waits := run.permit.Bot != "" && (rightOf(tool) == "git.push" || group == permit.Manage || group == permit.Delete)
		if open && !waits && now.Decision != old.Decision {
			t.Fatalf("%+v of a run that nothing holds back: %q, then %q (%s)", tool, old.Decision, now.Decision, now.Reason)
		}
		if now.Decision != old.Decision {
			tighter++
			if now.Reason == "" || now.Reason == old.Reason {
				t.Fatalf("%+v was held back without a word: %+v", tool, now)
			}
		}
	}
	if tighter < 50_000 {
		t.Fatalf("only %d answers got stricter, so this proves little", tighter)
	}
}

// How modes were compared before they had one set of words.
func rankBefore(mode string) int {
	return map[string]int{"ask": 1, "approved_ahead": 2, "bypass": 3}[mode]
}

func TestModesCompareAsBefore(t *testing.T) {
	words := []string{"", "ask", "approved_ahead", "bypass", "full", "edits", "auto", "plan", "supervised", "something"}
	for _, from := range words {
		for _, to := range words {
			before := "ask"
			if rankBefore(from) <= rankBefore(to) && validBotPermissionMode(from) {
				before = from
			} else if validBotPermissionMode(to) {
				before = to
			}
			if now := EffectiveBotExchangeMode(from, to); now != before {
				t.Errorf("a Bot in %q that asks one in %q works in %q, before in %q", from, to, now, before)
			}
			raised := !validBotPermissionMode(to) || rankBefore(to) > rankBefore(from)
			if now := (botPowers{PermissionMode: to}).adds(botPowers{PermissionMode: from}); now != raised {
				t.Errorf("a card that goes from %q to %q raises = %v, before %v", from, to, now, raised)
			}
		}
	}
}
