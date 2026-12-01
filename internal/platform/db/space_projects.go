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
	ID          string     `json:"id"`
	SpaceID     string     `json:"space_id"`
	Name        string     `json:"name"`
	Key         string     `json:"key"`
	Description string     `json:"description"`
	Position    int        `json:"position"`
	GitHubRepo  string     `json:"github_repo"`
	TaskCount   int        `json:"task_count"`
	DoneCount   int        `json:"done_count"`
	CanManage   bool       `json:"can_manage"`
	Revision    int64      `json:"revision"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type SpaceProjectInput struct {
	Name        *string `json:"name"`
	GitHubRepo  *string `json:"github_repo"`
	Key         *string `json:"key"`
	Description *string `json:"description"`
	Position    *int    `json:"position"`
	Archived    *bool   `json:"archived"`
	Revision    int64   `json:"revision"`
}

const MaxSpaceTaskBodyBytes = 1 << 20

const maxSpaceProjects = 500

var (
	spaceProjectKeyPattern  = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,4}$`)
	spaceProjectRepoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
)

func normalizeProjectRepo(raw string) (string, error) {
	repo := strings.TrimSpace(raw)
	repo = strings.TrimPrefix(repo, "https://github.com/")
	repo = strings.TrimPrefix(repo, "github.com/")
	repo = strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
	if !spaceProjectRepoPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return "", ErrSpaceInvalid
	}
	return repo, nil
}

func optionalProjectRepo(raw *string) (string, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return "", nil
	}
	return normalizeProjectRepo(*raw)
}

const spaceProjectColumns = `p.id,p.space_id,p.name,p.key,p.description,p.position,p.github_repo,
	(SELECT count(*) FROM space_tasks t WHERE t.project_id=p.id AND t.archived_at IS NULL AND t.parent_task_id IS NULL AND t.status<>'canceled'),
	(SELECT count(*) FROM space_tasks t WHERE t.project_id=p.id AND t.archived_at IS NULL AND t.parent_task_id IS NULL AND t.status='done'),
	COALESCE(p.created_by_user_id,''),p.revision,p.archived_at,p.created_at,p.updated_at`

func scanSpaceProject(row interface{ Scan(...any) error }, out *SpaceProject, creator *string) error {
	return row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.Key, &out.Description, &out.Position, &out.GitHubRepo,
		&out.TaskCount, &out.DoneCount, creator, &out.Revision, &out.ArchivedAt, &out.CreatedAt, &out.UpdatedAt)
}

func canManageTaskContent(access *memberAccess, creatorID, userID string) bool {
	return (creatorID != "" && creatorID == userID) || access.owner || access.base.Has(PermissionTasksManage)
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
	out.CanManage = canManageTaskContent(access, creator, userID)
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
			item.CanManage = canManageTaskContent(access, creator, userID)
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func (db *Database) CreateSpaceProject(ctx context.Context, userID, spaceID string, input SpaceProjectInput) (*SpaceProject, error) {
	repo, err := optionalProjectRepo(input.GitHubRepo)
	if err != nil {
		return nil, err
	}
	rawName := ""
	if repo != "" {
		rawName = repo[strings.Index(repo, "/")+1:]
	}
	if input.Name != nil && strings.TrimSpace(*input.Name) != "" {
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
	var out *SpaceProject
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+spaceID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_projects WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
			return err
		}
		if count >= maxSpaceProjects {
			return ErrSpaceLimit
		}
		key := wanted
		if key == "" {
			if key, err = freeProjectKeyTx(ctx, tx, spaceID, projectKeyFrom(name)); err != nil {
				return err
			}
		}
		id := "space_project_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_projects(id,space_id,name,key,description,github_repo,position,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6,(SELECT COALESCE(max(position)+1,0) FROM space_projects WHERE space_id=$2),$7)`,
			id, spaceID, name, key, description, repo, userID); err != nil {
			if isUniqueViolation(err) {
				return ErrSpaceConflict
			}
			return err
		}
		if out, err = spaceProjectTx(ctx, tx, access, userID, spaceID, id); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.created", id, map[string]any{"project_id": id, "revision": out.Revision})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) UpdateSpaceProject(ctx context.Context, userID, spaceID, projectID string, input SpaceProjectInput) (*SpaceProject, error) {
	var out *SpaceProject
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var revision int64
		var creator, currentRepo string
		err = tx.QueryRowContext(ctx, `SELECT revision,COALESCE(created_by_user_id,''),github_repo FROM space_projects WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, projectID).Scan(&revision, &creator, &currentRepo)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if input.Revision != 0 && input.Revision != revision {
			return ErrSpaceConflict
		}
		if input.Name != nil {
			name, err := normalizeProjectName(*input.Name)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET name=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, name); err != nil {
				return err
			}
		}
		if input.Description != nil {
			description := strings.TrimSpace(*input.Description)
			if utf8.RuneCountInString(description) > 4000 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET description=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, description); err != nil {
				return err
			}
		}
		if input.Key != nil {
			key := strings.ToUpper(strings.TrimSpace(*input.Key))
			if !spaceProjectKeyPattern.MatchString(key) {
				return ErrSpaceInvalid
			}
			if !canManageTaskContent(access, creator, userID) {
				return ErrSpaceForbidden
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET key=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, key); err != nil {
				if isUniqueViolation(err) {
					return ErrSpaceConflict
				}
				return err
			}
		}
		if input.GitHubRepo != nil {
			repo, err := optionalProjectRepo(input.GitHubRepo)
			if err != nil {
				return err
			}
			if !strings.EqualFold(repo, currentRepo) {
				if currentRepo != "" {
					return ErrSpaceInvalid
				}
				if !canManageTaskContent(access, creator, userID) {
					return ErrSpaceForbidden
				}
				if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET github_repo=$3 WHERE space_id=$1 AND id=$2 AND github_repo=''`, spaceID, projectID, repo); err != nil {
					return err
				}
			}
		}
		if input.Position != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET position=$3 WHERE space_id=$1 AND id=$2`, spaceID, projectID, *input.Position); err != nil {
				return err
			}
		}
		if input.Archived != nil {
			if !canManageTaskContent(access, creator, userID) {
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
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var creator string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,'') FROM space_projects WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, projectID).Scan(&creator)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_projects WHERE space_id=$1 AND id=$2`, spaceID, projectID); err != nil {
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
