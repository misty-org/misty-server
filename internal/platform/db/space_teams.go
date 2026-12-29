package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceTeam struct {
	ID                      string `json:"id"`
	SpaceID                 string `json:"space_id"`
	Name                    string `json:"name"`
	Key                     string `json:"key"`
	Description             string `json:"description"`
	RepositoryURL           string `json:"repository_url,omitempty"`
	RepositoryDefaultBranch string `json:"repository_default_branch,omitempty"`
	Position                int    `json:"position"`
	OwnerUserID             string `json:"owner_user_id"`
	// Role is empty for someone who sees an open team without being in it.
	Role        string     `json:"role"`
	Private     bool       `json:"private"`
	IsDefault   bool       `json:"is_default"`
	MemberCount int        `json:"member_count"`
	TaskCount   int        `json:"task_count"`
	DoneCount   int        `json:"done_count"`
	CanManage   bool       `json:"can_manage"`
	Revision    int64      `json:"revision"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type SpaceTeamInput struct {
	Name                    *string `json:"name"`
	Key                     *string `json:"key"`
	Description             *string `json:"description"`
	RepositoryURL           *string `json:"repository_url"`
	RepositoryDefaultBranch *string `json:"repository_default_branch"`
	Position                *int    `json:"position"`
	Private                 *bool   `json:"private"`
	Archived                *bool   `json:"archived"`
	Revision                int64   `json:"revision"`
}

const MaxSpaceTaskBodyBytes = 1 << 20

const maxSpaceTeams = 500

var spaceTeamKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,4}$`)

const spaceTeamColumns = `team.id,team.space_id,team.name,team.key,team.description,team.repository_url,team.repository_default_branch,team.position,
	(SELECT count(*) FROM space_tasks t WHERE t.team_id=team.id AND t.archived_at IS NULL AND t.parent_task_id IS NULL AND t.status<>'canceled'),
	(SELECT count(*) FROM space_tasks t WHERE t.team_id=team.id AND t.archived_at IS NULL AND t.parent_task_id IS NULL AND t.status='done'),
	(SELECT count(*) FROM space_team_members tm WHERE tm.team_id=team.id),team.private,team.is_default,
	COALESCE(team.created_by_user_id,''),team.revision,team.archived_at,team.created_at,team.updated_at`

func scanSpaceTeam(row interface{ Scan(...any) error }, out *SpaceTeam, creator *string) error {
	if err := row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.Key, &out.Description, &out.RepositoryURL, &out.RepositoryDefaultBranch, &out.Position,
		&out.TaskCount, &out.DoneCount, &out.MemberCount, &out.Private, &out.IsDefault, creator, &out.Revision, &out.ArchivedAt, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return err
	}
	out.OwnerUserID = *creator
	return nil
}

func canCreateTeams(access *memberAccess) bool {
	return access.owner || access.base.Has(PermissionTeamsCreate)
}

func canManageTaskContent(access *memberAccess, creatorID, userID string) bool {
	return (creatorID != "" && creatorID == userID) || access.owner || access.base.Has(PermissionTasksManage)
}

// teamRoleTx answers with no role for an open team someone sees but isn't in.
func teamRoleTx(ctx context.Context, tx *sql.Tx, teamID, userID string) (string, error) {
	if err := requireTeamVisibleTx(ctx, tx, userID, teamID); err != nil {
		return "", err
	}
	var role string
	err := tx.QueryRowContext(ctx, `SELECT role FROM space_team_members WHERE team_id=$1 AND user_id=$2`, teamID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// managesTeamTx holds for a team's admins, and for the Space's owner in every team they see.
func managesTeamTx(ctx context.Context, tx *sql.Tx, teamID, userID, role string) (bool, error) {
	if role == TeamRoleAdmin {
		return true, nil
	}
	var owner bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_teams t JOIN spaces s ON s.id=t.space_id
		WHERE t.id=$1 AND s.owner_user_id=$2)`, teamID, userID).Scan(&owner)
	return owner, err
}

func requireTeamAdminTx(ctx context.Context, tx *sql.Tx, teamID, userID string) error {
	role, err := teamRoleTx(ctx, tx, teamID, userID)
	if err != nil {
		return err
	}
	manages, err := managesTeamTx(ctx, tx, teamID, userID, role)
	if err != nil {
		return err
	}
	if !manages {
		return ErrSpaceForbidden
	}
	return nil
}

func normalizeTeamName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return "", ErrSpaceInvalid
	}
	return name, nil
}

func teamKeyFrom(name string) string {
	words := []string{}
	for _, word := range strings.FieldsFunc(strings.ToUpper(name), func(r rune) bool { return r > 127 || (!unicode.IsLetter(r) && !unicode.IsDigit(r)) }) {
		if unicode.IsLetter(rune(word[0])) {
			words = append(words, word)
		}
	}
	key := ""
	switch {
	case len(words) >= 3:
		key = words[0][:1] + words[1][:1] + words[2][:1]
	case len(words) > 0:
		key = words[0]
		if len(key) > 3 {
			key = key[:3]
		}
		if len(key) < 2 && len(words) > 1 {
			key += words[1][:1]
		}
	}
	if !spaceTeamKeyPattern.MatchString(key) {
		return "TSK"
	}
	return key
}

func freeTeamKeyTx(ctx context.Context, tx *sql.Tx, spaceID, base string) (string, error) {
	for n := 0; n < 100; n++ {
		key := base
		if n > 0 {
			suffix := strconv.Itoa(n + 1)
			if len(base)+len(suffix) > 5 {
				key = base[:5-len(suffix)] + suffix
			} else {
				key = base + suffix
			}
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_teams WHERE space_id=$1 AND key=$2)`, spaceID, key).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return key, nil
		}
	}
	return "", ErrSpaceConflict
}

