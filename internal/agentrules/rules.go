// Package agentrules holds what a permit says and the one decision it leads to. The tool server in the app
// answers the same questions the same way.
package agentrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// Choice is what an agent may do without its owner. Later is stricter.
type Choice string

const (
	Yes Choice = "yes"
	Ask Choice = "ask"
	No  Choice = "no"
)

const (
	Social   = "social"
	Tasks    = "tasks"
	Library  = "library"
	Work     = "work"
	MyWork   = "my_work"
	Bots     = "bots"
	Calendar = "calendar"
	Memory   = "memory"
	Hub      = "hub"
	Settings = "settings"
)

// Read is the rule for looking at a page. Every other rule is one of the page's change groups.
const Read = "read"

const (
	MaxNotes          = 4000
	maxPlaces         = 500
	maxChangesPerHour = 10000
)

var ErrInvalid = errors.New("permission rules are invalid")

// Page is one page of the navbar and what a permit can say about it.
type Page struct {
	ID    string
	Title string
	// Space holds for the pages every Space has a permit of its own for.
	Space bool
	// Places are the kinds of place that can be stricter than the page.
	Places []string
	Groups []Group
	start  Rules
}

type Group struct{ ID, Title string }

// PlaceRules make one channel, team, page or shared workspace stricter than its page.
type PlaceRules struct {
	Read         Choice `json:"read,omitempty"`
	Change       Choice `json:"change,omitempty"`
	ShareOutside Choice `json:"share_outside,omitempty"`
}

type Rules struct {
	Read         Choice            `json:"read"`
	Change       map[string]Choice `json:"change"`
	ShareOutside Choice            `json:"share_outside"`
	// ChangesPerHour of 0 is no limit.
	ChangesPerHour int                   `json:"changes_per_hour"`
	Notes          string                `json:"notes"`
	Places         map[string]PlaceRules `json:"places"`
}

func page(id, title string, space bool, places []string, change, share Choice, perHour int, groups ...Group) Page {
	rules := Rules{Read: Yes, Change: map[string]Choice{}, ShareOutside: share, ChangesPerHour: perHour, Places: map[string]PlaceRules{}}
	for _, group := range groups {
		rules.Change[group.ID] = change
	}
	return Page{ID: id, Title: title, Space: space, Places: places, Groups: groups, start: rules}
}

var pages = func() []Page {
	create, edit, organize := Group{"create", "Create"}, Group{"edit", "Change"}, Group{"organize", "Organize"}
	all := []Page{
		page(Social, "Social", true, []string{"channel"}, Ask, Ask, 60, Group{"organize", "Organize channels"}),
		page(Tasks, "Tasks", true, []string{"team"}, Ask, Ask, 60, create, edit, organize),
		page(Library, "Library", true, []string{"page"}, Ask, Ask, 60, create, edit, organize),
		page(Work, "Shared workspaces", true, []string{"workspace"}, Ask, Ask, 60,
			Group{"run", "Start work"}, Group{"edit", "Change files"}, Group{"push", "Push"}),
		page(MyWork, "Work", false, nil, Yes, Yes, 0, Group{"start_agents", "Start agents"}, Group{"edit_files", "Change files"},
			Group{"commands", "Run commands"}, Group{"worktrees", "Make worktrees"}, Group{"push", "Push"}),
		page(Bots, "Bots", false, nil, Yes, Yes, 0, Group{"ask_bots", "Ask Bots"}, Group{"schedules", "Set schedules"}, Group{"notes", "Write notes"}),
		page(Calendar, "Calendar", false, nil, Yes, Ask, 0, Group{"plan", "Plan time"}),
		page(Memory, "Memory", false, nil, Yes, Ask, 0, Group{"forget", "Forget"}),
		page(Hub, "Hub", false, nil, Ask, Yes, 0, Group{"extensions", "Change extensions"}),
		page(Settings, "Settings", false, nil, Ask, Yes, 0, Group{"appearance", "Change settings"}),
	}
	for _, found := range all {
		if found.ID == MyWork {
			found.start.Change["push"] = Ask
		}
	}
	return all
}()

func Pages() []Page { return slices.Clone(pages) }

func FindPage(id string) (Page, bool) {
	at := slices.IndexFunc(pages, func(page Page) bool { return page.ID == id })
	if at < 0 {
		return Page{}, false
	}
	return pages[at], true
}

// HasRule holds for reading and for the page's own change groups.
func (p Page) HasRule(rule string) bool {
	return rule == Read || slices.ContainsFunc(p.Groups, func(group Group) bool { return group.ID == rule })
}

// RightOf is what internal/permit calls a page's rule. It is empty for one that isn't there.
func RightOf(page, rule string) string { return ruleRights[[2]string{page, rule}] }

// Defaults is what a page says until someone changes it. The owner's own rules for a Space page start out open, because
// they only make a Space's stricter.
func (p Page) Defaults(own bool) Rules {
	rules := p.start
	rules.Change, rules.Places = maps.Clone(rules.Change), map[string]PlaceRules{}
	if own && p.Space {
		rules.ShareOutside, rules.ChangesPerHour = Yes, 0
		for group := range rules.Change {
			rules.Change[group] = Yes
		}
	}
	return rules
}

