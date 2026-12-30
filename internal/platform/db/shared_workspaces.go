package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

// SharedWorkspaceEvent tells everyone in a Space that one of its shared workspaces changed.
const SharedWorkspaceEvent = "shared_workspace"

var (
	ErrSharedNotReady  = errors.New("joining this shared workspace isn't finished")
	ErrSharedTurnOver  = errors.New("this turn isn't running here anymore")
	ErrSharedConflict  = errors.New("this id or branch is taken")
	ErrSharedQueueFull = errors.New("the queue is full")
)

const (
	maxSharedSetupSteps = 20
	maxSharedStepWords  = 64
	maxSharedChats      = 50
	maxSharedTurns      = 2000
)

type SharedStep struct {
	Argv []string `json:"argv"`
}

type SharedMember struct {
	UserID               string `json:"user_id"`
	DeviceID             string `json:"device_id"`
	DeviceName           string `json:"device_name"`
	ProjectReady         bool   `json:"project_ready"`
	SetupVersion         int    `json:"setup_version"`
	AgentReady           bool   `json:"agent_ready"`
	Ready                bool   `json:"ready"`
	Online               bool   `json:"online"`
	AllowTeammateAnswers bool   `json:"allow_teammate_answers"`
}

type SharedWorkspace struct {
	ID            string         `json:"id"`
	SpaceID       string         `json:"space_id"`
	Name          string         `json:"name"`
	RepoURL       string         `json:"repo_url"`
	BaseBranch    string         `json:"base_branch"`
	Branch        string         `json:"branch"`
	Setup         []SharedStep   `json:"setup"`
	SetupVersion  int            `json:"setup_version"`
	EngineID      string         `json:"engine_id"`
	CreatedBy     string         `json:"created_by"`
	AccessScope   string         `json:"access_scope"`
	OwnerTeamID   string         `json:"owner_team_id,omitempty"`
	TeamIDs       []string       `json:"team_ids"`
	State         string         `json:"state"`
	StopReason    string         `json:"stop_reason"`
	StoppedByTurn string         `json:"stopped_by_turn"`
	Running       bool           `json:"running"`
	CreatedAt     time.Time      `json:"created_at"`
	ArchivedAt    *time.Time     `json:"archived_at,omitempty"`
	Members       []SharedMember `json:"members"`
	// Online are the people who joined and have Misty open on any device.
	Online []string `json:"online"`
}

type SharedChat struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// SharedChatInput is one of the creator's own chats, as everyone in the workspace will see it.
type SharedChatInput struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Turns []struct {
		ID        string          `json:"id"`
		Text      string          `json:"text"`
		Document  json.RawMessage `json:"document"`
		CreatedAt time.Time       `json:"created_at"`
	} `json:"turns"`
}

type NewSharedWorkspace struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	RepoURL     string            `json:"repo_url"`
	BaseBranch  string            `json:"base_branch"`
	Branch      string            `json:"branch"`
	Setup       []SharedStep      `json:"setup"`
	EngineID    string            `json:"engine_id"`
	AccessScope string            `json:"access_scope,omitempty"`
	TeamIDs     []string          `json:"team_ids,omitempty"`
	Chats       []SharedChatInput `json:"chats"`
}

type SharedWorkspaceChange struct {
	Name     *string       `json:"name"`
	Setup    *[]SharedStep `json:"setup"`
	EngineID *string       `json:"engine_id"`
	Archived *bool         `json:"archived"`
	State    *string       `json:"state"`
}

type SharedProgress struct {
	DeviceID     string `json:"device_id"`
	ProjectReady bool   `json:"project_ready"`
	SetupVersion int    `json:"setup_version"`
	AgentReady   bool   `json:"agent_ready"`
}

var (
	sharedIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	sharedEnginePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	sharedBranchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	sharedSSHPattern    = regexp.MustCompile(`^[A-Za-z0-9_.-]+@[A-Za-z0-9.-]+:[^\s]+$`)
)

func validSharedBranch(name string) bool {
	return sharedBranchPattern.MatchString(name) && !strings.Contains(name, "..") && !strings.Contains(name, "//") &&
		!strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".") && !strings.HasSuffix(name, ".lock")
}

// validSharedRepo refuses an address with a password or a token in it, since everyone in the Space reads it.
func validSharedRepo(address string) bool {
	if len(address) > 2048 || strings.ContainsAny(address, " \t\r\n") {
		return false
	}
	if sharedSSHPattern.MatchString(address) {
		return true
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return parsed.User == nil
	case "ssh":
		if parsed.User == nil {
			return true
		}
		_, secret := parsed.User.Password()
		return !secret
	default:
		return false
	}
}

func validSharedSetup(steps []SharedStep) bool {
	if len(steps) > maxSharedSetupSteps {
		return false
	}
	for _, step := range steps {
		if len(step.Argv) == 0 || len(step.Argv) > maxSharedStepWords || strings.TrimSpace(step.Argv[0]) == "" {
			return false
		}
		for _, word := range step.Argv {
			if len(word) > 1024 || strings.ContainsAny(word, "\x00\r\n") {
				return false
			}
		}
	}
	return true
}

