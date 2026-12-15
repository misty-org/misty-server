package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type SpaceAgent struct {
	SpaceID         string          `json:"space_id"`
	SpaceName       string          `json:"space_name"`
	ProjectID       string          `json:"project_id"`
	AgentID         string          `json:"agent_id"`
	AgentName       string          `json:"agent_name"`
	OwnerKind       string          `json:"owner_kind"`
	CreatedByUserID string          `json:"created_by_user_id"`
	CreatedByName   string          `json:"created_by_name"`
	OwnerUserID     string          `json:"owner_user_id"` // Empty for old clients.
	OwnerName       string          `json:"owner_name"`
	AddedAt         time.Time       `json:"added_at"`
	Visibility      string          `json:"visibility"`
	Role            string          `json:"role"`
	Description     string          `json:"description"`
	Instructions    string          `json:"instructions"`
	Icon            string          `json:"icon"`
	Avatar          json.RawMessage `json:"avatar"`
	EngineID        string          `json:"engine_id"`
	EngineModel     string          `json:"engine_model"`
	ReasoningEffort string          `json:"reasoning_effort"`
	Origin          string          `json:"origin"`
	Revision        int64           `json:"revision"`
	UpdatedAt       time.Time       `json:"updated_at"`
	UpdatedByUserID string          `json:"updated_by_user_id,omitempty"`
	Skills          []string        `json:"skills"`
	Plugins         []string        `json:"plugins"`
	MCPServers      []string        `json:"mcp_servers"`
	Connectors      []string        `json:"connectors"`
	CanEdit         bool            `json:"can_edit"`
	AllowWake       bool            `json:"allow_wake"`
	ProjectMember   bool            `json:"project_member"`
	Main            bool            `json:"main"`
}

type SpaceAgentDefinition struct {
	ProjectID       string          `json:"project_id"`
	Name            string          `json:"name"`
	Role            string          `json:"role"`
	Description     string          `json:"description"`
	Instructions    string          `json:"instructions"`
	Icon            string          `json:"icon"`
	Avatar          json.RawMessage `json:"avatar,omitempty"`
	EngineID        string          `json:"engine_id"`
	EngineModel     string          `json:"engine_model"`
	ReasoningEffort string          `json:"reasoning_effort"`
	Origin          string          `json:"origin"`
	Revision        int64           `json:"revision"`
	Skills          []string        `json:"skills"`
	Plugins         []string        `json:"plugins"`
	MCPServers      []string        `json:"mcp_servers"`
	Connectors      []string        `json:"connectors"`
}

const spaceAgentColumns = `m.space_id,s.name,COALESCE(m.project_id,''),m.agent_id,m.agent_name,COALESCE(m.owner_user_id,''),COALESCE(u.username,''),m.added_at,m.visibility,
	m.role,m.description,m.instructions,m.icon,m.avatar,m.engine_id,m.engine_model,m.reasoning_effort,m.origin,
	m.revision,m.updated_at,COALESCE(m.updated_by_user_id,''),m.skills,m.plugins,m.mcp_servers,m.connectors,m.allow_wake,
	EXISTS(SELECT 1 FROM space_conversations mc WHERE mc.space_id=m.space_id AND mc.agent_id=m.agent_id AND mc.is_orchestrator)`

const spaceAgentJoins = ` FROM space_agents m
	JOIN spaces s ON s.id=m.space_id AND s.lifecycle_state='active'
	LEFT JOIN users u ON u.id=m.owner_user_id`

func scanSpaceAgent(row interface{ Scan(...any) error }, out *SpaceAgent) error {
	var avatar, skills, plugins, servers, connectors []byte
	if err := row.Scan(&out.SpaceID, &out.SpaceName, &out.ProjectID, &out.AgentID, &out.AgentName, &out.CreatedByUserID, &out.CreatedByName, &out.AddedAt, &out.Visibility,
		&out.Role, &out.Description, &out.Instructions, &out.Icon, &avatar, &out.EngineID, &out.EngineModel,
		&out.ReasoningEffort, &out.Origin, &out.Revision, &out.UpdatedAt, &out.UpdatedByUserID, &skills, &plugins, &servers, &connectors, &out.AllowWake, &out.Main); err != nil {
		return err
	}
	out.OwnerKind = "space"
	out.Avatar = json.RawMessage(avatar)
	for _, kit := range []struct {
		raw []byte
		out *[]string
	}{{skills, &out.Skills}, {plugins, &out.Plugins}, {servers, &out.MCPServers}, {connectors, &out.Connectors}} {
		*kit.out = []string{}
		if err := json.Unmarshal(kit.raw, kit.out); err != nil {
			return err
		}
	}
	return nil
}

