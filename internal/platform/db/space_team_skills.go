package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ── TEAM-10: Space Team Skills ──────────────────────────────────────────────

func slugifyTeamSkill(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == ' ' || r == '.' || r == '/':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}

func isSafeRelativeSkillFilePath(raw string) bool {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if p == "" || len(p) > 200 || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") || strings.Contains(p, ":") {
		return false
	}
	if hasDisallowedControlChars(p, false) || teamBinaryExtRe.MatchString(p) {
		return false
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return false
	}
	return true
}

func validateTeamSkillInput(in SpaceTeamSkillInput) (SpaceTeamSkill, []byte, error) {
	name := strings.TrimSpace(in.Name)
	if utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 128 || hasDisallowedControlChars(name, false) {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if slug == "" {
		slug = slugifyTeamSkill(name)
	}
	if !teamSkillSlugRe.MatchString(slug) {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	description := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(description) > 1000 || hasDisallowedControlChars(description, true) {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	version := strings.TrimSpace(in.Version)
	if version == "" {
		version = "1.0.0"
	}
	if !teamVersionRe.MatchString(version) {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	markdown := strings.TrimSpace(in.ContentMarkdown)
	if len(markdown) < 1 || len(markdown) > maxTeamSkillMarkdownBytes || strings.ContainsRune(markdown, 0) {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	if teamHiddenBidiRe.MatchString(markdown) || teamShellPipeRe.MatchString(markdown) {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	if containsSecretMaterial(name) || containsSecretMaterial(description) || containsSecretMaterial(markdown) {
		return SpaceTeamSkill{}, nil, ErrTeamEnvSecretRejected
	}
	if len(in.Files) > maxTeamSkillFiles {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	files := make([]TeamSkillFile, 0, len(in.Files))
	seenPaths := map[string]struct{}{}
	for _, f := range in.Files {
		cleanPath := path.Clean(strings.TrimSpace(strings.ReplaceAll(f.Path, "\\", "/")))
		if !isSafeRelativeSkillFilePath(cleanPath) {
			return SpaceTeamSkill{}, nil, ErrSpaceInvalid
		}
		if _, dup := seenPaths[strings.ToLower(cleanPath)]; dup {
			return SpaceTeamSkill{}, nil, ErrSpaceInvalid
		}
		seenPaths[strings.ToLower(cleanPath)] = struct{}{}
		if strings.ContainsRune(f.Content, 0) || teamHiddenBidiRe.MatchString(f.Content) || teamShellPipeRe.MatchString(f.Content) {
			return SpaceTeamSkill{}, nil, ErrSpaceInvalid
		}
		if containsSecretMaterial(f.Content) {
			return SpaceTeamSkill{}, nil, ErrTeamEnvSecretRejected
		}
		files = append(files, TeamSkillFile{Path: cleanPath, Content: f.Content})
	}
	filesJSON, err := json.Marshal(files)
	if err != nil || len(filesJSON) > maxTeamSkillFilesBytes {
		return SpaceTeamSkill{}, nil, ErrSpaceInvalid
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return SpaceTeamSkill{
		Slug:            slug,
		Name:            name,
		Description:     description,
		Version:         version,
		ContentMarkdown: markdown,
		Files:           files,
		Enabled:         enabled,
	}, filesJSON, nil
}

func listSpaceTeamSkillsTx(ctx context.Context, tx *sql.Tx, spaceID string) ([]SpaceTeamSkill, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, s.space_id, s.slug, s.name, s.description, s.version,
		s.content_markdown, s.files_json, s.enabled, COALESCE(s.updated_by,''), COALESCE(u.username,''), s.created_at, s.updated_at
		FROM space_team_skills s LEFT JOIN users u ON u.id=s.updated_by
		WHERE s.space_id=$1
		ORDER BY lower(s.name) ASC, s.slug ASC`, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpaceTeamSkill{}
	for rows.Next() {
		var item SpaceTeamSkill
		var filesRaw []byte
		if err := rows.Scan(
			&item.ID, &item.SpaceID, &item.Slug, &item.Name, &item.Description, &item.Version,
			&item.ContentMarkdown, &filesRaw, &item.Enabled,
			&item.UpdatedBy, &item.UpdatedByName, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if len(filesRaw) > 0 {
			_ = json.Unmarshal(filesRaw, &item.Files)
		}
		if item.Files == nil {
			item.Files = []TeamSkillFile{}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (db *Database) ListSpaceTeamSkills(ctx context.Context, userID, spaceID string) ([]SpaceTeamSkill, bool, error) {
	var skills []SpaceTeamSkill
	var canEdit bool
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		canEdit = canManageTeamEnv(access)
		skills, err = listSpaceTeamSkillsTx(ctx, tx, spaceID)
		return err
	})
	return skills, canEdit, err
}

func (db *Database) CreateSpaceTeamSkill(ctx context.Context, userID, spaceID string, in SpaceTeamSkillInput) (*SpaceTeamSkill, error) {
	clean, filesJSON, err := validateTeamSkillInput(in)
	if err != nil {
		return nil, err
	}
	var out SpaceTeamSkill
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		count, err := countedTx(ctx, tx, `SELECT count(*) FROM space_team_skills WHERE space_id=$1`, spaceID)
		if err != nil {
			return err
		}
		if count >= maxTeamSkillsPerSpace {
			return ErrTeamEnvLimit
		}
		id := "tskill_" + uuid.NewString()
		err = tx.QueryRowContext(ctx, `INSERT INTO space_team_skills(
				id, space_id, slug, name, description, version, content_markdown, files_json, enabled, updated_by
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			RETURNING created_at, updated_at`,
			id, spaceID, clean.Slug, clean.Name, clean.Description, clean.Version,
			clean.ContentMarkdown, string(filesJSON), clean.Enabled, userID,
		).Scan(&clean.CreatedAt, &clean.UpdatedAt)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrTeamEnvDuplicate
			}
			return err
		}
		clean.ID = id
		clean.SpaceID = spaceID
		clean.UpdatedBy = userID
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&clean.UpdatedByName)
		out = clean
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, id, map[string]any{
			"kind": "skill",
			"op":   "create",
			"slug": clean.Slug,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) UpdateSpaceTeamSkill(ctx context.Context, userID, spaceID, skillID string, in SpaceTeamSkillInput) (*SpaceTeamSkill, error) {
	skillID = strings.TrimSpace(skillID)
	if skillID == "" || len(skillID) > 128 {
		return nil, ErrSpaceInvalid
	}
	clean, filesJSON, err := validateTeamSkillInput(in)
	if err != nil {
		return nil, err
	}
	var out SpaceTeamSkill
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		err = tx.QueryRowContext(ctx, `UPDATE space_team_skills
			SET slug=$3, name=$4, description=$5, version=$6, content_markdown=$7, files_json=$8, enabled=$9, updated_by=$10, updated_at=now()
			WHERE id=$1 AND space_id=$2
			RETURNING created_at, updated_at`,
			skillID, spaceID, clean.Slug, clean.Name, clean.Description, clean.Version,
			clean.ContentMarkdown, string(filesJSON), clean.Enabled, userID,
		).Scan(&clean.CreatedAt, &clean.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			if isUniqueViolation(err) {
				return ErrTeamEnvDuplicate
			}
			return err
		}
		clean.ID = skillID
		clean.SpaceID = spaceID
		clean.UpdatedBy = userID
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&clean.UpdatedByName)
		out = clean
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, skillID, map[string]any{
			"kind": "skill",
			"op":   "update",
			"slug": clean.Slug,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) DeleteSpaceTeamSkill(ctx context.Context, userID, spaceID, skillID string) error {
	skillID = strings.TrimSpace(skillID)
	if skillID == "" || len(skillID) > 128 {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_team_skills WHERE id=$1 AND space_id=$2`, skillID, spaceID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, skillID, map[string]any{
			"kind": "skill",
			"op":   "delete",
		})
		return err
	})
}