func sharedName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return "", ErrSpaceInvalid
	}
	if !wordfilter.Allows(name) {
		return "", ErrContentNotAllowed
	}
	return name, nil
}

// sharedTitle is a chat's title. One from somebody's own chat may be longer than what fits here.
func sharedTitle(title string) string {
	runes := []rune(strings.TrimSpace(title))
	return string(runes[:min(len(runes), 200)])
}

// sharedMemberTx answers people outside a Space as if nothing were there.
func sharedMemberTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	_, err := requireSpaceMemberTx(ctx, tx, spaceID, userID)
	if errors.Is(err, ErrSpaceForbidden) {
		return ErrSpaceNotFound
	}
	return err
}

const sharedWorkspaceSQL = `SELECT w.id,w.space_id,w.name,w.repo_url,w.base_branch,w.branch,w.setup,w.setup_version,w.engine_id,COALESCE(w.created_by,''),
	w.access_scope,COALESCE(w.owner_team_id,''),
	ARRAY(SELECT wt.team_id FROM space_shared_workspace_teams wt WHERE wt.workspace_id=w.id ORDER BY wt.created_at,wt.team_id),
	w.state,w.stop_reason,w.stopped_by_turn,EXISTS(SELECT 1 FROM space_shared_turns t WHERE t.workspace_id=w.id AND t.state='running'),
	w.created_at,w.archived_at,
	COALESCE((SELECT jsonb_agg(jsonb_build_object('user_id',m.user_id,'device_id',m.device_id,'device_name',COALESCE(d.name,''),
		'project_ready',m.project_ready,'setup_version',m.setup_version,'agent_ready',m.agent_ready,'ready',` + sharedReadySQL + `,
		'online',` + sharedOnlineSQL + `,'allow_teammate_answers',m.allow_teammate_answers) ORDER BY m.joined_at,m.user_id)
		FROM space_shared_members m LEFT JOIN account_devices d ON d.user_id=m.user_id AND d.device_id=m.device_id WHERE m.workspace_id=w.id),'[]'::jsonb),
	ARRAY(SELECT m.user_id FROM space_shared_members m WHERE m.workspace_id=w.id
		AND EXISTS(SELECT 1 FROM device_presence p WHERE p.user_id=m.user_id) ORDER BY m.user_id)
	FROM space_shared_workspaces w`

const (
	// sharedReadySQL holds when somebody can take turns: every step of the list is done, on a computer that is still theirs.
	sharedReadySQL = `(d.device_id IS NOT NULL AND d.revoked_at IS NULL AND d.confirmed_at IS NOT NULL
		AND m.project_ready AND m.agent_ready AND m.setup_version=w.setup_version)`
	sharedOnlineSQL = `EXISTS(SELECT 1 FROM device_presence p WHERE p.user_id=m.user_id AND p.device_id=m.device_id AND p.role='host')`
)

func scanSharedWorkspace(row interface{ Scan(...any) error }) (SharedWorkspace, error) {
	var out SharedWorkspace
	var setup, members []byte
	err := row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.RepoURL, &out.BaseBranch, &out.Branch, &setup, &out.SetupVersion, &out.EngineID, &out.CreatedBy,
		&out.AccessScope, &out.OwnerTeamID, pq.Array(&out.TeamIDs),
		&out.State, &out.StopReason, &out.StoppedByTurn, &out.Running, &out.CreatedAt, &out.ArchivedAt, &members, pq.Array(&out.Online))
	if err != nil {
		return out, err
	}
	if out.TeamIDs == nil {
		out.TeamIDs = []string{}
	}
	return out, errors.Join(json.Unmarshal(setup, &out.Setup), json.Unmarshal(members, &out.Members))
}

func sharedWorkspaceTx(ctx context.Context, tx *sql.Tx, spaceID, id string) (*SharedWorkspace, error) {
	out, err := scanSharedWorkspace(tx.QueryRowContext(ctx, sharedWorkspaceSQL+` WHERE w.id=$1 AND w.space_id=$2`, id, spaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return &out, err
}

func (db *Database) SharedWorkspaces(ctx context.Context, userID, spaceID string) ([]SharedWorkspace, error) {
	out := []SharedWorkspace{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			item, err := scanSharedWorkspace(rows)
			out = append(out, item)
			return err
		}, sharedWorkspaceSQL+` WHERE w.space_id=$1 AND misty_sees_shared_workspace(w.id,$2) AND NOT misty_run_hides('workspace',w.id,$2) ORDER BY w.created_at,w.id`, spaceID, userID); err != nil {
			return err
		}
		ids := make([]string, 0, len(out))
		for _, item := range out {
			ids = append(ids, item.ID)
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "workspace", ids)
	})
	return out, err
}

