package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

// ErrLastTeam keeps a Space with a team to put tasks in.
var ErrLastTeam = errors.New("a Space keeps at least one team")

func lockedTeamTx(ctx context.Context, tx *sql.Tx, spaceID, teamID string) (revision int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT revision FROM space_teams WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, teamID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrSpaceNotFound
	}
	return revision, err
}

func (db *Database) UpdateSpaceTeam(ctx context.Context, userID, spaceID, teamID string, input SpaceTeamInput) (*SpaceTeam, error) {
	var out *SpaceTeam
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		revision, err := lockedTeamTx(ctx, tx, spaceID, teamID)
		if err != nil {
			return err
		}
		if input.Revision != 0 && input.Revision != revision {
			return ErrSpaceConflict
		}
		onlyMoves := input.Name == nil && input.Description == nil && input.RepositoryURL == nil && input.RepositoryDefaultBranch == nil &&
			input.Key == nil && input.Private == nil && input.Archived == nil
		if onlyMoves {
			err = requireTeamVisibleTx(ctx, tx, userID, teamID)
		} else {
			err = requireTeamAdminTx(ctx, tx, teamID, userID)
		}
		if err != nil {
			return err
		}
		if err := applyTeamInputTx(ctx, tx, userID, spaceID, teamID, input); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_teams SET revision=revision+1,updated_at=now() WHERE space_id=$1 AND id=$2`, spaceID, teamID); err != nil {
			return err
		}
		if out, err = spaceTeamTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "team.updated", teamID, map[string]any{"team_id": teamID, "revision": out.Revision})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func applyTeamInputTx(ctx context.Context, tx *sql.Tx, userID, spaceID, teamID string, input SpaceTeamInput) error {
	set := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_teams SET `+query+` WHERE space_id=$1 AND id=$2`, append([]any{spaceID, teamID}, args...)...)
		return err
	}
	if input.Name != nil {
		name, err := normalizeTeamName(*input.Name)
		if err != nil {
			return err
		}
		if err := set(`name=$3`, name); err != nil {
			return err
		}
	}
	if input.Description != nil {
		description := strings.TrimSpace(*input.Description)
		if utf8.RuneCountInString(description) > 4000 {
			return ErrSpaceInvalid
		}
		if err := set(`description=$3`, description); err != nil {
			return err
		}
	}
	if input.RepositoryURL != nil {
		repository := strings.TrimSpace(*input.RepositoryURL)
		if repository != "" {
			var err error
			if repository, err = NormalizeRepositoryURL(repository); err != nil {
				return err
			}
		}
		if err := set(`repository_url=$3,repository_default_branch=CASE WHEN $3='' THEN '' ELSE repository_default_branch END`, repository); err != nil {
			return err
		}
	}
	if input.RepositoryDefaultBranch != nil {
		branch, err := NormalizeRepositoryBranch(*input.RepositoryDefaultBranch)
		if err != nil {
			return err
		}
		if err := set(`repository_default_branch=$3`, branch); err != nil {
			return err
		}
	}
	if input.Key != nil {
		key := strings.ToUpper(strings.TrimSpace(*input.Key))
		if !spaceTeamKeyPattern.MatchString(key) {
			return ErrSpaceInvalid
		}
		if err := set(`key=$3`, key); err != nil {
			if isUniqueViolation(err) {
				return ErrSpaceConflict
			}
			return err
		}
	}
	if input.Position != nil {
		if err := set(`position=$3`, *input.Position); err != nil {
			return err
		}
	}
	if input.Private != nil {
		if err := applyTeamPrivacyTx(ctx, tx, userID, spaceID, teamID, *input.Private); err != nil {
			return err
		}
	}
	if input.Archived != nil {
		if *input.Archived {
			if err := keepATeamTx(ctx, tx, spaceID, teamID); err != nil {
				return err
			}
		}
		return set(`archived_at=CASE WHEN $3 THEN COALESCE(archived_at,now()) END`, *input.Archived)
	}
	return nil
}

func applyTeamPrivacyTx(ctx context.Context, tx *sql.Tx, userID, spaceID, teamID string, private bool) error {
	if private {
		// The Space's owner may close a team they aren't in, and must not lose sight of it by doing so.
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_team_members(team_id,space_id,user_id,role,added_by_user_id)
			VALUES($1,$2,$3,'admin',$3) ON CONFLICT(team_id,user_id) DO NOTHING`, teamID, spaceID, userID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_teams SET private=$3 WHERE space_id=$1 AND id=$2`, spaceID, teamID, private); err != nil {
		return err
	}
	if !private {
		return nil
	}
	if err := notifyCollabAccessTx(ctx, tx, spaceID); err != nil {
		return err
	}
	return unassignOutsidersTx(ctx, tx, spaceID, teamID, userID)
}

func keepATeamTx(ctx context.Context, tx *sql.Tx, spaceID, leavingID string) error {
	var others bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_teams WHERE space_id=$1 AND id<>$2 AND archived_at IS NULL)`, spaceID, leavingID).Scan(&others); err != nil {
		return err
	}
	if !others {
		return ErrLastTeam
	}
	return nil
}

func (db *Database) DeleteSpaceTeam(ctx context.Context, userID, spaceID, teamID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := lockedTeamTx(ctx, tx, spaceID, teamID); err != nil {
			return err
		}
		if err := requireTeamAdminTx(ctx, tx, teamID, userID); err != nil {
			return err
		}
		if err := keepATeamTx(ctx, tx, spaceID, teamID); err != nil {
			return err
		}
		// Projects only this team worked on have no one left to show them to.
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_projects p WHERE p.space_id=$1
			AND EXISTS(SELECT 1 FROM space_project_teams t WHERE t.project_id=p.id AND t.team_id=$2)
			AND NOT EXISTS(SELECT 1 FROM space_project_teams t WHERE t.project_id=p.id AND t.team_id<>$2)`, spaceID, teamID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_teams WHERE space_id=$1 AND id=$2`, spaceID, teamID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_teams SET is_default=true WHERE id=(SELECT id FROM space_teams
			WHERE space_id=$1 AND archived_at IS NULL AND NOT private ORDER BY position,created_at LIMIT 1)
			AND NOT EXISTS(SELECT 1 FROM space_teams WHERE space_id=$1 AND is_default)`, spaceID); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "team.removed", teamID, map[string]any{"team_id": teamID})
		return err
	})
}
