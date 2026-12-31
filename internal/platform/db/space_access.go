package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/spaces"
)

// spaceAccess is everything that decides who may do what in one Space: its people, their roles, and its channels. It is kept
// in memory with the version it was read at. Every check asks the database for the version, in the same transaction as what it
// guards, so a change counts at once on every copy of the server.
type spaceAccess struct {
	everyoneRoleID string
	roles          map[string]spaces.Role
	members        map[string]memberRoles
	channels       map[string]channelAccess
}

type memberRoles struct {
	owner         bool
	roleIDs       []string
	timedOutUntil *time.Time
}

type channelAccess struct {
	kind               string
	audience           string
	left               bool
	archived           bool
	people             map[string]bool
	categoryOverwrites []spaces.Overwrite
	overwrites         []spaces.Overwrite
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

// One statement reads it all, so it can't mix what was there before and after a change.
func readSpaceAccessTx(ctx context.Context, tx *sql.Tx, spaceID string) (int64, *spaceAccess, error) {
	var version int64
	var roles, members, channels []byte
	err := tx.QueryRowContext(ctx, `SELECT s.access_version,
		COALESCE((SELECT json_agg(json_build_object('id',r.id,'position',r.position,'permissions',r.permissions,'default',r.is_default))
			FROM space_roles r WHERE r.space_id=s.id),'[]'),
		COALESCE((SELECT json_agg(json_build_object('user',m.user_id,'owner',m.role='owner','timed_out_until',m.timed_out_until,'roles',ARRAY(
			SELECT mr.role_id FROM space_member_roles mr WHERE mr.space_id=m.space_id AND mr.user_id=m.user_id)))
			FROM space_members m WHERE m.space_id=s.id),'[]'),
		COALESCE((SELECT json_agg(json_build_object('id',c.id,'kind',c.kind,'audience',c.audience,'left',c.left_at IS NOT NULL,'archived',c.archived_at IS NOT NULL,
			'people',ARRAY(SELECT cm.user_id FROM space_conversation_members cm WHERE cm.conversation_id=c.id),
			'category_overwrites',(SELECT json_agg(json_build_object('role',co.role_id,'user',co.user_id,'allow',co.allow,'deny',co.deny)
				ORDER BY co.user_id IS NOT NULL,(SELECT r.position FROM space_roles r WHERE r.id=co.role_id),co.role_id,co.user_id)
				FROM space_category_permissions co WHERE co.category_id=c.category_id),
			'overwrites',(SELECT json_agg(json_build_object('role',o.role_id,'user',o.user_id,'allow',o.allow,'deny',o.deny)
				ORDER BY o.user_id IS NOT NULL,(SELECT r.position FROM space_roles r WHERE r.id=o.role_id),o.role_id,o.user_id)
				FROM permissions o WHERE o.conversation_id=c.id)))
			FROM space_conversations c WHERE c.space_id=s.id),'[]')
		FROM spaces s WHERE s.id=$1`, spaceID).Scan(&version, &roles, &members, &channels)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrSpaceNotFound
	}
	if err != nil {
		return 0, nil, err
	}
	var said struct {
		Roles []struct {
			ID          string   `json:"id"`
			Position    int      `json:"position"`
			Permissions []string `json:"permissions"`
			Default     bool     `json:"default"`
		}
		Members []struct {
			User          string     `json:"user"`
			Owner         bool       `json:"owner"`
			TimedOutUntil *time.Time `json:"timed_out_until"`
			Roles         []string   `json:"roles"`
		}
		Channels []struct {
			ID                 string   `json:"id"`
			Kind               string   `json:"kind"`
			Audience           string   `json:"audience"`
			Left               bool     `json:"left"`
			Archived           bool     `json:"archived"`
			People             []string `json:"people"`
			CategoryOverwrites []struct {
				Role  string   `json:"role"`
				User  string   `json:"user"`
				Allow []string `json:"allow"`
				Deny  []string `json:"deny"`
			} `json:"category_overwrites"`
			Overwrites []struct {
				Role  string   `json:"role"`
				User  string   `json:"user"`
				Allow []string `json:"allow"`
				Deny  []string `json:"deny"`
			} `json:"overwrites"`
		}
	}
	if err := errors.Join(json.Unmarshal(roles, &said.Roles), json.Unmarshal(members, &said.Members),
		json.Unmarshal(channels, &said.Channels)); err != nil {
		return 0, nil, err
	}
	access := &spaceAccess{roles: map[string]spaces.Role{}, members: map[string]memberRoles{}, channels: map[string]channelAccess{}}
	for _, role := range said.Roles {
		if role.Default {
			access.everyoneRoleID = role.ID
		}
		access.roles[role.ID] = spaces.Role{ID: role.ID, Position: role.Position, Permissions: role.Permissions, IsDefault: role.Default}
	}
	if access.everyoneRoleID == "" {
		access.roles[""] = spaces.Role{IsDefault: true, Permissions: spaces.DefaultEveryonePermissions()}
	}
	for _, member := range said.Members {
		access.members[member.User] = memberRoles{owner: member.Owner, roleIDs: member.Roles, timedOutUntil: member.TimedOutUntil}
	}
	for _, channel := range said.Channels {
		kept := channelAccess{kind: channel.Kind, audience: channel.Audience, left: channel.Left, archived: channel.Archived, people: map[string]bool{}}
		for _, person := range channel.People {
			kept.people[person] = true
		}
		for _, overwrite := range channel.CategoryOverwrites {
			kept.categoryOverwrites = append(kept.categoryOverwrites, spaces.Overwrite{RoleID: overwrite.Role, UserID: overwrite.User, Allow: overwrite.Allow, Deny: overwrite.Deny})
		}
		for _, overwrite := range channel.Overwrites {
			kept.overwrites = append(kept.overwrites, spaces.Overwrite{RoleID: overwrite.Role, UserID: overwrite.User, Allow: overwrite.Allow, Deny: overwrite.Deny})
		}
		access.channels[channel.ID] = kept
	}
	return version, access, nil
}

