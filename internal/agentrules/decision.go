package agentrules

import (
	"cmp"
	"fmt"
	"slices"
)

// Who sees what comes of a tool call.
const (
	Owner   = "owner"
	Space   = "space"
	Outside = "outside"
)

const (
	DecidedYes   = "yes"
	DecidedAsk   = "ask"
	DecidedNo    = "no"
	DecidedLimit = "limit_reached"
)

// Source is something a run and the runs around it have read.
type Source struct {
	// SpaceID is empty for what only the owner has: their memory, calendar, files and chats.
	SpaceID   string `json:"space_id"`
	SpaceName string `json:"name"`
	Page      string `json:"page"`
	Private   bool   `json:"private"`
	// Share is what the permits say about taking it out of its Space.
	Share Choice `json:"-"`
}

// Call is one tool call, with everything the decision depends on.
type Call struct {
	Page, Rule string
	SpaceID    string
	SpaceName  string
	Audience   string
	// Never holds for what no permit and no person can allow an agent.
	Never bool
	// OwnChat holds when nobody but the owner writes in the chat or asked for the run. Otherwise others may be asking.
	OwnChat bool
	// Speaks holds for words that reach other people.
	Speaks bool
	// StartsMore holds for starting an agent, or a Bot that can do more than the one asking.
	StartsMore bool
	// Kept holds when only the owner can open where this goes, such as their private page in a Space.
	Kept bool
	// Rules are the Space's permit and the owner's own. Places are where in the page this happens.
	Rules  []Rules
	Places []string
	// Sources is what the run's family has read, and OutsideText whether other people wrote any of it.
	Sources     []Source
	OutsideText bool
	// Changes is how many this owner's agents made on the page in the last hour.
	Changes int
}

type Answer struct {
	Decision string   `json:"decision"`
	Reason   string   `json:"reason"`
	From     []Source `json:"from"`
}

// Counts holds for calls that use up the hourly limit.
func (c Call) Counts() bool { return c.Rule != Read || c.Speaks }

// Decide is the one answer to whether an agent may do something.
func Decide(call Call) Answer {
	if call.Never {
		return Answer{Decision: DecidedNo, Reason: "No agent can do this.", From: []Source{}}
	}
	if call.Page == "" && call.Audience != Outside {
		return Answer{Decision: DecidedYes, Reason: "Nothing holds this back.", From: []Source{}}
	}
	where := PageIn(call.Page, call.SpaceName)
	choice, reason := Yes, fmt.Sprintf("The permissions for %s allow it.", where)
	if call.Page == "" {
		reason = "Nothing holds this back."
	}
	stricter := func(to Choice, why string) {
		if rank(to) > rank(choice) {
			choice, reason = to, why
		}
	}
	for _, rules := range call.Rules {
		said := rules.For(call.Rule, call.Places)
		stricter(said, ruleWords(call, where, said))
	}
	if call.Speaks && !call.OwnChat {
		stricter(Ask, "What a Bot or a run for others says to people waits for its owner.")
	}

	from := []Source{}
	if call.Audience != Owner {
		for _, source := range call.Sources {
			// Nobody new can read it there. What came from another Space still asks before it leaves that Space.
			if call.Kept && (source.SpaceID == "" || source.SpaceID == call.SpaceID) {
				continue
			}
			share := source.Share
			if source.SpaceID == call.SpaceID && source.SpaceID != "" && call.Audience != Outside {
				share = Yes
			}
			// The owner's own things only ask in their own chat when they said so.
			if source.Private && !(call.OwnChat && source.SpaceID == "") {
				share = Strictest(share, Ask)
			}
			if rank(share) == 0 {
				continue
			}
			from = append(from, source)
			stricter(share, shareWords(source, share))
		}
	}
	// In the owner's own chat only what goes on by itself after it waits.
	if call.StartsMore && call.OutsideText && (!call.OwnChat || call.Rule == "schedules") {
		stricter(Ask, "This run has read words other people wrote, so starting this waits for its owner.")
	}

	from = tidySources(from)
	if choice == No {
		return Answer{Decision: DecidedNo, Reason: reason, From: from}
	}
	if call.Counts() {
		limits := make([]int, 0, len(call.Rules))
		for _, rules := range call.Rules {
			limits = append(limits, rules.ChangesPerHour)
		}
		if limit := Limit(limits...); limit > 0 && call.Changes >= limit {
			return Answer{Decision: DecidedLimit, From: from,
				Reason: fmt.Sprintf("%s allows %d changes an hour, and they are used up.", where, limit)}
		}
	}
	return Answer{Decision: string(choice), Reason: reason, From: from}
}

// PageIn names a page the way people read it.
func PageIn(page, spaceName string) string {
	found, _ := FindPage(page)
	title := cmp.Or(found.Title, page)
	if spaceName == "" {
		return title
	}
	return title + " in " + spaceName
}

func ruleWords(call Call, where string, said Choice) string {
	what := "reading"
	if found, _ := FindPage(call.Page); call.Rule != Read {
		for _, group := range found.Groups {
			if group.ID == call.Rule {
				what = "“" + group.Title + "”"
			}
		}
	}
	if said == No {
		return fmt.Sprintf("The permissions for %s don't allow %s.", where, what)
	}
	return fmt.Sprintf("The permissions for %s ask first for %s.", where, what)
}

func shareWords(source Source, share Choice) string {
	name := PageIn(source.Page, source.SpaceName)
	if share == No {
		return fmt.Sprintf("What this run read in %s can't go anywhere else.", name)
	}
	if source.Private {
		return fmt.Sprintf("This run has read something private in %s.", name)
	}
	return fmt.Sprintf("This run has read %s, which asks before anything leaves it.", name)
}

// tidySources names each page of each Space once. It stays private when any part of it was.
func tidySources(sources []Source) []Source {
	out := []Source{}
	for _, source := range sources {
		at := slices.IndexFunc(out, func(known Source) bool { return known.SpaceID == source.SpaceID && known.Page == source.Page })
		if at < 0 {
			out = append(out, source)
			continue
		}
		out[at].Private = out[at].Private || source.Private
	}
	slices.SortFunc(out, func(a, b Source) int {
		return cmp.Or(cmp.Compare(a.SpaceName, b.SpaceName), cmp.Compare(a.SpaceID, b.SpaceID), cmp.Compare(a.Page, b.Page))
	})
	return out
}

// Covers holds when the owner said yes knowing about everything that is about to leave.
func Covers(shown, from []Source) bool {
	for _, source := range from {
		if !slices.ContainsFunc(shown, func(known Source) bool {
			return known.SpaceID == source.SpaceID && known.Page == source.Page && (known.Private || !source.Private)
		}) {
			return false
		}
	}
	return true
}
