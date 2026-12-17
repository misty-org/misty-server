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

type SpaceProject struct {
	ID                      string     `json:"id"`
	SpaceID                 string     `json:"space_id"`
	Name                    string     `json:"name"`
	Key                     string     `json:"key"`
	Description             string     `json:"description"`
	RepositoryURL           string     `json:"repository_url,omitempty"`
	RepositoryDefaultBranch string     `json:"repository_default_branch,omitempty"`
	Position                int        `json:"position"`
	OwnerUserID             string     `json:"owner_user_id"`
	Role                    string     `json:"role"`
	TaskCount               int        `json:"task_count"`
	DoneCount               int        `json:"done_count"`
	CanManage               bool       `json:"can_manage"`
	Revision                int64      `json:"revision"`
	ArchivedAt              *time.Time `json:"archived_at,omitempty"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

type SpaceProjectInput struct {
	Name                    *string `json:"name"`
	Key                     *string `json:"key"`
	Description             *string `json:"description"`
	RepositoryURL           *string `json:"repository_url"`
	RepositoryDefaultBranch *string `json:"repository_default_branch"`
	Position                *int    `json:"position"`
	Archived                *bool   `json:"archived"`
	Revision                int64   `json:"revision"`
}

const MaxSpaceTaskBodyBytes = 1 << 20

const maxSpaceProjects = 500

var spaceProjectKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,4}$`)

const spaceProjectColumns = `p.id,p.space_id,p.name,p.key,p.description,p.repository_url,p.repository_default_branch,p.position,
	(SELECT count(*) FROM space_tasks t WHERE t.project_id=p.id AND t.archived_at IS NULL AND t.parent_task_id IS NULL AND t.status<>'canceled'),
	(SELECT count(*) FROM space_tasks t WHERE t.project_id=p.id AND t.archived_at IS NULL AND t.parent_task_id IS NULL AND t.status='done'),
	COALESCE(p.created_by_user_id,''),p.revision,p.archived_at,p.created_at,p.updated_at`

func scanSpaceProject(row interface{ Scan(...any) error }, out *SpaceProject, creator *string) error {
	if err := row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.Key, &out.Description, &out.RepositoryURL, &out.RepositoryDefaultBranch, &out.Position,
		&out.TaskCount, &out.DoneCount, creator, &out.Revision, &out.ArchivedAt, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return err
	}
	out.OwnerUserID = *creator
	return nil
}

func canCreateProjects(access *memberAccess) bool {
	return access.owner || access.base.Has(PermissionProjectsCreate)
}

func canManageTaskContent(access *memberAccess, creatorID, userID string) bool {
	return (creatorID != "" && creatorID == userID) || access.owner || access.base.Has(PermissionTasksManage)
}

func projectRoleTx(ctx context.Context, tx *sql.Tx, projectID, userID string) (string, error) {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT pm.role FROM project_members pm
		JOIN space_members m ON m.space_id=pm.space_id AND m.user_id=pm.user_id
		WHERE pm.project_id=$1 AND pm.user_id=$2`, projectID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSpaceNotFound
	}
	return role, err
}

func requireProjectAdminTx(ctx context.Context, tx *sql.Tx, projectID, userID string) error {
	role, err := projectRoleTx(ctx, tx, projectID, userID)
	if err != nil {
		return err
	}
	if role != ProjectRoleAdmin {
		return ErrSpaceForbidden
	}
	return nil
}

func normalizeProjectName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return "", ErrSpaceInvalid
	}
	return name, nil
}

func projectKeyFrom(name string) string {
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
	if !spaceProjectKeyPattern.MatchString(key) {
		return "TSK"
	}
	return key
}

func freeProjectKeyTx(ctx context.Context, tx *sql.Tx, spaceID, base string) (string, error) {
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
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_projects WHERE space_id=$1 AND key=$2)`, spaceID, key).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return key, nil
		}
	}
	return "", ErrSpaceConflict
}

func spaceProjectTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, spaceID, projectID string) (*SpaceProject, error) {
	out := &SpaceProject{}
	var creator string
	err := scanSpaceProject(tx.QueryRowContext(ctx, `SELECT `+spaceProjectColumns+` FROM space_projects p WHERE p.space_id=$1 AND p.id=$2`, spaceID, projectID), out, &creator)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if out.Role, err = projectRoleTx(ctx, tx, projectID, userID); err != nil {
		return nil, err
	}
	out.CanManage = out.Role == ProjectRoleAdmin
	return out, nil
}

func (db *Database) SpaceProjects(ctx context.Context, userID, spaceID string) ([]SpaceProject, error) {
	items := []SpaceProject{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceProjectColumns+` FROM space_projects p WHERE p.space_id=$1
			ORDER BY p.archived_at IS NOT NULL,p.position,p.created_at,p.id LIMIT $2`, spaceID, maxSpaceProjects)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceProject
			var creator string
			if err := scanSpaceProject(rows, &item, &creator); err != nil {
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
		for i := range items {
			if items[i].Role, err = projectRoleTx(ctx, tx, items[i].ID, userID); err != nil {
				return err
			}
			items[i].CanManage = items[i].Role == ProjectRoleAdmin
		}
		return nil
	})
	return items, err
}

