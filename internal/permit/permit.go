// Package permit answers one question: may this person, or the agent they run, do this here?
//
// People's rights in a Space are asked here (permits.go in platform/db), and who sees what is the same rule in SQL
// (permit_sees). Agents' rules are still decided by agentrules and move here next. The app has the same function in
// misty-agents, and both run the cases in cases.json.
package permit

import (
	"fmt"
	"slices"
	"strings"
)

// Answer is ordered, so the strictest is the greatest. The zero value is no answer at all, never a yes.
type Answer uint8

const (
	silent Answer = iota
	Yes
	Ask
	No
)

var answerWords = []string{silent: "", Yes: "yes", Ask: "ask", No: "no"}

func (a Answer) MarshalText() ([]byte, error) { return []byte(answerWords[a]), nil }

func (a *Answer) UnmarshalText(word []byte) error {
	at := slices.Index(answerWords, string(word))
	if at < int(Yes) {
		return fmt.Errorf("%q is not yes, ask or no", word)
	}
	*a = Answer(at)
	return nil
}

// Layer is who set a rule. None of them may undo another, so between layers the strictest wins.
type Layer string

const (
	Place       Layer = "place"        // what people may do in a Space
	PlaceAgents Layer = "place_agents" // what that Space lets agents do
	Own         Layer = "own"          // what a person lets their own agents do
	Card        Layer = "card"         // what a Bot may do
)

// silence is what a layer means when it says nothing. A Space and a card list what is allowed. The other two only hold
// back.
func (l Layer) silence() Answer {
	if l == PlaceAgents || l == Own {
		return Yes
	}
	return No
}

// Rules are what one layer says. A right counts before its group.
type Rules struct {
	Groups map[Group]Answer  `json:"groups,omitempty"`
	Rights map[string]Answer `json:"rights,omitempty"`
	// ChangesPerHour of 0 is no limit. It counts for agents only.
	ChangesPerHour int `json:"changes_per_hour,omitempty"`
}

func (r Rules) about(right string) Answer {
	if answer := r.Rights[right]; answer != silent {
		return answer
	}
	if group := rights[right]; group != Named {
		return r.Groups[group]
	}
	return silent
}

// Rule is one stored rule. Place is a key such as "channel:c1", or "" for everywhere, which only Own and Card may use.
// For is "everyone", "role:r1", "person:u1", "agents" or "bot:b1".
type Rule struct {
	Layer Layer  `json:"layer"`
	Place string `json:"place"`
	For   string `json:"for"`
	Rules Rules  `json:"rules"`
}

// Only is what a list allows. An empty one allows nothing. Everything has to be said with Any.
type Only struct {
	Any   bool     `json:"any,omitempty"`
	These []string `json:"these,omitempty"`
}

// Kind is something a run can be kept to a list of.
type Kind string

const (
	Space       Kind = "space"
	Project     Kind = "project"
	FolderRead  Kind = "folder_read"
	FolderWrite Kind = "folder_write"
	MCPServer   Kind = "mcp_server"
	Host        Kind = "host"
	Site        Kind = "site"
	Secret      Kind = "secret"
)

// Use is one thing a call touches. Folders are real paths, written with /.
type Use struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id"`
}

func (o Only) allows(use Use) bool {
	if o.Any || slices.Contains(o.These, use.ID) {
		return true
	}
	if (use.Kind != FolderRead && use.Kind != FolderWrite) || slices.Contains(strings.Split(use.ID, "/"), "..") {
		return false
	}
	return slices.ContainsFunc(o.These, func(folder string) bool {
		return folder != "" && strings.HasPrefix(use.ID, strings.TrimSuffix(folder, "/")+"/")
	})
}

// Mode is how much an agent does before it asks.
type Mode string

const (
	Plan  Mode = "plan"
	Asks  Mode = "ask"
	Edits Mode = "edits"
	Auto  Mode = "auto" // a judge looks after this function said yes
	Full  Mode = "full"
)

// Given is what one run was started with. It may say less than the run above it. Saying more changes nothing, because
// every run above counts too. The person, the computer and the runs above are kept beside it, with the run.
type Given struct {
	Over  bool          `json:"over,omitempty"` // ended, stopped or withdrawn
	Mode  Mode          `json:"mode"`
	Rules Rules         `json:"rules"`
	Reach map[Kind]Only `json:"reach,omitempty"` // a kind that isn't here allows nothing
	// AskedBy is who else this run works for: another person whose agent wanted it, or a shared workspace, where others
	// write in the same chat. Empty for its own person alone.
	AskedBy string `json:"asked_by,omitempty"`
	// Engine is the CLI that works, and Model its model. Both are only told.
	Engine    string    `json:"engine,omitempty"`
	Model     string    `json:"model,omitempty"`
	StartedBy StartedBy `json:"started_by,omitempty"`
	// Minutes and Cents are for the run and everything it starts. 0 is no limit.
	Minutes int `json:"minutes,omitempty"`
	Cents   int `json:"cents,omitempty"`
}

