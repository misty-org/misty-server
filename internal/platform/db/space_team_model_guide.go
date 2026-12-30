package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ── TEAM-11: Space Team Model Selection Guide ───────────────────────────────

func teamModelGuideTx(ctx context.Context, tx *sql.Tx, spaceID string, canEdit bool) (SpaceTeamModelGuide, error) {
	out := SpaceTeamModelGuide{
		SpaceID:  spaceID,
		Revision: 0,
		CanEdit:  canEdit,
		Content:  "",
	}
	var updatedBy sql.NullString
	var updatedByName string
	var updatedAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT g.revision, g.content, g.updated_by, COALESCE(u.username,''), g.updated_at
		FROM space_team_model_guides g LEFT JOIN users u ON u.id=g.updated_by
		WHERE g.space_id=$1`, spaceID).Scan(&out.Revision, &out.Content, &updatedBy, &updatedByName, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return SpaceTeamModelGuide{}, err
	}
	out.UpdatedBy = updatedBy.String
	out.UpdatedByName = updatedByName
	out.UpdatedAt = &updatedAt
	return out, nil
}

func (db *Database) GetSpaceTeamModelGuide(ctx context.Context, userID, spaceID string) (*SpaceTeamModelGuide, error) {
	var out SpaceTeamModelGuide
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		out, err = teamModelGuideTx(ctx, tx, spaceID, canManageTeamEnv(access))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) SaveSpaceTeamModelGuide(
	ctx context.Context,
	userID, spaceID string,
	expectedRevision int64,
	content string,
) (*SpaceTeamModelGuide, error) {
	if expectedRevision < 0 {
		return nil, ErrSpaceInvalid
	}
	cleaned := strings.TrimSpace(content)
	if len(cleaned) > maxTeamModelGuideBytes || hasDisallowedControlChars(cleaned, true) {
		return nil, ErrSpaceInvalid
	}
	if containsSecretMaterial(cleaned) {
		return nil, ErrTeamEnvSecretRejected
	}
	var current SpaceTeamModelGuide
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		query := `UPDATE space_team_model_guides
			SET revision=revision+1, content=$3, updated_by=$4, updated_at=now()
			WHERE space_id=$1 AND revision=$2`
		if expectedRevision == 0 {
			query = `INSERT INTO space_team_model_guides(space_id, revision, content, updated_by)
				VALUES($1, $2::bigint+1, $3, $4) ON CONFLICT DO NOTHING`
		}
		res, err := tx.ExecContext(ctx, query, spaceID, expectedRevision, cleaned, userID)
		if err != nil {
			return err
		}
		if current, err = teamModelGuideTx(ctx, tx, spaceID, true); err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrOwnerSyncConflict
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, "model_guide", map[string]any{
			"kind":     "model_guide",
			"revision": current.Revision,
		})
		return err
	})
	if err != nil {
		if errors.Is(err, ErrOwnerSyncConflict) {
			return &current, err
		}
		return nil, err
	}
	return &current, nil
}

// GetSpaceTeamEnvironment returns the Space's complete team environment snapshot in a single transaction.
func (db *Database) GetSpaceTeamEnvironment(ctx context.Context, userID, spaceID string) (*SpaceTeamEnvironment, error) {
	var out SpaceTeamEnvironment
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		canEdit := canManageTeamEnv(access)
		policy, err := approvalPolicyTx(ctx, tx, spaceID, canEdit)
		if err != nil {
			return err
		}
		skills, err := listSpaceTeamSkillsTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		servers, err := listSpaceTeamMcpServersTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		guide, err := teamModelGuideTx(ctx, tx, spaceID, canEdit)
		if err != nil {
			return err
		}
		out = SpaceTeamEnvironment{
			SpaceID:        spaceID,
			CanEdit:        canEdit,
			ApprovalPolicy: policy,
			Skills:         skills,
			McpServers:     servers,
			ModelGuide:     guide,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
