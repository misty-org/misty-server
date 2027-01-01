package permit

import (
	"slices"
	"strings"
)

// Decide is the only place that answers. First what the person may do there. For an agent, then everything that holds
// agents back, where the strictest wins. Facts are nil when nobody could look them up.
//
// The guard against losing data comes after a yes and knows nothing of permits.
func Decide(p Permit, facts *Facts, rules []Rule, c Call) Verdict {
	if verdict := dead(p, c); verdict.Answer != Yes {
		return verdict
	}
	if facts == nil {
		return no(ByOffline)
	}
	verdict := person(p, *facts, rules, c)
	if verdict.Answer != Yes || len(p.Runs) == 0 {
		return verdict
	}
	verdict = agent(p, rules, c)
	if verdict.Answer == Ask && c.Yes != nil && c.Yes.By == "person" && c.Hash != "" && c.Yes.Hash == c.Hash {
		return Verdict{Answer: Yes}
	}
	return verdict
}

// Agent is the half of Decide about agents, for a caller that asks separately what the person may do.
func Agent(p Permit, rules []Rule, c Call) Verdict {
	if len(p.Runs) == 0 {
		return Verdict{Answer: No, By: ByRun} // nobody works, so this isn't an agent's call
	}
	if verdict := dead(p, c); verdict.Answer != Yes {
		return verdict
	}
	return agent(p, rules, c)
}

// dead refuses what nobody knows, and everything from a run that has ended.
func dead(p Permit, c Call) Verdict {
	if _, known := rights[c.Right]; !known || len(c.Chain) == 0 {
		return no(ByUnknown)
	}
	if slices.ContainsFunc(p.Runs, func(run Given) bool { return run.Over }) {
		return Verdict{Answer: No, By: ByRun, Over: true}
	}
	return Verdict{Answer: Yes}
}

func no(by Cause) Verdict { return Verdict{Answer: No, By: by} }

// person answers for the one who has the rights. It is only ever yes or no, because nobody could answer a question.
func person(p Permit, f Facts, rules []Rule, c Call) Verdict {
	hidden, refused := Verdict{Answer: No, By: Cause(Place), NotFound: true}, no(Cause(Place))
	who := [][]string{{"person:" + p.Person}, {}, {"everyone"}}
	for _, role := range f.Roles {
		who[1] = append(who[1], "role:"+role)
	}
	says := func(right string, chain []string) bool { return said(Place, rules, chain, who, right) == Yes }
	group := rights[c.Right]

	if !f.Confirmed && (f.Mine || len(p.Runs) > 0) {
		return no(ByDevice)
	}
	// Having made something in a Space doesn't help after leaving it, and owning the Space doesn't open a list of people.
	inSpace := kindOf(c.Chain[0]) == "space"
	if inSpace && !f.Member || !f.Mine && (!inSpace || f.Private && !f.Listed) {
		return hidden
	}
	chief := !f.Private && (f.Owner || says("administrator", c.Chain[:1]))
	if !f.Mine && !chief && inChannel(c.Chain) && !says("messages.read", c.Chain) {
		return hidden
	}
	// Someone kept out of a category brings nothing along from there. What opens a channel in it has to give it all.
	chain := c.Chain
	for i := 1; i < len(c.Chain)-1; i++ {
		if !says("messages.read", c.Chain[:i+1]) {
			chain = c.Chain[i+1:]
		}
	}
	if c.Right == "space.leave" && !f.Owner {
		return Verdict{Answer: Yes} // also in a timeout
	}
	if f.Outranked || f.OnlyLook && group != See || f.Frozen && (group == Make || group == Change || group == Share) {
		return refused
	}
	holds := func(right string) bool {
		switch right {
		case "space.leave":
			return false // the owner hands the Space over first, and nobody gives this away
		case "space.delete", "space.transfer":
			return f.Owner
		default:
			return f.Mine || chief || says(right, chain)
		}
	}
	// Nobody gives what they don't hold.
	if !holds(c.Right) || slices.ContainsFunc(c.Gives, func(right string) bool { return !holds(right) }) {
		return refused
	}
	return Verdict{Answer: Yes}
}

