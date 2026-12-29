package agentrules

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestTheDefaultsAreTheAgreedOnes(t *testing.T) {
	for _, want := range []struct {
		page          string
		groups        string
		change, share Choice
		perHour       int
		space         bool
	}{
		{Social, "organize", Ask, Ask, 60, true},
		{Tasks, "create edit organize", Ask, Ask, 60, true},
		{Library, "create edit organize", Ask, Ask, 60, true},
		{Work, "run edit push", Ask, Ask, 60, true},
		{MyWork, "start_agents edit_files commands worktrees push", Yes, Yes, 0, false},
		{Bots, "ask_bots schedules notes", Yes, Yes, 0, false},
		{Calendar, "plan", Yes, Ask, 0, false},
		{Memory, "forget", Yes, Ask, 0, false},
		{Hub, "extensions", Ask, Yes, 0, false},
		{Settings, "appearance", Ask, Yes, 0, false},
	} {
		page, ok := FindPage(want.page)
		if !ok || page.Space != want.space || len(page.Groups) != len(strings.Fields(want.groups)) {
			t.Fatalf("%s = %+v", want.page, page)
		}
		rules := page.Defaults(!want.space)
		if rules.Read != Yes || rules.ShareOutside != want.share || rules.ChangesPerHour != want.perHour {
			t.Errorf("%s starts as %+v", want.page, rules)
		}
		for _, group := range strings.Fields(want.groups) {
			change := want.change
			if want.page == MyWork && group == "push" {
				change = Ask
			}
			if rules.Change[group] != change {
				t.Errorf("%s %s starts as %q, want %q", want.page, group, rules.Change[group], change)
			}
		}
		if want.space {
			own := page.Defaults(true)
			if own.ShareOutside != Yes || own.ChangesPerHour != 0 || slices.ContainsFunc(page.Groups, func(group Group) bool { return own.Change[group.ID] != Yes }) {
				t.Errorf("the owner's own rules for %s start as %+v", want.page, own)
			}
		}
	}
	page, _ := FindPage(Tasks)
	page.Defaults(false).Change["create"] = No
	if page.Defaults(false).Change["create"] != Ask {
		t.Fatal("changing one document changed the defaults")
	}
}

func TestParseRefusesWhatItDoesntKnow(t *testing.T) {
	page, _ := FindPage(Social)
	for _, raw := range []string{
		`{"read":"maybe"}`, `{"change":{"create":"no"}}`, `{"change":{"read":"no"}}`, `{"wat":1}`, `{"places":{"team:x":{"read":"no"}}}`,
		`{"places":{"channel:":{"read":"no"}}}`, `{"places":{"channel:x":{"read":"never"}}}`, `{"changes_per_hour":-1}`, `{"changes_per_hour":10001}`,
		`{"change":null}`, `{} {}`, `[]`, `{"notes":"` + strings.Repeat("x", MaxNotes+1) + `"}`,
	} {
		if _, err := page.Parse(json.RawMessage(raw), false); err == nil {
			t.Errorf("%.60s was taken", raw)
		}
	}
	rules, err := page.Parse(json.RawMessage(`{"read":"ask","places":{"channel:x":{"change":"no"}}}`), false)
	if err != nil || rules.Read != Ask || rules.Change["organize"] != Ask || rules.ChangesPerHour != 60 {
		t.Fatalf("a short document = %+v, %v", rules, err)
	}
	if rules.For("organize", []string{"channel:x"}) != No || rules.For("organize", []string{"channel:y"}) != Ask || rules.For("unknown", nil) != No {
		t.Fatal("a place doesn't count for every change group")
	}
	if kept := rules.Kept(Read); len(kept) != 0 {
		t.Fatalf("a place agents may read is kept from them: %v", kept)
	}
	if kept := rules.Kept("organize"); !slices.Equal(kept, []string{"channel:x"}) {
		t.Fatalf("kept from changing = %v", kept)
	}
}