const (
	maxSpaceAgentIDLength           = 200
	maxSpaceAgentNameLength         = 80
	maxSpaceAgentRoleLength         = 160
	maxSpaceAgentDescriptionLength  = 2000
	maxSpaceAgentInstructionsLength = 100000
	maxSpaceAgentIconLength         = 128
	maxSpaceAgentAvatarBytes        = 4096
	maxSpaceAgentModelLength        = 200
	maxSpaceAgentEffortLength       = 32
	maxSpaceAgentOriginLength       = 200
	MaxSpaceAgentBodyBytes          = 1 << 20
)

const (
	maxSpaceAgentKitItems     = 100
	maxSpaceAgentKitItemRunes = 200
)

var (
	spaceAgentEnginePattern = regexp.MustCompile(`^[a-z0-9_-]{0,40}$`)
)

func normalizeSpaceAgentKit(items []string) ([]string, bool) {
	out := []string{}
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		if !runesAtMost(item, maxSpaceAgentKitItemRunes) || strings.ContainsAny(item, "\x00\n\r") {
			return nil, false
		}
		seen[item] = true
		out = append(out, item)
	}
	return out, len(out) <= maxSpaceAgentKitItems
}

func kitJSON(items []string) string {
	raw, _ := json.Marshal(items)
	return string(raw)
}

func runesAtMost(value string, most int) bool { return utf8.RuneCountInString(value) <= most }

func normalizeSpaceAgentDefinition(def SpaceAgentDefinition) (SpaceAgentDefinition, error) {
	def.Name = strings.TrimSpace(def.Name)
	def.Role = strings.TrimSpace(def.Role)
	def.EngineID = strings.TrimSpace(def.EngineID)
	def.EngineModel = ""
	def.ReasoningEffort = ""
	def.Origin = strings.TrimSpace(def.Origin)
	if def.Name == "" || !runesAtMost(def.Name, maxSpaceAgentNameLength) ||
		!runesAtMost(def.Role, maxSpaceAgentRoleLength) ||
		!runesAtMost(def.Description, maxSpaceAgentDescriptionLength) ||
		!runesAtMost(def.Instructions, maxSpaceAgentInstructionsLength) ||
		!runesAtMost(def.Icon, maxSpaceAgentIconLength) ||
		!runesAtMost(def.EngineModel, maxSpaceAgentModelLength) ||
		!runesAtMost(def.ReasoningEffort, maxSpaceAgentEffortLength) ||
		!runesAtMost(def.Origin, maxSpaceAgentOriginLength) ||
		!spaceAgentEnginePattern.MatchString(def.EngineID) ||
		def.Revision < 0 {
		return def, ErrSpaceInvalid
	}
	for _, kit := range []*[]string{&def.Skills, &def.Plugins, &def.MCPServers, &def.Connectors} {
		items, ok := normalizeSpaceAgentKit(*kit)
		if !ok {
			return def, ErrSpaceInvalid
		}
		*kit = items
	}
	if len(def.Avatar) == 0 || string(def.Avatar) == "null" {
		def.Avatar = json.RawMessage(`{}`)
	}
	if len(def.Avatar) > maxSpaceAgentAvatarBytes {
		return def, ErrSpaceInvalid
	}
	var avatar map[string]json.RawMessage
	if err := json.Unmarshal(def.Avatar, &avatar); err != nil || avatar == nil {
		return def, ErrSpaceInvalid
	}
	if raw, found := avatar["portrait"]; found {
		var id string
		if json.Unmarshal(raw, &id) != nil || string(raw) == "null" || !validPortrait(id) {
			return def, ErrSpaceInvalid
		}
	}
	for _, value := range avatar {
		trimmed := strings.TrimSpace(string(value))
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			return def, ErrSpaceInvalid
		}
	}
	return def, nil
}

func canMakeSpaceAgent(access *memberAccess) bool {
	return access.owner || access.base.Has(PermissionAgentsMake)
}