// StartedBy is what made a run begin.
type StartedBy string

const (
	Unsaid       StartedBy = ""           // from a program that doesn't say yet
	ByItsPerson  StartedBy = "person"     // who wrote to it
	ByAgent      StartedBy = "agent"      // another one of the same person
	ByAutomation StartedBy = "automation" // a workflow or a set time
	ByMention    StartedBy = "mention"    // it was named in a Space
	ByItself     StartedBy = "itself"     // a goal, or something it waited for
)

// Permit says who acts. With no runs it is the person. Runs start with the one that acts and end with the first one.
type Permit struct {
	Person string  `json:"person"`
	Bot    string  `json:"bot,omitempty"` // also for the agents a Bot started
	Runs   []Given `json:"runs,omitempty"`
}

// Facts are true about the person and the last place of a call. They are looked up, never written as rules.
type Facts struct {
	Confirmed bool     `json:"confirmed,omitempty"` // the device is one the person confirmed
	Member    bool     `json:"member,omitempty"`    // in the Space, which is active, with the second factor it asks for
	Owner     bool     `json:"owner,omitempty"`     // of the Space
	Roles     []string `json:"roles,omitempty"`
	Mine      bool     `json:"mine,omitempty"`      // the person's own computer, account or page
	Private   bool     `json:"private,omitempty"`   // only for a list of people: a direct message, private thread or team
	Listed    bool     `json:"listed,omitempty"`    // on that list
	OnlyLook  bool     `json:"only_look,omitempty"` // in a timeout, or blocked
	Frozen    bool     `json:"frozen,omitempty"`    // the place is archived, locked or closed
	Outranked bool     `json:"outranked,omitempty"` // the call is about a role or person the caller doesn't stand above
}

// Source is a place the run and the runs around it have read.
type Source struct {
	Place  string `json:"place"`
	Closed bool   `json:"closed,omitempty"` // not everyone in its Space can open it
	Others bool   `json:"others,omitempty"` // people other than the run's person are in it
}

// RulesChange puts one rule in place of the one with the same layer, place and holder.
type RulesChange struct {
	Rule Rule `json:"rule"`
	// Chain is where the rule is, as in Call. Empty for a rule that counts everywhere.
	Chain []string `json:"chain,omitempty"`
}

// GivenYes is an answer to a question. By is whose key signed it, as checked before it gets here.
type GivenYes struct {
	Hash string `json:"hash"`
	By   string `json:"by"`
}

// Call is one thing someone wants to do.
type Call struct {
	Right string `json:"right"`
	// Chain is where, widest first: Space, category, channel, thread. Or "computer:c1" alone.
	Chain []string `json:"chain"`
	// Uses names every folder, project, server, host, site and secret the call touches. The Space is added from Chain.
	Uses []Use `json:"uses,omitempty"`
	// Gives are the rights the call hands to a role or a person.
	Gives []string `json:"gives,omitempty"`
	// Change is a new rule about agents that the call would write.
	Change *RulesChange `json:"change,omitempty"`
	// Tells holds when anyone but the run's person sees what comes of it.
	Tells   bool     `json:"tells,omitempty"`
	Read    []Source `json:"read,omitempty"`
	Changes int      `json:"changes,omitempty"` // made in the last hour
	// Hash names this exact call, its words included. A yes counts only for the same one.
	Hash string    `json:"hash,omitempty"`
	Yes  *GivenYes `json:"yes,omitempty"`
}

// Cause is what a verdict other than yes came from, so a screen can say it: this Space, your own rules, the Bot's card.
// It is one of the layers, or one of these.
type Cause string

const (
	ByUnknown Cause = "unknown" // no such right, or no place
	ByOffline Cause = "offline" // nobody could look up the facts, so it can't be checked now
	ByDevice  Cause = "device"  // not confirmed
	ByPerson  Cause = "person"  // only the person can do this, never their agent
	ByRun     Cause = "run"
	ByReach   Cause = "reach"
	ByMode    Cause = "mode"
	ByRead    Cause = "read"
	ByLimit   Cause = "limit"
)

type Verdict struct {
	Answer Answer `json:"answer"`
	By     Cause  `json:"by,omitempty"`
	// NotFound holds when the person can't even see the place, so it isn't given away.
	NotFound bool `json:"not_found,omitempty"`
	// Over holds when the run itself has ended.
	Over bool `json:"over,omitempty"`
}