func (s *spaceAccess) member(userID string) (*memberAccess, bool) {
	held, ok := s.members[userID]
	if !ok {
		return nil, false
	}
	roles := []spaces.Role{s.roles[s.everyoneRoleID]}
	for _, roleID := range held.roleIDs {
		if role, ok := s.roles[roleID]; ok {
			roles = append(roles, role)
		}
	}
	member := &memberAccess{userID: userID, owner: held.owner, everyoneRoleID: s.everyoneRoleID, roleIDs: held.roleIDs,
		highest: spaces.HighestPosition(roles), timedOutUntil: held.timedOutUntil, space: s}
	if held.owner {
		member.base = spaces.OwnerPermissions()
	} else {
		member.base = spaces.BasePermissions(roles)
		if member.isTimedOut() {
			stripTimedOutPermissions(member.base)
		}
	}
	return member, true
}

func stripTimedOutPermissions(perms spaces.PermissionSet) {
	delete(perms, PermissionMessagesWrite)
	delete(perms, PermissionMessagesReact)
	delete(perms, PermissionMessagesPin)
	delete(perms, PermissionThreadsCreate)
	delete(perms, PermissionAttachmentUpload)
	delete(perms, PermissionVoiceConnect)
	delete(perms, PermissionVoiceSpeak)
	delete(perms, PermissionVoiceVideo)
	delete(perms, PermissionVoiceScreen)
	delete(perms, PermissionDirectStart)
}

func (a *memberAccess) channel(overwrites []spaces.Overwrite) spaces.PermissionSet {
	return spaces.ChannelPermissions(a.base, a.everyoneRoleID, a.roleIDs, a.userID, overwrites)
}

func (a *memberAccess) channelFor(channel channelAccess) spaces.PermissionSet {
	base := a.base
	if len(channel.categoryOverwrites) > 0 {
		base = spaces.ChannelPermissions(base, a.everyoneRoleID, a.roleIDs, a.userID, channel.categoryOverwrites)
	}
	perms := spaces.ChannelPermissions(base, a.everyoneRoleID, a.roleIDs, a.userID, channel.overwrites)
	if channel.archived {
		delete(perms, PermissionMessagesWrite)
		delete(perms, PermissionMessagesReact)
		delete(perms, PermissionMessagesPin)
		delete(perms, PermissionThreadsCreate)
		delete(perms, PermissionAttachmentUpload)
	}
	if a.isTimedOut() {
		stripTimedOutPermissions(perms)
	}
	return perms
}

// readers says who may read each channel that is open to the whole Space.
func (s *spaceAccess) readers() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for channelID, channel := range s.channels {
		if rolesApply(channel.audience) {
			out[channelID] = map[string]bool{}
		}
	}
	for userID := range s.members {
		member, _ := s.member(userID)
		for channelID, readers := range out {
			if member.channelFor(s.channels[channelID]).Has(PermissionMessagesRead) {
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