func (db *Database) CreateSpaceProject(ctx context.Context, userID, spaceID string, input SpaceProjectInput) (*SpaceProject, error) {
	rawName := ""
	if input.Name != nil {
		rawName = *input.Name
	}
	name, err := normalizeProjectName(rawName)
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
		if wanted != "" && !spaceProjectKeyPattern.MatchString(wanted) {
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
	var out *SpaceProject
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = createProjectTx(ctx, tx, userID, spaceID, name, wanted, description, repoURL, repoBranch)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Caller owns the transaction so a private thread link and a new project can
// commit together with the same limits, role checks, events and defaults.
func createProjectTx(ctx context.Context, tx *sql.Tx, userID, spaceID, name, wanted, description, repoURL, repoBranch string) (*SpaceProject, error) {
	var out *SpaceProject
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return nil, err
	}
	if !canCreateProjects(access) {
		return nil, ErrSpaceForbidden
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+spaceID); err != nil {
		return nil, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_projects WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
		return nil, err
	}
	if count >= maxSpaceProjects {
		return nil, ErrSpaceLimit
	}
	key := wanted
	if key == "" {
		if key, err = freeProjectKeyTx(ctx, tx, spaceID, projectKeyFrom(name)); err != nil {
			return nil, err
		}
	}
	id := "space_project_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_projects(id,space_id,name,key,description,repository_url,repository_default_branch,position,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,(SELECT COALESCE(max(position)+1,0) FROM space_projects WHERE space_id=$2),$8)`,
		id, spaceID, name, key, description, repoURL, repoBranch, userID); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrSpaceConflict
		}
		return nil, err
	}
	if err := startProjectTx(ctx, tx, spaceID, id, userID); err != nil {
		return nil, err
	}
	if out, err = spaceProjectTx(ctx, tx, access, userID, spaceID, id); err != nil {
		return nil, err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.created", id, map[string]any{"project_id": id, "revision": out.Revision})
	return out, err
}

func (db *Database) UpdateSpaceProject(ctx context.Context, userID, spaceID, projectID string, input SpaceProjectInput) (*SpaceProject, error) {
	var out *SpaceProject
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var revision int64
		err = tx.QueryRowContext(ctx, `SELECT revision FROM space_projects WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, projectID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if input.Revision != 0 && input.Revision != revision {
			return ErrSpaceConflict
		}
		role, err := projectRoleTx(ctx, tx, projectID, userID)
		if err != nil {
			return err
		}
		admin := role == ProjectRoleAdmin
		if input.Name != nil {
			if !admin {
				return ErrSpaceForbidden
			}
			name, err := normalizeProjectName(*input.Name)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET name=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, name); err != nil {
				return err
			}
		}
		if input.Description != nil {
			if !admin {
				return ErrSpaceForbidden
			}
			description := strings.TrimSpace(*input.Description)
			if utf8.RuneCountInString(description) > 4000 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET description=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, description); err != nil {
				return err
			}
		}
		if input.RepositoryURL != nil {
			if !admin {
				return ErrSpaceForbidden
			}
			raw := strings.TrimSpace(*input.RepositoryURL)
			if raw == "" {
				if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET repository_url='',repository_default_branch='' WHERE space_id=$1 AND id=$2`, spaceID, projectID); err != nil {
					return err
				}
			} else {
				normalized, err := NormalizeRepositoryURL(raw)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET repository_url=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, normalized); err != nil {
					return err
				}
			}
		}
		if input.RepositoryDefaultBranch != nil {
			if !admin {
				return ErrSpaceForbidden
			}
			branch, err := NormalizeRepositoryBranch(*input.RepositoryDefaultBranch)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET repository_default_branch=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, branch); err != nil {
				return err
			}
		}
		if input.Key != nil {
			key := strings.ToUpper(strings.TrimSpace(*input.Key))
			if !spaceProjectKeyPattern.MatchString(key) {
				return ErrSpaceInvalid
			}
			if !admin {
				return ErrSpaceForbidden
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET key=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, key); err != nil {
				if isUniqueViolation(err) {
					return ErrSpaceConflict
				}
				return err
			}
		}
		if input.Position != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET position=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, *input.Position); err != nil {
				return err
			}
		}
		if input.Archived != nil {
			if !admin {
				return ErrSpaceForbidden
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET archived_at=CASE WHEN $3 THEN COALESCE(archived_at,now()) END WHERE space_id=$1 AND id=$2`, spaceID, projectID, *input.Archived); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET revision=revision+1,updated_at=now() WHERE space_id=$1 AND id=$2`, spaceID, projectID); err != nil {
			return err
		}
		if out, err = spaceProjectTx(ctx, tx, access, userID, spaceID, projectID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.updated", projectID, map[string]any{"project_id": projectID, "revision": out.Revision})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceProject(ctx context.Context, userID, spaceID, projectID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var exists bool
		err = tx.QueryRowContext(ctx, `SELECT true FROM space_projects WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, projectID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := requireProjectAdminTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		singles, err := deleteProjectAgentChannelsTx(ctx, tx, spaceID, userID, projectID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_projects WHERE space_id=$1 AND id=$2`, spaceID, projectID); err != nil {
			return err
		}
		if err := announcePrivateChannelsTx(ctx, tx, spaceID, userID, singles); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.removed", projectID, map[string]any{"project_id": projectID})
		return err
	})
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}