// Parse reads rules someone wrote. What they left out keeps its default, and anything unknown is refused, so nobody
// believes they turned something off that Misty never understood.
func (p Page) Parse(raw json.RawMessage, own bool) (Rules, error) {
	rules := p.Defaults(own)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rules); err != nil {
		return Rules{}, ErrInvalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Rules{}, ErrInvalid
	}
	if rules.Change == nil || rules.Places == nil || !valid(rules.Read) || !valid(rules.ShareOutside) ||
		rules.ChangesPerHour < 0 || rules.ChangesPerHour > maxChangesPerHour ||
		utf8.RuneCountInString(rules.Notes) > MaxNotes || strings.ContainsRune(rules.Notes, 0) || len(rules.Places) > maxPlaces {
		return Rules{}, ErrInvalid
	}
	for group, choice := range rules.Change {
		if group == Read || !p.HasRule(group) || !valid(choice) {
			return Rules{}, ErrInvalid
		}
	}
	for key, place := range rules.Places {
		kind, id, _ := strings.Cut(key, ":")
		if !slices.Contains(p.Places, kind) || id == "" || len(id) > 128 {
			return Rules{}, ErrInvalid
		}
		for _, choice := range []Choice{place.Read, place.Change, place.ShareOutside} {
			if choice != "" && !valid(choice) {
				return Rules{}, ErrInvalid
			}
		}
	}
	return rules, nil
}

func valid(choice Choice) bool { return choice == Yes || choice == Ask || choice == No }

func rank(choice Choice) int {
	switch choice {
	case Yes, "":
		return 0
	case Ask:
		return 1
	default:
		return 2
	}
}

func Strictest(choices ...Choice) Choice {
	most := Yes
	for _, choice := range choices {
		if rank(choice) > rank(most) {
			most = choice
		}
	}
	if rank(most) == 2 {
		return No
	}
	return most
}

// PlaceKey names a place the way permits do.
func PlaceKey(kind, id string) string { return kind + ":" + id }

// For is what these rules say about one rule in some of the page's places. Whoever may not read something may not
// change it either, because the answer to a change shows it.
func (r Rules) For(rule string, places []string) Choice {
	choice := r.Read
	if rule != Read {
		choice = Strictest(choice, r.group(rule))
	}
	for _, key := range places {
		place := r.Places[key]
		choice = Strictest(choice, place.Read)
		if rule != Read {
			choice = Strictest(choice, place.Change)
		}
	}
	return choice
}

func (r Rules) group(rule string) Choice {
	if choice, ok := r.Change[rule]; ok {
		return choice
	}
	return No
}

// Sharing is what these rules say about taking something out of its Space.
func (r Rules) Sharing(place string) Choice {
	return Strictest(r.ShareOutside, r.Places[place].ShareOutside)
}

// Kept lists the places where these rules want an owner's yes for a rule, or refuse it.
func (r Rules) Kept(rule string) []string {
	kept := []string{}
	open := Rules{Read: Yes, Change: map[string]Choice{rule: Yes}, Places: r.Places}
	for key := range r.Places {
		if open.For(rule, []string{key}) != Yes {
			kept = append(kept, key)
		}
	}
	slices.Sort(kept)
	return kept
}

// Loosens holds when an agent may do more after a change than before it. The owner proves such a change with their
// fingerprint.
func Loosens(before, after Rules) bool {
	looser := func(from, to Choice) bool { return rank(to) < rank(from) }
	if looser(before.Read, after.Read) || looser(before.ShareOutside, after.ShareOutside) {
		return true
	}
	for group := range before.Change {
		if looser(before.group(group), after.group(group)) {
			return true
		}
	}
	if before.ChangesPerHour > 0 && (after.ChangesPerHour == 0 || after.ChangesPerHour > before.ChangesPerHour) {
		return true
	}
	for key, place := range before.Places {
		next := after.Places[key]
		if looser(place.Read, next.Read) || looser(place.Change, next.Change) || looser(place.ShareOutside, next.ShareOutside) {
			return true
		}
	}
	return false
}

// Stricter are the rules that let an agent do only what both of these do. The notes are the first one's.
func Stricter(a, b Rules) Rules {
	out := Rules{Read: Strictest(a.Read, b.Read), Change: map[string]Choice{}, ShareOutside: Strictest(a.ShareOutside, b.ShareOutside),
		ChangesPerHour: Limit(a.ChangesPerHour, b.ChangesPerHour), Notes: a.Notes, Places: maps.Clone(a.Places)}
	for _, rules := range []Rules{a, b} {
		for group := range rules.Change {
			out.Change[group] = Strictest(a.group(group), b.group(group))
		}
	}
	if out.Places == nil {
		out.Places = map[string]PlaceRules{}
	}
	for key, place := range b.Places {
		if known, ok := out.Places[key]; ok {
			place = PlaceRules{Read: Strictest(known.Read, place.Read), Change: Strictest(known.Change, place.Change),
				ShareOutside: Strictest(known.ShareOutside, place.ShareOutside)}
		}
		out.Places[key] = place
	}
	return out
}

// Limit is the strictest of some hourly limits, 0 for none.
func Limit(limits ...int) int {
	least := 0
	for _, limit := range limits {
		if limit > 0 && (least == 0 || limit < least) {
			least = limit
		}
	}
	return least
}