func (db *Database) SharedWorkspace(ctx context.Context, userID, spaceID, id string) (*SharedWorkspace, error) {
	var out *SharedWorkspace
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSharedWorkspaceAccessTx(ctx, tx, spaceID, id, userID); err != nil {
			return err
		}
		var err error
		out, err = sharedWorkspaceTx(ctx, tx, spaceID, id)
		return err
	})
	return out, err
}

// CreateSharedWorkspace makes one, with the chats its creator chose to share. Asking again with the same id gives back the same one.
func (db *Database) CreateSharedWorkspace(ctx context.Context, userID, spaceID string, in NewSharedWorkspace) (*SharedWorkspace, error) {
	name, err := sharedName(in.Name)
	if err != nil {
		return nil, err
	}
	accessScope := strings.TrimSpace(in.AccessScope)
	if accessScope == "" {
		if len(in.TeamIDs) > 0 {
			accessScope = SharedAccessScopeRestricted
		} else {
			accessScope = SharedAccessScopeSpace
		}
	}
	if !validSharedAccessScope(accessScope) {
		return nil, ErrSpaceInvalid
	}
	turns := 0
	for _, chat := range in.Chats {
		turns += len(chat.Turns)
	}
	if !sharedIDPattern.MatchString(in.ID) || !validSharedRepo(in.RepoURL) || !validSharedBranch(in.BaseBranch) || !validSharedBranch(in.Branch) ||
		!strings.HasPrefix(in.Branch, "misty/shared/") || in.Branch == in.BaseBranch || !validSharedSetup(in.Setup) ||
		!sharedEnginePattern.MatchString(in.EngineID) || len(in.Chats) > maxSharedChats || turns > maxSharedTurns {
		return nil, ErrSpaceInvalid
	}
	setup, err := json.Marshal(append([]SharedStep{}, in.Setup...))
	if err != nil {
		return nil, err
	}
	var out *SharedWorkspace
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		validTeams, err := validateSharedTeamListTx(ctx, tx, userID, spaceID, in.TeamIDs)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspaces(id,space_id,name,repo_url,base_branch,branch,setup,engine_id,created_by,access_scope)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, in.ID, spaceID, name, in.RepoURL, in.BaseBranch, in.Branch, setup, in.EngineID, userID, accessScope)
		if err != nil {
			return err
		}
		made, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if made == 0 {
			known, err := sharedWorkspaceTx(ctx, tx, spaceID, in.ID)
			if errors.Is(err, ErrSpaceNotFound) || (err == nil && known.CreatedBy != userID) {
				return ErrSharedConflict
			}
			out = known
			return err
		}
		if accessScope == SharedAccessScopeRestricted {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_members(workspace_id,space_id,user_id,added_by)
				VALUES($1,$2,$3,$3) ON CONFLICT(workspace_id,user_id) DO NOTHING`, in.ID, spaceID, userID); err != nil {
				return err
			}
		}
		for _, teamID := range validTeams {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_teams(workspace_id,team_id,added_by)
				VALUES($1,$2,$3) ON CONFLICT(workspace_id,team_id) DO NOTHING`, in.ID, teamID, userID); err != nil {
				return err
			}
		}
		held := &sharedHeld{ID: in.ID, SpaceID: spaceID, AccessScope: accessScope}
		for _, chat := range in.Chats {
			if err := held.importChatTx(ctx, tx, userID, chat); err != nil {
				return err
			}
		}
		if err := held.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedWorkspaceTx(ctx, tx, spaceID, in.ID)
		return err
	})
	return out, err
}

func (w *sharedHeld) importChatTx(ctx context.Context, tx *sql.Tx, userID string, chat SharedChatInput) error {
	if !sharedIDPattern.MatchString(chat.ID) {
		return ErrSpaceInvalid
	}
	if err := insertedTx(ctx, tx, `INSERT INTO space_shared_chats(id,workspace_id,title,created_by) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
		chat.ID, w.ID, sharedTitle(chat.Title), userID); err != nil {
		return err
	}
	for _, turn := range chat.Turns {
		if !sharedIDPattern.MatchString(turn.ID) || len(turn.Text) > maxSharedMessage || !validSharedDocument(turn.Document) {
			return ErrSpaceInvalid
		}
		change, err := w.changeTx(ctx, tx)
		if err != nil {
			return err
		}
		at := turn.CreatedAt
		if at.IsZero() || at.After(time.Now()) {
			at = time.Now()
		}
		if err := insertedTx(ctx, tx, `INSERT INTO space_shared_turns(id,workspace_id,chat_id,user_id,body,state,document,change,created_at,started_at,finished_at)
			VALUES($1,$2,$3,$4,$5,'done',$6,$7,$8,$8,$8) ON CONFLICT DO NOTHING`, turn.ID, w.ID, chat.ID, userID, turn.Text, documentOrNull(turn.Document),
			change, at); err != nil {
			return err
		}
	}
	return nil
}

// insertedTx runs an insert that must add its row.
func insertedTx(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if made, err := result.RowsAffected(); err != nil || made > 0 {
		return err
	}
	return ErrSharedConflict
}