func TestOnlyLooserRulesLoosen(t *testing.T) {
	page, _ := FindPage(Tasks)
	base := page.Defaults(false)
	base.Places = map[string]PlaceRules{"team:x": {Read: No}}
	for name, test := range map[string]struct {
		change func(*Rules)
		loose  bool
	}{
		"nothing":               {func(*Rules) {}, false},
		"stricter reading":      {func(r *Rules) { r.Read = No }, false},
		"stricter change":       {func(r *Rules) { r.Change["create"] = No }, false},
		"looser change":         {func(r *Rules) { r.Change["create"] = Yes }, true},
		"looser sharing":        {func(r *Rules) { r.ShareOutside = Yes }, true},
		"a lower limit":         {func(r *Rules) { r.ChangesPerHour = 5 }, false},
		"a higher limit":        {func(r *Rules) { r.ChangesPerHour = 61 }, true},
		"no limit":              {func(r *Rules) { r.ChangesPerHour = 0 }, true},
		"one more strict place": {func(r *Rules) { r.Places["team:y"] = PlaceRules{Read: Ask} }, false},
		"a strict place gone":   {func(r *Rules) { delete(r.Places, "team:x") }, true},
		"notes":                 {func(r *Rules) { r.Notes = "Be kind." }, false},
	} {
		raw, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		after, err := page.Parse(raw, false)
		if err != nil {
			t.Fatal(err)
		}
		test.change(&after)
		if got := Loosens(base, after); got != test.loose {
			t.Errorf("%s loosens = %v", name, got)
		}
	}
}

func TestTheWordsNameNoPrivatePlace(t *testing.T) {
	page, _ := FindPage(Social)
	shared, own := page.Defaults(false), page.Defaults(true)
	shared.Places = map[string]PlaceRules{"channel:open": {Read: Ask}, "channel:secret": {Read: No}}
	shared.Notes = "Keep it short."
	text := strings.Join(page.Words("Acme", &shared, own, func(key string) string {
		if key == "channel:open" {
			return "launch"
		}
		return ""
	}), "\n")
	for _, want := range []string{"Social in Acme", "Read: Yes", "Organize channels: Ask first", "launch (read ask first)", "some private places", "Notes: Keep it short.", "Limit: 60 changes an hour"} {
		if !strings.Contains(text, want) {
			t.Errorf("the document doesn't say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "secret") {
		t.Fatalf("the document names a private channel:\n%s", text)
	}
}

func TestTheStricterOfTwoDocuments(t *testing.T) {
	page, _ := FindPage(Tasks)
	choices := []Choice{Yes, Ask, No}
	seen := 0
	for _, read := range choices {
		for _, create := range choices {
			for _, inPlace := range choices {
				signed, standard := page.Defaults(true), page.Defaults(true)
				signed.Read, signed.Change["create"], signed.ShareOutside, signed.ChangesPerHour = Yes, create, Yes, 0
				signed.Places = map[string]PlaceRules{"team:x": {Read: inPlace}, "team:y": {Change: No}}
				standard.Read, standard.Change["create"], standard.ShareOutside, standard.ChangesPerHour = read, Ask, Ask, 60
				standard.Places = map[string]PlaceRules{"team:x": {Change: Ask, ShareOutside: No}}
				before := signed.Places["team:x"]
				both := Stricter(signed, standard)
				if Loosens(signed, both) || Loosens(standard, both) || both.ChangesPerHour != 60 {
					t.Fatalf("the stricter of %+v and %+v = %+v", signed, standard, both)
				}
				for _, places := range [][]string{nil, {"team:x"}, {"team:y"}, {"team:x", "team:y"}} {
					for _, rule := range []string{Read, "create", "edit"} {
						seen++
						if got, want := both.For(rule, places), Strictest(signed.For(rule, places), standard.For(rule, places)); got != want {
							t.Errorf("%s in %v = %s, want %s", rule, places, got, want)
						}
					}
				}
				if both.Sharing("team:x") != No || both.Sharing("") != Ask || signed.Places["team:x"] != before {
					t.Fatalf("sharing = %s and %s", both.Sharing("team:x"), both.Sharing(""))
				}
			}
		}
	}
	if seen != 27*4*3 {
		t.Fatalf("tried %d", seen)
	}
}
