package agentrules

import (
	"slices"
	"testing"
)

// strictness is written out here again, so the test doesn't lean on what it checks.
var strictness = map[Choice]int{Yes: 0, Ask: 1, No: 2}

func theStrictest(choices ...Choice) Choice {
	return slices.MaxFunc(choices, func(a, b Choice) int { return strictness[a] - strictness[b] })
}

// saying is a page's document that says one thing about reading and one about everything else.
func saying(page Page, own bool, read, change Choice) Rules {
	rules := page.Defaults(own)
	rules.Read, rules.ChangesPerHour = read, 0
	for group := range rules.Change {
		rules.Change[group] = change
	}
	return rules
}

// readBefore are the kinds of thing a run may have read, and what it costs a call that reaches other people.
var readBefore = []struct {
	name    string
	sources []Source
	// here is for the people of the Space the call is in, and outside for anyone else.
	here, outside Choice
}{
	{"nothing", nil, Yes, Yes},
	{"this Space, open", []Source{{SpaceID: "here", Page: Social, Share: No}}, Yes, No},
	{"this Space, private", []Source{{SpaceID: "here", Page: Social, Private: true, Share: Yes}}, Ask, Ask},
	{"another Space that lets it go", []Source{{SpaceID: "there", Page: Tasks, Share: Yes}}, Yes, Yes},
	{"another Space that asks", []Source{{SpaceID: "there", Page: Tasks, Share: Ask}}, Ask, Ask},
	{"another Space that keeps it", []Source{{SpaceID: "there", Page: Tasks, Share: No}}, No, No},
	{"the owner's own things", []Source{{Page: Memory, Private: true, Share: Yes}}, Ask, Ask},
}

func TestEveryToolAgainstEverySetting(t *testing.T) {
	choices := []Choice{Yes, Ask, No}
	tried := 0
	for _, name := range ToolNames() {
		tool, _ := FindTool(name)
		page, hasPage := FindPage(tool.Page)
		if tool.Never || !hasPage {
			continue
		}
		if !page.HasRule(tool.Rule) {
			t.Fatalf("%s needs %q, which %s doesn't have", name, tool.Rule, tool.Page)
		}
		places := []string{""}
		if page.Space {
			places = append(places, PlaceKey(page.Places[0], "x"))
		}
		audiences := []string{Owner, Outside}
		if page.Space {
			audiences = append(audiences, Space)
		}
		for _, inSpace := range choices {
			for _, inPlace := range choices {
				for _, own := range choices {
					for _, place := range places {
						for _, read := range readBefore {
							for _, audience := range audiences {
								tried++
								call := Call{Page: tool.Page, Rule: tool.Rule, SpaceID: "here", SpaceName: "Here", Audience: audience,
									Speaks: tool.Speaks, StartsMore: tool.StartsMore, Read: true, Sources: read.sources}
								want := own
								ownRules := saying(page, true, Yes, own)
								if tool.Rule == Read {
									ownRules = saying(page, true, own, Yes)
								}
								call.Rules = []Rules{ownRules}
								if page.Space {
									shared := saying(page, false, Yes, inSpace)
									if tool.Rule == Read {
										shared = saying(page, false, inSpace, Yes)
									}
									shared.Places = map[string]PlaceRules{PlaceKey(page.Places[0], "x"): {Change: inPlace}}
									if tool.Rule == Read {
										shared.Places = map[string]PlaceRules{PlaceKey(page.Places[0], "x"): {Read: inPlace}}
									}
									call.Rules = append(call.Rules, shared)
									want = theStrictest(want, inSpace)
									if place != "" {
										call.Places, want = []string{place}, theStrictest(want, inPlace)
									}
								}
								if tool.Speaks {
									want = theStrictest(want, Ask)
								}
								switch audience {
								case Space:
									want = theStrictest(want, read.here)
								case Outside:
									want = theStrictest(want, read.outside)
								}
								if got := Decide(call); got.Decision != string(want) || got.Reason == "" || got.From == nil {
									t.Fatalf("%s: Space %s, place %q %s, own %s, reached %s after reading %s = %q (%s), want %q",
										name, inSpace, place, inPlace, own, audience, read.name, got.Decision, got.Reason, want)
								}
							}
						}
					}
				}
			}
		}
	}
	if tried < 10000 {
		t.Fatalf("only %d calls were tried", tried)
	}
}

