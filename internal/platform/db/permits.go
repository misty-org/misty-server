package db

import (
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/spaces"
)

// permits is what one person may do in a Space, or in one channel of it. permit.Decide gives every answer, from the
// rules kept in spaceAccess. The empty one allows nothing. In the database, permit_sees answers who may read.
type permits struct {
	person string
	facts  permit.Facts
	chain  []string
	rules  []permit.Rule
}

func (p permits) Has(right string) bool {
	if len(p.chain) > 1 && !spaces.IsChannelPermission(right) {
		// A right of the whole Space: a channel's rules say nothing about it, but only who reads a channel uses it there.
		if p.facts.Private || !p.Has(PermissionMessagesRead) {
			return false
		}
		p.chain, p.facts.Frozen = p.chain[:1], false
	}
	return permit.Decide(permit.Permit{Person: p.person}, &p.facts, p.rules, permit.Call{Right: right, Chain: p.chain}).Answer == permit.Yes
}

func (p permits) HasAll(rights []string) bool {
	for _, right := range rights {
		if !p.Has(right) {
			return false
		}
	}
	return true
}

func (p permits) List() []string {
	held := []string{}
	for _, right := range spaces.AllPermissions() {
		if p.Has(right) {
			held = append(held, right)
		}
	}
	return held
}

// placeRule is one stored rule. Of a right it both allows and denies, allowing wins.
func placeRule(place, holder string, allow, deny []string) permit.Rule {
	said := make(map[string]permit.Answer, len(allow)+len(deny))
	for _, right := range deny {
		said[right] = permit.No
	}
	for _, right := range allow {
		said[right] = permit.Yes
	}
	return permit.Rule{Layer: permit.Place, Place: place, For: holder, Rules: permit.Rules{Rights: said}}
}

// privateChatRules hold in direct messages and groups. Nobody runs one, and there is nobody else to call. Being the
// Space's owner or an administrator opens none, but in their own chats they may talk whatever their roles say.
func privateChatRules(chat, ownerID string, spaceRules []permit.Rule) []permit.Rule {
	never := []string{PermissionMentionEveryone, PermissionThreadsPrivate}
	rule := placeRule(chat, "everyone", nil, never)
	rule.Rules.Groups = map[permit.Group]permit.Answer{permit.Manage: permit.No}
	out := []permit.Rule{rule}
	chiefs := []string{"person:" + ownerID}
	for _, rule := range spaceRules {
		if rule.Rules.Rights[PermissionAdministrator] == permit.Yes {
			chiefs = append(chiefs, rule.For)
		}
	}
	for _, chief := range chiefs {
		rule := placeRule(chat, chief, []string{PermissionMessagesPin}, never)
		rule.Rules.Groups = map[permit.Group]permit.Answer{permit.See: permit.Yes, permit.Make: permit.Yes, permit.Manage: permit.No}
		out = append(out, rule)
	}
	return out
}
