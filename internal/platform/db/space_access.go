package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/spaces"
)

// spaceAccess is everything that decides who may do what in one Space: its people, their roles, its channels and the rules
// of each. It is kept in memory with the version it was read at. Every check asks the database for the version, in the same
// transaction as what it guards, so a change counts at once on every copy of the server.
type spaceAccess struct {
	id             string
	everyoneRoleID string
	positions      map[string]int // of its roles
	rules          []permit.Rule  // what its roles allow
	members        map[string]memberRoles
	channels       map[string]channelAccess
	// readers says who may read each channel that is open to the whole Space. It is worked out when first asked.
	readers func() map[string]map[string]bool
}

type memberRoles struct {
	owner         bool
	roleIDs       []string
	timedOutUntil *time.Time
}

type channelAccess struct {
	kind       string
	audience   string
	left       bool
	archived   bool
	people     map[string]bool
	overwrites []spaces.Overwrite
	chain      []string
	rules      []permit.Rule // the Space's, the category's and its own
}

const spaceAccessKept = 20_000

var spaceAccesses = struct {
	sync.RWMutex
	known map[string]keptSpaceAccess
}{known: map[string]keptSpaceAccess{}}

type keptSpaceAccess struct {
	version int64
	access  *spaceAccess
}

func spaceAccessTx(ctx context.Context, tx *sql.Tx, spaceID string) (*spaceAccess, error) {
	var version int64
	err := tx.QueryRowContext(ctx, `SELECT access_version FROM spaces WHERE id=$1`, spaceID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	return spaceAccessAtTx(ctx, tx, spaceID, version)
}

func spaceAccessAtTx(ctx context.Context, tx *sql.Tx, spaceID string, version int64) (*spaceAccess, error) {
	spaceAccesses.RLock()
	kept, ok := spaceAccesses.known[spaceID]
	spaceAccesses.RUnlock()
	if ok && kept.version == version {
		return kept.access, nil
	}
	version, access, err := readSpaceAccessTx(ctx, tx, spaceID)
	if err != nil {
		return nil, err
	}
	spaceAccesses.Lock()
	defer spaceAccesses.Unlock()
	if len(spaceAccesses.known) >= spaceAccessKept {
		for id := range spaceAccesses.known {
			delete(spaceAccesses.known, id)
			break
		}
	}
	spaceAccesses.known[spaceID] = keptSpaceAccess{version: version, access: access}
	return access, nil
}

type storedRule struct {
	Role  string   `json:"role"`
	User  string   `json:"user"`
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// One statement reads it all, so it can't mix what was there before and after a change.
func readSpaceAccessTx(ctx context.Context, tx *sql.Tx, spaceID string) (int64, *spaceAccess, error) {
	var version int64
	var roles, members, categories, channels []byte
	err := tx.QueryRowContext(ctx, `SELECT s.access_version,
		COALESCE((SELECT json_agg(json_build_object('id',r.id,'position',r.position,'default',r.is_default,'allow',
			(SELECT o.allow FROM permit_rules o WHERE o.space_id=s.id AND o.role_id=r.id)))
			FROM space_roles r WHERE r.space_id=s.id),'[]'),
		COALESCE((SELECT json_agg(json_build_object('user',m.user_id,'owner',m.role='owner','timed_out_until',m.timed_out_until,'roles',ARRAY(
			SELECT mr.role_id FROM space_member_roles mr WHERE mr.space_id=m.space_id AND mr.user_id=m.user_id)))
			FROM space_members m WHERE m.space_id=s.id),'[]'),
		COALESCE((SELECT json_object_agg(k.id,(SELECT json_agg(json_build_object('role',o.role_id,'user',o.user_id,'allow',o.allow,'deny',o.deny))
			FROM permit_rules o WHERE o.category_id=k.id))
			FROM space_channel_categories k WHERE k.space_id=s.id),'{}'),
		COALESCE((SELECT json_agg(json_build_object('id',c.id,'kind',c.kind,'audience',c.audience,'left',c.left_at IS NOT NULL,
			'archived',c.archived_at IS NOT NULL,'category',c.category_id,
			'people',ARRAY(SELECT cm.user_id FROM space_conversation_members cm WHERE cm.conversation_id=c.id),
			'rules',(SELECT json_agg(json_build_object('role',o.role_id,'user',o.user_id,'allow',o.allow,'deny',o.deny)
				ORDER BY o.user_id IS NOT NULL,(SELECT r.position FROM space_roles r WHERE r.id=o.role_id),o.role_id,o.user_id)
				FROM permit_rules o WHERE o.conversation_id=c.id)))
			FROM space_conversations c WHERE c.space_id=s.id),'[]')
		FROM spaces s WHERE s.id=$1`, spaceID).Scan(&version, &roles, &members, &categories, &channels)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrSpaceNotFound
	}
	if err != nil {
		return 0, nil, err
	}
	var said struct {
		Roles []struct {
			ID       string   `json:"id"`
			Position int      `json:"position"`
			Default  bool     `json:"default"`
			Allow    []string `json:"allow"`
		}
		Members []struct {
			User          string     `json:"user"`
			Owner         bool       `json:"owner"`
			TimedOutUntil *time.Time `json:"timed_out_until"`
			Roles         []string   `json:"roles"`
		}
		Categories map[string][]storedRule
		Channels   []struct {
			ID       string       `json:"id"`
			Kind     string       `json:"kind"`
			Audience string       `json:"audience"`
			Left     bool         `json:"left"`
			Archived bool         `json:"archived"`
			Category string       `json:"category"`
			People   []string     `json:"people"`
			Rules    []storedRule `json:"rules"`
		}
	}
	if err := errors.Join(json.Unmarshal(roles, &said.Roles), json.Unmarshal(members, &said.Members),
		json.Unmarshal(categories, &said.Categories), json.Unmarshal(channels, &said.Channels)); err != nil {
		return 0, nil, err
	}
	place := "space:" + spaceID
	access := &spaceAccess{id: spaceID, positions: map[string]int{}, members: map[string]memberRoles{}, channels: map[string]channelAccess{}}
	for _, role := range said.Roles {
		holder := "role:" + role.ID
		if role.Default {
			access.everyoneRoleID, holder = role.ID, "everyone"
		}
		access.positions[role.ID] = role.Position
		access.rules = append(access.rules, placeRule(place, holder, role.Allow, nil))
	}
	ownerID := ""
	for _, member := range said.Members {
		access.members[member.User] = memberRoles{owner: member.Owner, roleIDs: member.Roles, timedOutUntil: member.TimedOutUntil}
		if member.Owner {
			ownerID = member.User
		}
	}
	rulesAt := func(place string, stored []storedRule) []permit.Rule {
		var out []permit.Rule
		for _, rule := range stored {
			holder := "role:" + rule.Role
			if rule.User != "" {
				holder = "person:" + rule.User
			} else if rule.Role == access.everyoneRoleID {
				holder = "everyone"
			}
			out = append(out, placeRule(place, holder, rule.Allow, rule.Deny))
		}
		return out
	}
	for _, channel := range said.Channels {
		key := "channel:" + channel.ID
		kept := channelAccess{kind: channel.Kind, audience: channel.Audience, left: channel.Left, archived: channel.Archived,
			people: map[string]bool{}, chain: []string{place, key}}
		for _, person := range channel.People {
			kept.people[person] = true
		}
		for _, rule := range channel.Rules {
			kept.overwrites = append(kept.overwrites, spaces.Overwrite{RoleID: rule.Role, UserID: rule.User, Allow: rule.Allow, Deny: rule.Deny})
		}
		switch {
		case !rolesApply(channel.Audience):
			kept.rules = slices.Concat(access.rules, privateChatRules(key, ownerID, access.rules))
		case channel.Category != "":
			category := "category:" + channel.Category
			kept.chain = []string{place, category, key}
			kept.rules = slices.Concat(access.rules, rulesAt(category, said.Categories[channel.Category]), rulesAt(key, channel.Rules))
		default:
			kept.rules = slices.Concat(access.rules, rulesAt(key, channel.Rules))
		}
		access.channels[channel.ID] = kept
	}
	access.readers = sync.OnceValue(access.whoReads)
	return version, access, nil
}

func (s *spaceAccess) member(userID string) (*memberAccess, bool) {
	held, ok := s.members[userID]
	if !ok {
		return nil, false
	}
	member := &memberAccess{userID: userID, owner: held.owner, everyoneRoleID: s.everyoneRoleID, roleIDs: held.roleIDs, space: s}
	for _, roleID := range held.roleIDs {
		member.highest = max(member.highest, s.positions[roleID])
	}
	timedOut := !held.owner && held.timedOutUntil != nil && held.timedOutUntil.After(time.Now())
	member.base = permits{person: userID, chain: []string{"space:" + s.id}, rules: s.rules,
		facts: permit.Facts{Member: true, Owner: held.owner, Roles: held.roleIDs, OnlyLook: timedOut}}
	return member, true
}

// in is what the person may do in one channel, direct message or group.
func (a *memberAccess) in(channel channelAccess) permits {
	out := a.base
	out.chain, out.rules = channel.chain, channel.rules
	out.facts.Frozen = channel.archived || channel.left
	out.facts.Private, out.facts.Listed = !rolesApply(channel.audience), channel.people[a.userID]
	return out
}

func (s *spaceAccess) whoReads() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for channelID, channel := range s.channels {
		if rolesApply(channel.audience) {
			out[channelID] = map[string]bool{}
		}
	}
	for userID := range s.members {
		member, _ := s.member(userID)
		for channelID, readers := range out {
			if member.in(s.channels[channelID]).Has(PermissionMessagesRead) {
				readers[userID] = true
			}
		}
	}
	return out
}

func channelReadersTx(ctx context.Context, tx *sql.Tx, spaceID string) (map[string]map[string]bool, error) {
	access, err := spaceAccessTx(ctx, tx, spaceID)
	if errors.Is(err, ErrSpaceNotFound) {
		return map[string]map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	return access.readers(), nil
}