func TestNothingLiftsAPermanentLimit(t *testing.T) {
	seen := 0
	for _, name := range ToolNames() {
		if tool, _ := FindTool(name); tool.Never {
			seen++
			if got := Decide(Call{Page: tool.Page, Rule: tool.Rule, Never: true, Read: true, Rules: []Rules{{Read: Yes}}}); got.Decision != DecidedNo {
				t.Errorf("%s = %q", name, got.Decision)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no tool has a permanent limit")
	}
}

func TestADocumentIsReadFirst(t *testing.T) {
	page, _ := FindPage(Tasks)
	call := Call{Page: Tasks, Rule: "create", SpaceID: "here", Audience: Space, Rules: []Rules{saying(page, false, No, No)}}
	if got := Decide(call); got.Decision != DecidedReadFirst {
		t.Fatalf("before the document was read = %q", got.Decision)
	}
	call.Read = true
	if got := Decide(call); got.Decision != DecidedNo {
		t.Fatalf("after = %q", got.Decision)
	}
}

func TestWhoeverMayNotReadMayNotChange(t *testing.T) {
	page, _ := FindPage(Library)
	call := Call{Page: Library, Rule: "edit", SpaceID: "here", Audience: Space, Read: true, Rules: []Rules{saying(page, false, No, Yes)}}
	if got := Decide(call); got.Decision != DecidedNo {
		t.Fatalf("changing a page an agent may not read = %q", got.Decision)
	}
}

func TestTheHourlyLimit(t *testing.T) {
	page, _ := FindPage(Tasks)
	shared, own := saying(page, false, Yes, Yes), saying(page, true, Yes, Yes)
	shared.ChangesPerHour, own.ChangesPerHour = 60, 5
	call := Call{Page: Tasks, Rule: "create", SpaceID: "here", Audience: Space, Read: true, Rules: []Rules{shared, own}, Changes: 4}
	if got := Decide(call); got.Decision != DecidedYes {
		t.Fatalf("under the limit = %q", got.Decision)
	}
	call.Changes = 5
	if got := Decide(call); got.Decision != DecidedLimit {
		t.Fatalf("at the stricter limit = %q", got.Decision)
	}
	call.Rule = Read
	if got := Decide(call); got.Decision != DecidedYes {
		t.Fatalf("reading counts as a change: %q", got.Decision)
	}
	call.Rule, call.Rules[0] = "create", saying(page, false, Yes, No)
	if got := Decide(call); got.Decision != DecidedNo {
		t.Fatalf("a refusal hides behind the limit: %q", got.Decision)
	}
}

func TestStartingMoreAfterReadingWhatOthersWrote(t *testing.T) {
	for _, name := range []string{"agents.start", "bots.delegate"} {
		tool, _ := FindTool(name)
		page, _ := FindPage(tool.Page)
		call := Call{Page: tool.Page, Rule: tool.Rule, Audience: Owner, StartsMore: tool.StartsMore, Read: true, Rules: []Rules{saying(page, true, Yes, Yes)}}
		if got := Decide(call); got.Decision != DecidedYes {
			t.Errorf("%s = %q", name, got.Decision)
		}
		call.OutsideText = true
		if got := Decide(call); got.Decision != DecidedAsk {
			t.Errorf("%s after reading what others wrote = %q", name, got.Decision)
		}
	}
}

func TestFromNamesEveryPageOnceAndCoversTakesNoLess(t *testing.T) {
	page, _ := FindPage(Social)
	call := Call{Page: Social, Rule: Read, SpaceID: "here", Audience: Space, Speaks: true, Read: true, Rules: []Rules{saying(page, false, Yes, Yes)}, Sources: []Source{
		{SpaceID: "there", SpaceName: "There", Page: Tasks, Share: Ask},
		{SpaceID: "there", SpaceName: "There", Page: Tasks, Share: Ask, Private: true},
		{SpaceID: "here", SpaceName: "Here", Page: Social, Share: Ask},
		{Page: Memory, Private: true, Share: Ask},
	}}
	from := Decide(call).From
	if len(from) != 2 || from[0].Page != Memory || from[1].SpaceID != "there" || !from[1].Private {
		t.Fatalf("from = %+v, want the memory and the other Space's tasks, private", from)
	}
	open := []Source{{Page: Memory, Private: true}, {SpaceID: "there", Page: Tasks}}
	if Covers(open, from) {
		t.Fatal("a yes for open tasks covers private ones")
	}
	if !Covers(from, open) || Covers(from[:1], from) || !Covers(nil, nil) {
		t.Fatal("a yes covers something else than what was shown")
	}
}