func canEditSpaceAgent(access *memberAccess) bool {
	return access.owner || access.base.Has(PermissionAdministrator) || access.base.Has(PermissionChannelsManage)
}

func agentProjectRoleTx(ctx context.Context, tx *sql.Tx, projectID, userID string) (string, error) {
	role, err := projectRoleTx(ctx, tx, projectID, userID)
	if errors.Is(err, ErrSpaceNotFound) {
		return "", nil
	}
	return role, err
}

func spaceAgentEventPayload(agent *SpaceAgent) map[string]any {
	return map[string]any{
		"agent_id":   agent.AgentID,
		"revision":   agent.Revision,
		"owner_kind": "space",
		"visibility": agent.Visibility,
	}
}

func (db *Database) PutSpaceAgent(ctx context.Context, userID, spaceID, agentID string, def SpaceAgentDefinition) (*SpaceAgent, error) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" || len(agentID) > maxSpaceAgentIDLength {
		return nil, ErrSpaceInvalid
	}
	def, err := normalizeSpaceAgentDefinition(def)
	if err != nil {
		return nil, err
	}
	out := &SpaceAgent{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return putSpaceAgentTx(ctx, tx, userID, spaceID, agentID, def, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func putSpaceAgentTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string, def SpaceAgentDefinition, out *SpaceAgent) error {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return err
	}
	var privateViewer, visibility, projectID string
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(private_viewer_id,''),visibility,revision,COALESCE(project_id,'') FROM space_agents WHERE space_id=$1 AND agent_id=$2 FOR UPDATE`, spaceID, agentID).Scan(&privateViewer, &visibility, &revision, &projectID)
	event := "agent.updated"
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if def.Revision != 0 {
			return ErrSpaceNotFound
		}
		if !canMakeSpaceAgent(access) {
			return ErrSpaceForbidden
		}
		if def.ProjectID != "" {
			m, err := projectMemberTx(ctx, tx, def.ProjectID, userID)
			if err != nil {
				return hiddenAsNotFound(err)
			}
			if m.spaceID != spaceID {
				return ErrSpaceNotFound
			}
		}
		if err := requireSpaceAgentRoomTx(ctx, tx, spaceID, agentID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO space_agents(space_id,agent_id,owner_user_id,agent_name,role,description,instructions,icon,avatar,
				engine_id,engine_model,reasoning_effort,origin,revision,updated_at,updated_by_user_id,skills,plugins,mcp_servers,connectors,project_id,visibility)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,1,NOW(),$3,$14,$15,$16,$17,NULLIF($18,''),'public')
				ON CONFLICT (space_id,agent_id) DO NOTHING`,
			spaceID, agentID, userID, def.Name, def.Role, def.Description, def.Instructions, def.Icon, string(def.Avatar),
			def.EngineID, def.EngineModel, def.ReasoningEffort, def.Origin,
			kitJSON(def.Skills), kitJSON(def.Plugins), kitJSON(def.MCPServers), kitJSON(def.Connectors), def.ProjectID)
		if err != nil {
			return err
		}
		if added, err := result.RowsAffected(); err != nil || added == 0 {
			if err == nil {
				err = ErrSpaceConflict
			}
			return err
		}
		event = "agent.added"
	case err != nil:
		return err
	default:
		if visibility == VisibilityPrivate && privateViewer != userID {
			return ErrSpaceNotFound
		}
		if !canEditSpaceAgent(access) {
			return ErrSpaceForbidden
		}
		if projectID != "" {
			m, err := projectMemberTx(ctx, tx, projectID, userID)
			if err != nil {
				return hiddenAsNotFound(err)
			}
			if m.spaceID != spaceID {
				return ErrSpaceNotFound
			}
		}
		if def.Revision != revision {
			return ErrSpaceConflict
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_agents SET agent_name=$3,role=$4,description=$5,instructions=$6,icon=$7,avatar=$8,
				engine_id=$9,engine_model=$10,reasoning_effort=$11,origin=$12,revision=revision+1,updated_at=NOW(),updated_by_user_id=$13,
				skills=$14,plugins=$15,mcp_servers=$16,connectors=$17
				WHERE space_id=$1 AND agent_id=$2`,
			spaceID, agentID, def.Name, def.Role, def.Description, def.Instructions, def.Icon, string(def.Avatar),
			def.EngineID, def.EngineModel, def.ReasoningEffort, def.Origin, userID,
			kitJSON(def.Skills), kitJSON(def.Plugins), kitJSON(def.MCPServers), kitJSON(def.Connectors)); err != nil {
			return err
		}
	}
	if err := scanSpaceAgent(tx.QueryRowContext(ctx, `SELECT `+spaceAgentColumns+spaceAgentJoins+` WHERE m.space_id=$1 AND m.agent_id=$2`, spaceID, agentID), out); err != nil {
		return err
	}
	out.CanEdit = canEditSpaceAgent(access)
	if out.ProjectMember, err = agentProjectMemberTx(ctx, tx, userID, out.ProjectID); err != nil {
		return err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, event, agentID, spaceAgentEventPayload(out))
	return err
}

func (db *Database) RemoveSpaceAgent(ctx context.Context, userID, spaceID, agentID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var privateViewer, visibility string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(private_viewer_id,''),visibility FROM space_agents WHERE space_id=$1 AND agent_id=$2 FOR UPDATE`, spaceID, agentID).Scan(&privateViewer, &visibility)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if visibility == VisibilityPrivate && privateViewer != userID {
			return ErrSpaceNotFound
		}
		if !canEditSpaceAgent(access) {
			return ErrSpaceForbidden
		}
		if main, err := mainAgentTx(ctx, tx, spaceID, agentID); err != nil || main {
			if err == nil {
				err = ErrSpaceForbidden
			}
			return err
		}
		return removeAgentTx(ctx, tx, spaceID, userID, agentID, visibility)
	})
}

func removeAgentTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, agentID, visibility string) error {
	// The deletion trigger detaches all audiences and retires execution.
	ids, err := idsTx(ctx, tx, `SELECT id FROM space_conversations WHERE space_id=$1 AND agent_id=$2 ORDER BY id`, spaceID, agentID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_agents WHERE space_id=$1 AND agent_id=$2`, spaceID, agentID); err != nil {
		return err
	}
	for _, id := range ids {
		if err := recordConversationUpdatedTx(ctx, tx, spaceID, actorID, id); err != nil {
			return err
		}
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "agent.removed", agentID, map[string]any{
		"agent_id": agentID, "owner_kind": "space", "visibility": visibility,
	})
	return err
}

const maxListedSpaceAgents = 2000

func (db *Database) SpaceAgents(ctx context.Context, userID, spaceID string) ([]SpaceAgent, error) {
	items := []SpaceAgent{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if spaceID != "" {
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceAgentColumns+spaceAgentJoins+`
			JOIN space_members viewer ON viewer.space_id=m.space_id AND viewer.user_id=$1
			WHERE ($2='' OR m.space_id=$2) AND (m.visibility='public' OR m.private_viewer_id=$1)
			ORDER BY s.name,m.agent_name,m.agent_id LIMIT $3`, userID, spaceID, maxListedSpaceAgents)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceAgent
			if err := scanSpaceAgent(rows, &item); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		iterated := rows.Err()
		if err := rows.Close(); err != nil {
			return err
		}
		if iterated != nil {
			return iterated
		}
		accessBySpace := map[string]*memberAccess{}
		memberOf := map[string]bool{}
		for index := range items {
			sid := items[index].SpaceID
			access, ok := accessBySpace[sid]
			if !ok {
				if access, err = memberAccessTx(ctx, tx, sid, userID); err != nil {
					return err
				}
				accessBySpace[sid] = access
			}
			items[index].CanEdit = canEditSpaceAgent(access)
			projectID := items[index].ProjectID
			member, ok := memberOf[projectID]
			if !ok {
				if member, err = agentProjectMemberTx(ctx, tx, userID, projectID); err != nil {
					return err
				}
				memberOf[projectID] = member
			}
			items[index].CanEdit = items[index].CanEdit && member
			items[index].ProjectMember = member
		}
		return nil
	})
	return items, err
}

func agentVisibleTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) (bool, error) {
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agents a
		JOIN space_members sm ON sm.space_id=a.space_id AND sm.user_id=$3
		WHERE a.space_id=$1 AND a.agent_id=$2 AND (a.visibility='public' OR a.private_viewer_id=$3))`, spaceID, agentID, userID).Scan(&visible)
	return visible, err
}
