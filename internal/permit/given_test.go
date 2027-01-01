package permit_test

import (
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/permit"
)

func pick[T any](dice *rand.Rand, from ...T) T { return from[dice.IntN(len(from))] }

var (
	someFolders = []string{"/", "/w", "/w/src", "/w/src/a.go", "/w2", "/x/y"}
	someSpaces  = []string{"a", "b", "c"}
)

func randomGiven(dice *rand.Rand) permit.Given {
	answers := []permit.Answer{permit.Yes, permit.Yes, permit.Ask, permit.No}
	given := permit.Given{Mode: pick(dice, permit.Plan, permit.Asks, permit.Edits, permit.Auto, permit.Full, permit.Full),
		Rules: permit.Rules{Groups: map[permit.Group]permit.Answer{}, Rights: map[string]permit.Answer{}}, Reach: map[permit.Kind]permit.Only{},
		Minutes: pick(dice, 0, 5, 10), Cents: pick(dice, 0, 50)}
	names := slices.Sorted(maps.Keys(permit.Rights()))
	for range dice.IntN(3) {
		given.Rules.Groups[pick(dice, permit.See, permit.Make, permit.Change, permit.Run, permit.Share)] = pick(dice, answers...)
		given.Rules.Rights[pick(dice, names...)] = pick(dice, answers...)
	}
	for kind, from := range map[permit.Kind][]string{permit.Space: someSpaces, permit.FolderWrite: someFolders} {
		switch dice.IntN(4) {
		case 0: // it isn't named
		case 1:
			given.Reach[kind] = permit.Only{Any: true}
		default:
			these := []string{}
			for range dice.IntN(3) {
				these = append(these, pick(dice, from...))
			}
			given.Reach[kind] = permit.Only{These: these}
		}
	}
	return given
}

// What a run is given below another one has to answer every call like the two together, or an engine that works by it
// would do more than the permit says.
func TestNarrowingAnswersLikeBothRunsTogether(t *testing.T) {
	dice := rand.New(rand.NewPCG(1, 2))
	names := slices.Sorted(maps.Keys(permit.Rights()))
	for range 200000 {
		above, asked := randomGiven(dice), randomGiven(dice)
		call := permit.Call{Right: pick(dice, names...), Chain: []string{pick(dice, "computer:mac", "account:ana", "space:a", "space:b")},
			Uses: []permit.Use{{Kind: permit.FolderWrite, ID: pick(dice, someFolders...)}}}
		// The Bot's name is there so that what lies outside is a no, as it is for a helper.
		rules := []permit.Rule{{Layer: permit.Card, For: "bot:b", Rules: permit.Rules{Groups: map[permit.Group]permit.Answer{
			permit.See: permit.Yes, permit.Make: permit.Yes, permit.Change: permit.Yes, permit.Run: permit.Yes, permit.Share: permit.Yes}}}}
		together := permit.Agent(permit.Permit{Bot: "b", Runs: []permit.Given{asked, above}}, rules, call).Answer
		narrowed := permit.Agent(permit.Permit{Bot: "b", Runs: []permit.Given{permit.Narrow(above, asked)}}, rules, call).Answer
		if together != narrowed {
			t.Fatalf("%+v below %+v\n%+v: together %v, narrowed %v", asked, above, call, together, narrowed)
		}
	}
}

func TestWhatNobodyKnowsIsRefused(t *testing.T) {
	for _, raw := range []string{``, `null`, `[]`, `{}`, `{"mode":"god"}`, `{"mode":"full","over":true}`, `{"mode":"full","folders":["/"]}`,
		`{"mode":"full","reach":{"planet":{"any":true}}}`, `{"mode":"full","reach":{"space":{"every":true}}}`, `{"mode":"full","reach":{"space":{"these":[""]}}}`,
		`{"mode":"full","reach":{"folder_read":{"these":["/w/../etc"]}}}`, `{"mode":"full","rules":{"rights":{"make_coffee":"yes"}}}`,
		`{"mode":"full","rules":{"groups":{"named":"yes"}}}`, `{"mode":"full","rules":{"groups":{"see":"maybe"}}}`, `{"mode":"full","rules":{"changes_per_hour":5}}`,
		`{"mode":"full","minutes":-1}`, `{"mode":"full","started_by":"magic"}`, `{"mode":"full"} {}`} {
		if _, err := permit.ReadGiven([]byte(raw)); err == nil {
			t.Errorf("%s was taken", raw)
		}
	}
	if _, err := permit.ReadGiven([]byte(`{"mode":"edits","reach":{"space":{"these":["a"]}},"engine":"codex","started_by":"person"}`)); err != nil {
		t.Error(err)
	}
	// What can't be read any more allows nothing, and neither does a permit without a run.
	call := permit.Call{Right: "messages.read", Chain: []string{"space:a"}}
	for _, lost := range []permit.Permit{{}, {Runs: []permit.Given{{}}}} {
		if got := permit.Agent(lost, nil, call); got.Answer != permit.No {
			t.Errorf("%+v: %+v", lost, got)
		}
	}
	for word, mode := range map[string]permit.Mode{"bypass": permit.Full, "approved_ahead": permit.Edits, "ask": permit.Asks, "root": ""} {
		if got := permit.ParseMode(word); got != mode {
			t.Errorf("%s: %q", word, got)
		}
	}
}
