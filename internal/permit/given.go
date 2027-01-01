package permit

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
)

const (
	// MaxGiven is how long what a run is given may be, in bytes.
	MaxGiven  = 64 << 10
	maxLimit  = 1000000
	longestID = 4096 // a folder
)

var ErrInvalid = errors.New("what the run is given is invalid")

var (
	modes     = []Mode{Plan, Asks, Edits, Auto, Full} // the one that allows least comes first
	kinds     = []Kind{Space, Project, FolderRead, FolderWrite, MCPServer, Host, Site, Secret}
	groups    = []Group{See, Make, Change, Delete, Share, Manage, Run}
	startedBy = []StartedBy{Unsaid, ByItsPerson, ByAgent, ByAutomation, ByMention, ByItself}
)

// Open is a run held back by nothing of its own.
func Open() Given {
	reach := map[Kind]Only{}
	for _, kind := range kinds {
		reach[kind] = Only{Any: true}
	}
	return Given{Mode: Full, Reach: reach}
}

// ReadGiven reads what a computer gives a run. A word nobody knows is refused, because it could have meant to hold
// something back.
func ReadGiven(raw []byte) (Given, error) {
	var given Given
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if len(raw) > MaxGiven || strict.Decode(&given) != nil {
		return Given{}, ErrInvalid
	}
	if _, err := strict.Token(); err != io.EOF || !given.Valid() {
		return Given{}, ErrInvalid
	}
	return given, nil
}

// Valid holds when every word in it is one that is known here.
func (g Given) Valid() bool {
	if g.Over || !slices.Contains(modes, g.Mode) || !slices.Contains(startedBy, g.StartedBy) ||
		max(len(g.Engine), len(g.Model), len(g.AskedBy)) > 200 || min(g.Minutes, g.Cents) < 0 || max(g.Minutes, g.Cents) > maxLimit ||
		g.Rules.ChangesPerHour != 0 { // only a place, a person and a card set that
		return false
	}
	for group := range g.Rules.Groups {
		if !slices.Contains(groups, group) {
			return false
		}
	}
	for right := range g.Rules.Rights {
		if rights[right] == "" {
			return false
		}
	}
	for kind, only := range g.Reach {
		if !slices.Contains(kinds, kind) || slices.ContainsFunc(only.These, func(id string) bool {
			return strings.TrimSpace(id) == "" || len(id) > longestID || slices.Contains(strings.Split(id, "/"), "..")
		}) {
			return false
		}
	}
	return true
}

// Narrow is what a run gets when it asks for something below another one: what both allow, and never more than above. It
// is also how a person takes something back while a run works.
func Narrow(above, asked Given) Given {
	given := asked
	given.Over = above.Over || asked.Over
	given.AskedBy = cmp.Or(asked.AskedBy, above.AskedBy)
	given.Mode = ""
	if at := min(slices.Index(modes, above.Mode), slices.Index(modes, asked.Mode)); at >= 0 {
		given.Mode = modes[at]
	}
	given.Rules = above.Rules.and(asked.Rules)
	given.Reach = map[Kind]Only{}
	for kind, only := range above.Reach {
		if also, named := asked.Reach[kind]; named {
			given.Reach[kind] = only.and(also, kind)
		}
	}
	given.Minutes, given.Cents = smallerLimit(above.Minutes, asked.Minutes), smallerLimit(above.Cents, asked.Cents)
	return given
}

// and is the stricter answer about every right, where a right counts before its group.
func (r Rules) and(other Rules) Rules {
	both := Rules{Groups: maps.Clone(r.Groups), Rights: map[string]Answer{}, ChangesPerHour: smallerLimit(r.ChangesPerHour, other.ChangesPerHour)}
	if both.Groups == nil {
		both.Groups = map[Group]Answer{}
	}
	for group, answer := range other.Groups {
		both.Groups[group] = max(answer, both.Groups[group])
	}
	for _, named := range []map[string]Answer{r.Rights, other.Rights} {
		for right := range named {
			both.Rights[right] = max(r.about(right), other.about(right))
		}
	}
	return both
}

// and is what is in both lists. Of two folders, one inside the other, it is the inner one.
func (o Only) and(other Only, kind Kind) Only {
	if o.Any {
		return other
	}
	if other.Any {
		return o
	}
	both := []string{}
	for _, lists := range [][2]Only{{o, other}, {other, o}} {
		for _, id := range lists[0].These {
			if lists[1].allows(Use{Kind: kind, ID: id}) && !slices.Contains(both, id) {
				both = append(both, id)
			}
		}
	}
	return Only{These: both}
}

// smallerLimit takes 0 for no limit.
func smallerLimit(a, b int) int {
	if a == 0 || b == 0 {
		return max(a, b)
	}
	return min(a, b)
}

// Given is what all the runs of a permit allow together.
func (p Permit) Given() Given {
	if len(p.Runs) == 0 {
		return Given{}
	}
	all := p.Runs[0]
	for _, run := range p.Runs[1:] {
		all = Narrow(run, all)
	}
	return all
}

// ParseMode reads the words the app and signed cards use for a mode. An unknown one is none.
func ParseMode(word string) Mode {
	switch word {
	case "supervised":
		return Asks
	case "approved_ahead", "accept-edits":
		return Edits
	case "bypass", "full-access":
		return Full
	}
	if mode := Mode(word); slices.Contains(modes, mode) {
		return mode
	}
	return ""
}

// Freer holds when a mode allows more than another one. An unknown one allows least.
func (m Mode) Freer(than Mode) bool { return slices.Index(modes, m) > slices.Index(modes, than) }
