package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/google/uuid"
)

type CreateSpaceResult struct {
	Space Space `json:"space"`
}

func (db *Database) CreateSpace(ctx context.Context, userID, name, idempotencyKey string) (*CreateSpaceResult, error) {
	return db.CreateSpaceWithTemplate(ctx, userID, name, idempotencyKey, "")
}

func (db *Database) CreateSpaceWithTemplate(ctx context.Context, userID, name, idempotencyKey, template string) (*CreateSpaceResult, error) {
	name, err := normalizeSpaceName(name)
	if err != nil {
		return nil, err
	}
	templateSpec, validTemplate := spaceTemplateByID(template)
	if !validTemplate {
		return nil, ErrSpaceInvalid
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if len(idempotencyKey) > 200 {
		return nil, ErrSpaceInvalid
	}
	result := &CreateSpaceResult{Space: Space{
		ID:          "space_" + uuid.NewString(),
		OwnerUserID: userID, Name: name, GeneralName: "general", Role: "owner", MemberCount: 1,
		Permissions: ownerPermissionList(),
	}}
	creationKey := ""
	if idempotencyKey != "" {
		creationKey = userID + ":" + idempotencyKey
	}
	fingerprintDigest := sha256.Sum256([]byte(name))
	fingerprint := hex.EncodeToString(fingerprintDigest[:])
	existingSpaceID := ""
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if idempotencyKey != "" {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:create:"+creationKey); err != nil {
				return err
			}
			var storedFingerprint string
			err := tx.QueryRowContext(ctx, `SELECT creation_fingerprint,id FROM spaces WHERE creation_key=$1`,
				creationKey).Scan(&storedFingerprint, &existingSpaceID)
			if err == nil {
				if storedFingerprint != fingerprint {
					return ErrSpaceConflict
				}
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:owner:"+userID); err != nil {
			return err
		}
		if err := lockAccountSpacesTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := requireSpaceRoomTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO spaces(id,owner_user_id,name,creation_key,creation_fingerprint)
			VALUES($1,$2,$3,NULLIF($4,''),$5) RETURNING created_at,updated_at`, result.Space.ID, userID, name, creationKey, fingerprint).Scan(&result.Space.CreatedAt, &result.Space.UpdatedAt); err != nil {
			return err
		}
		if err := addSpaceMembershipTx(ctx, tx, result.Space.ID, userID, "owner"); err != nil {
			return err
		}
		if err := ensureEveryoneRoleTx(ctx, tx, result.Space.ID); err != nil {
			return err
		}
		if _, err := defaultChannelCategoryTx(ctx, tx, result.Space.ID); err != nil {
			return err
		}
		if err := applySpaceTemplateTx(ctx, tx, result.Space.ID, userID, templateSpec); err != nil {
			return err
		}
		if _, err := createTeamTx(ctx, tx, userID, result.Space.ID, SpaceTeam{Name: name, IsDefault: true}); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, result.Space.ID, userID, "space.created", result.Space.ID, map[string]any{"name": name}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if existingSpaceID != "" {
		space, err := db.SpaceByID(ctx, userID, existingSpaceID)
		if err != nil {
			return nil, err
		}
		return &CreateSpaceResult{Space: *space}, nil
	}
	return result, nil
}

type SpacePerson struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
}

func (db *Database) SpacePeople(ctx context.Context, userID string) ([]SpacePerson, error) {
	people := []SpacePerson{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT u.id,u.username,u.email
			FROM space_members mine
			JOIN spaces s ON s.id=mine.space_id AND s.lifecycle_state='active'
			JOIN space_members other ON other.space_id=mine.space_id AND other.user_id<>mine.user_id
			JOIN users u ON u.id=other.user_id
			WHERE mine.user_id=$1
			GROUP BY u.id,u.username,u.email
			ORDER BY max(other.joined_at) DESC, u.id
			LIMIT 24`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var person SpacePerson
			if err := rows.Scan(&person.UserID, &person.Name, &person.Email); err != nil {
				return err
			}
			people = append(people, person)
		}
		return rows.Err()
	})
	return people, err
}

func addSpaceMembershipTx(ctx context.Context, tx *sql.Tx, spaceID, userID, role string) error {
	if role != "owner" && role != "member" {
		return ErrSpaceInvalid
	}
	if role == "member" {
		if err := requireSpaceAdmissionTx(ctx, tx, spaceID); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,$3)`, spaceID, userID, role)
	return err
}