func spaceTeamTx(ctx context.Context, tx *sql.Tx, userID, spaceID, teamID string) (*SpaceTeam, error) {
	out := &SpaceTeam{}
	var creator string
	err := scanSpaceTeam(tx.QueryRowContext(ctx, `SELECT `+spaceTeamColumns+` FROM space_teams team WHERE team.space_id=$1 AND team.id=$2`, spaceID, teamID), out, &creator)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if out.Role, err = teamRoleTx(ctx, tx, teamID, userID); err != nil {
		return nil, err
	}
	out.CanManage, err = managesTeamTx(ctx, tx, teamID, userID, out.Role)
	return out, err
}

func (db *Database) SpaceTeams(ctx context.Context, userID, spaceID string) ([]SpaceTeam, error) {
	items := []SpaceTeam{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceTeamColumns+` FROM space_teams team WHERE team.space_id=$1
			ORDER BY team.archived_at IS NOT NULL,team.position,team.created_at,team.id LIMIT $2`, spaceID, maxSpaceTeams)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTeam
			var creator string
			if err := scanSpaceTeam(rows, &item, &creator); err != nil {
				return err
			}
			if hidden[item.ID] {
				continue
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		ids := make([]string, 0, len(items))
		for i := range items {
			ids = append(ids, items[i].ID)
		}
		if err := noteRunPlacesTx(ctx, tx, spaceID, "team", ids); err != nil {
			return err
		}
		for i := range items {
			if items[i].Role, err = teamRoleTx(ctx, tx, items[i].ID, userID); err != nil {
				return err
			}
			items[i].CanManage = items[i].Role == TeamRoleAdmin || access.owner
		}
		return nil
	})
	return items, err
}

func (db *Database) CreateSpaceTeam(ctx context.Context, userID, spaceID string, input SpaceTeamInput) (*SpaceTeam, error) {
	rawName := ""
	if input.Name != nil {
		rawName = *input.Name
	}
	name, err := normalizeTeamName(rawName)
	if err != nil {
		return nil, err
	}
	description := ""
	if input.Description != nil {
		description = strings.TrimSpace(*input.Description)
		if utf8.RuneCountInString(description) > 4000 {
			return nil, ErrSpaceInvalid
		}
	}
	wanted := ""
	if input.Key != nil {
		wanted = strings.ToUpper(strings.TrimSpace(*input.Key))
		if wanted != "" && !spaceTeamKeyPattern.MatchString(wanted) {
			return nil, ErrSpaceInvalid
		}
	}
	repoURL := ""
	if input.RepositoryURL != nil && strings.TrimSpace(*input.RepositoryURL) != "" {
		repoURL, err = NormalizeRepositoryURL(*input.RepositoryURL)
		if err != nil {
			return nil, err
		}
	}
	repoBranch := ""
	if input.RepositoryDefaultBranch != nil && strings.TrimSpace(*input.RepositoryDefaultBranch) != "" {
		if repoURL == "" {
			return nil, ErrSpaceInvalid
		}
		repoBranch, err = NormalizeRepositoryBranch(*input.RepositoryDefaultBranch)
		if err != nil {
			return nil, err
		}
	}
	var out *SpaceTeam
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canCreateTeams(access) {
			return ErrSpaceForbidden
		}
		out, err = createTeamTx(ctx, tx, userID, spaceID, SpaceTeam{Name: name, Key: wanted, Description: description,
			RepositoryURL: repoURL, RepositoryDefaultBranch: repoBranch, Private: input.Private != nil && *input.Private})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// createTeamTx makes a team whose first admin is this person. The caller owns the transaction and has checked that they may.
func createTeamTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, wanted SpaceTeam) (*SpaceTeam, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-teams:"+spaceID); err != nil {
		return nil, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_teams WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
		return nil, err
	}
	if count >= maxSpaceTeams {
		return nil, ErrSpaceLimit
	}
	key := wanted.Key
	if key == "" {
		var err error
		if key, err = freeTeamKeyTx(ctx, tx, spaceID, teamKeyFrom(wanted.Name)); err != nil {
			return nil, err
		}
	}
	id := "space_team_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_teams(id,space_id,name,key,description,repository_url,repository_default_branch,private,is_default,position,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,(SELECT COALESCE(max(position)+1,0) FROM space_teams WHERE space_id=$2),$10)`,
		id, spaceID, wanted.Name, key, wanted.Description, wanted.RepositoryURL, wanted.RepositoryDefaultBranch, wanted.Private, wanted.IsDefault, userID); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrSpaceConflict
		}
		return nil, err
	}
	if err := startTeamTx(ctx, tx, spaceID, id, userID); err != nil {
		return nil, err
	}
	out, err := spaceTeamTx(ctx, tx, userID, spaceID, id)
	if err != nil {
		return nil, err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "team.created", id, map[string]any{"team_id": id, "revision": out.Revision})
	return out, err
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}