// agent answers what its person may do, held back by everyone who has a say over agents.
func agent(p Permit, rules []Rule, c Call) Verdict {
	out := Verdict{Answer: Yes}
	stricter := func(answer Answer, by Cause) {
		if answer > out.Answer {
			out = Verdict{Answer: answer, By: by}
		}
	}
	who := [][]string{{"agents"}}
	layers := []Layer{PlaceAgents, Own}
	if p.Bot != "" {
		who, layers = [][]string{{"bot:" + p.Bot}, {"agents"}}, append(layers, Card)
	}
	group, everywhere := rights[c.Right], append([]string{""}, c.Chain...)

	// An agent may hold itself back further. Letting go needs its person.
	if c.Change != nil && Loosens(rules, *c.Change) {
		stricter(No, ByPerson)
	}
	for _, layer := range layers {
		stricter(said(layer, rules, everywhere, who, c.Right), Cause(layer))
	}
	outside := Ask
	if p.Bot != "" || len(p.Runs) > 1 {
		outside = No // only a person's own chat can be widened while it works
	}
	forOthers := false
	for _, run := range p.Runs {
		stricter(run.Rules.about(c.Right), ByRun)
		stricter(run.Mode.says(c), ByMode)
		for _, use := range usesOf(c) {
			if !run.Reach[use.Kind].allows(use) {
				stricter(outside, ByReach)
			}
		}
		forOthers = forOthers || run.AskedBy != ""
	}
	// What was said in a closed place stays with the people in it, unless the person agrees.
	for _, source := range c.Read {
		if c.Tells && source.Closed && (source.Others || forOthers) && !slices.Contains(c.Chain, source.Place) {
			stricter(Ask, ByRead)
		}
	}
	for _, rule := range rules {
		limit, counts := rule.Rules.ChangesPerHour, slices.Contains(layers, rule.Layer) && slices.Contains(everywhere, rule.Place)
		if limit > 0 && counts && group != See && c.Changes >= limit && slices.Contains(slices.Concat(who...), rule.For) {
			stricter(No, ByLimit)
		}
	}
	return out
}

// said is what one layer says. The closest place that speaks wins. There the first of who counts, and among equals,
// such as someone's roles, the mildest.
func said(layer Layer, rules []Rule, chain []string, who [][]string, right string) Answer {
	for _, place := range slices.Backward(chain) {
		for _, equals := range who {
			mildest := silent
			for _, rule := range rules {
				if rule.Layer != layer || rule.Place != place || !slices.Contains(equals, rule.For) {
					continue
				}
				if answer := rule.Rules.about(right); answer != silent && (mildest == silent || answer < mildest) {
					mildest = answer
				}
			}
			if mildest != silent {
				return mildest
			}
		}
	}
	return layer.silence()
}

// says is what a mode adds to work on the computer and in a Space. A person's own pages, such as their calendar, only
// wait while planning. An edit is no message to other people, and an unknown mode allows nothing.
func (m Mode) says(c Call) Answer {
	group, place := rights[c.Right], kindOf(c.Chain[0])
	switch {
	case m == Full || m == Auto:
		return Yes
	case m == Plan && group != See, m != Plan && m != Asks && m != Edits:
		return No
	case group == See || place != "computer" && place != "space":
		return Yes
	case m == Edits && (group == Make || group == Change) && !c.Tells:
		return Yes
	default:
		return Ask
	}
}

// usesOf adds the Space a call is in, so nobody has to remember it.
func usesOf(c Call) []Use {
	if kind, id, _ := strings.Cut(c.Chain[0], ":"); kind == "space" {
		return append([]Use{{Kind: Space, ID: id}}, c.Uses...)
	}
	return c.Uses
}

func kindOf(place string) string {
	kind, _, _ := strings.Cut(place, ":")
	return kind
}

func inChannel(chain []string) bool {
	return slices.Contains([]string{"category", "channel", "thread"}, kindOf(chain[len(chain)-1]))
}

// Loosens holds when agents could do more once a rule is in place. It looks at what holds there, not only at the rule it
// replaces, because a new rule close by wins over an older one further out.
func Loosens(rules []Rule, change RulesChange) bool {
	next, chain := change.Rule, append([]string{""}, change.Chain...)
	if chain[len(chain)-1] != next.Place {
		return true // it can't be compared
	}
	after, who := replaced(rules, next), [][]string{{next.For}, {"agents"}}
	for right := range rights {
		if said(next.Layer, after, chain, who, right) < said(next.Layer, rules, chain, who, right) {
			return true
		}
	}
	return slices.ContainsFunc(rules, func(rule Rule) bool {
		was, now := rule.Rules.ChangesPerHour, next.Rules.ChangesPerHour
		return sameRule(rule, next) && was > 0 && (now == 0 || now > was)
	})
}

// Accept is the rules that hold after one came in. A looser one needs the person's signature, so a server that someone
// broke into can't widen anything.
func Accept(rules []Rule, change RulesChange, signed bool) []Rule {
	if !signed && Loosens(rules, change) {
		return rules
	}
	return replaced(rules, change.Rule)
}

func sameRule(a, b Rule) bool { return a.Layer == b.Layer && a.Place == b.Place && a.For == b.For }

func replaced(rules []Rule, next Rule) []Rule {
	others := slices.DeleteFunc(slices.Clone(rules), func(rule Rule) bool { return sameRule(rule, next) })
	return append(others, next)
}
