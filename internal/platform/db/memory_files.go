package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxMemoryFileBytes        = 64 << 10 // 64 KiB per file
	maxMemoryFilesShown       = 500
	MaxMemoryFilesPerSpace    = 1000             // 1,000 active files per member per Space
	MaxMemorySpaceBytes       = 20 * 1024 * 1024 // 20 MB total per member per Space
	MaxMemoryPathLen          = 512
	MaxMemoryFolderDepth      = 8
	MaxMemoryVersionsRetained = 20
	MaxMemorySourceDetailLen  = 512
	MemoryRetentionDays       = 30
)

var (
	ErrMemoryConflict       = errors.New("memory version conflict")
	ErrMemoryInvalid        = errors.New("invalid memory file input")
	ErrMemoryNotFound       = errors.New("memory file not found")
	ErrMemoryFileTooLarge   = errors.New("memory file exceeds 64 KiB limit")
	ErrMemoryQuotaExceeded  = errors.New("memory quota exceeded for this space")
	ErrMemorySecretDetected = errors.New("memory file appears to contain a secret or credential")
)

var memorySecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bsk-(?:proj-|ant-api\d*-)?[A-Za-z0-9_-]{20,}\b`),
	regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{20,}`),
	regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|api[_-]?key|secret[_-]?key|access[_-]?token|private[_-]?key)\s*[:=]\s*["']?[^\s"']{8,}`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
}

type MemoryFile struct {
	ID             string     `json:"id"`
	ServerID       string     `json:"server_id"`
	SpaceID        *string    `json:"space_id,omitempty"`
	OwnerUserID    string     `json:"owner_user_id"`
	OwnerName      string     `json:"owner_name,omitempty"`
	Path           string     `json:"path"`
	Content        string     `json:"content"`
	ByteSize       int        `json:"byte_size"`
	IsPublic       bool       `json:"is_public"`
	Version        int64      `json:"version"`
	LastWriterKind string     `json:"last_writer_kind"`
	LastWriterID   string     `json:"last_writer_id"`
	Origin         string     `json:"origin"`
	SourceDetail   string     `json:"source_detail,omitempty"`
	CheckedVersion int64      `json:"checked_version"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
	IsChecked      bool       `json:"is_checked"`
	DepartedAt     *time.Time `json:"departed_at,omitempty"`
	MoveDeadlineAt *time.Time `json:"move_deadline_at,omitempty"`
	TrashedAt      *time.Time `json:"trashed_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type MemoryFileVersion struct {
	ID           string    `json:"id"`
	FileID       string    `json:"file_id"`
	OwnerUserID  string    `json:"owner_user_id"`
	Version      int64     `json:"version"`
	Path         string    `json:"path"`
	Content      string    `json:"content"`
	WriterKind   string    `json:"writer_kind"`
	WriterID     string    `json:"writer_id"`
	Origin       string    `json:"origin"`
	SourceDetail string    `json:"source_detail,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

type ListMemoryFilesFilter struct {
	SpaceID          string
	Prefix           string
	IncludeTrashed   bool
	OnlyTrashed      bool
	OnlyDeparted     bool
	ExcludeTeammates bool
	Window           ListWindow
}

type WriteMemoryFileInput struct {
	FileID          string
	SpaceID         string
	Path            string
	Content         string
	ExpectedVersion int64
	WriterKind      string
	WriterID        string
	Origin          string
	SourceDetail    string
}

func ValidateMemoryPath(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" || len(path) > MaxMemoryPathLen || !utf8.ValidString(path) {
		return "", ErrMemoryInvalid
	}
	if strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") ||
		strings.Contains(path, "//") || strings.Contains(path, "\\") {
		return "", ErrMemoryInvalid
	}
	if strings.Count(path, "/") > MaxMemoryFolderDepth {
		return "", ErrMemoryInvalid
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return "", ErrMemoryInvalid
		}
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") {
			return "", ErrMemoryInvalid
		}
	}
	return path, nil
}

func ValidateMemoryPrefix(raw string) (string, error) {
	prefix := strings.Trim(strings.TrimSpace(raw), "/")
	if prefix == "" {
		return "", nil
	}
	return ValidateMemoryPath(prefix)
}

func ContainsMemorySecret(text string) bool {
	for _, pat := range memorySecretPatterns {
		if pat.MatchString(text) {
			return true
		}
	}
	return false
}

func escapeLikePrefix(prefix string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
}

const memoryFileSelectCols = `mf.id, mf.server_id, mf.space_id, mf.owner_user_id, COALESCE(u.username,''),
	mf.path, mf.content, mf.byte_size, mf.is_public, mf.version,
	mf.last_writer_kind, mf.last_writer_id, mf.origin, mf.source_detail,
	mf.checked_version, mf.checked_at, mf.departed_at, mf.move_deadline_at,
	mf.trashed_at, mf.created_at, mf.updated_at`

func scanMemoryFile(scanner interface{ Scan(...any) error }) (*MemoryFile, error) {
	var (
		f              MemoryFile
		spaceID        sql.NullString
		checkedAt      sql.NullTime
		departedAt     sql.NullTime
		moveDeadlineAt sql.NullTime
		trashedAt      sql.NullTime
	)
	if err := scanner.Scan(
		&f.ID, &f.ServerID, &spaceID, &f.OwnerUserID, &f.OwnerName,
		&f.Path, &f.Content, &f.ByteSize, &f.IsPublic, &f.Version,
		&f.LastWriterKind, &f.LastWriterID, &f.Origin, &f.SourceDetail,
		&f.CheckedVersion, &checkedAt, &departedAt, &moveDeadlineAt,
		&trashedAt, &f.CreatedAt, &f.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if spaceID.Valid && spaceID.String != "" {
		s := spaceID.String
		f.SpaceID = &s
	}
	if checkedAt.Valid {
		t := checkedAt.Time.UTC()
		f.CheckedAt = &t
	}
	if departedAt.Valid {
		t := departedAt.Time.UTC()
		f.DepartedAt = &t
	}
	if moveDeadlineAt.Valid {
		t := moveDeadlineAt.Time.UTC()
		f.MoveDeadlineAt = &t
	}
	if trashedAt.Valid {
		t := trashedAt.Time.UTC()
		f.TrashedAt = &t
	}
	f.IsChecked = f.CheckedVersion > 0 && f.CheckedVersion == f.Version && f.CheckedAt != nil
	return &f, nil
}

// ListMemoryFiles lists the How-tos someone may read: the newest of them, their own first and then by path.
func (db *Database) ListMemoryFiles(ctx context.Context, userID string, filter ListMemoryFilesFilter) ([]MemoryFile, error) {
	files, _, err := db.ListMemoryFilesPart(ctx, userID, filter)
	return files, err
}

// ListMemoryFilesPart also says whether there are more.
func (db *Database) ListMemoryFilesPart(ctx context.Context, userID string, filter ListMemoryFilesFilter) ([]MemoryFile, bool, error) {
	spaceID := strings.TrimSpace(filter.SpaceID)
	prefix, err := ValidateMemoryPrefix(filter.Prefix)
	if err != nil {
		return nil, false, err
	}
	prefixLike := ""
	if prefix != "" {
		prefixLike = escapeLikePrefix(prefix) + "/%"
	}
	includeTeammates := !filter.ExcludeTeammates && !filter.OnlyTrashed && !filter.OnlyDeparted
	out, ids, more := []MemoryFile{}, []string{}, false
	window := filter.Window.within(maxMemoryFilesShown)
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if spaceID != "" && !filter.OnlyDeparted && !filter.OnlyTrashed {
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT `+memoryFileSelectCols+`
			FROM memory_files mf
			JOIN users u ON u.id = mf.owner_user_id
			WHERE mf.server_id = $1
			  AND ($2 = '' OR mf.space_id = $2)
			  AND ($3 = '' OR mf.path = $3 OR mf.path LIKE $4 ESCAPE '\')
			  AND (
			      (
			          mf.owner_user_id = $5
			          AND (
			              ($6 AND mf.trashed_at IS NOT NULL)
			              OR ($7 AND mf.departed_at IS NOT NULL AND mf.trashed_at IS NULL)
			              OR (NOT $6 AND NOT $7 AND ($8 OR mf.trashed_at IS NULL))
			          )
			      )
			      OR (
			          $9
			          AND mf.owner_user_id <> $5
			          AND mf.is_public = true
			          AND mf.trashed_at IS NULL
			          AND mf.departed_at IS NULL
			          AND mf.space_id IS NOT NULL
			          AND EXISTS (
			              SELECT 1 FROM space_members sm
			              JOIN spaces s ON s.id = sm.space_id
			              WHERE sm.space_id = mf.space_id
			                AND sm.user_id = $5
			                AND s.lifecycle_state = 'active'
			          )
			      )
			  )
			  AND ($10::text[] IS NULL OR mf.space_id = ANY($10))
			ORDER BY mf.updated_at DESC, mf.id ASC LIMIT $11 OFFSET $12
		`, serverID, spaceID, prefix, prefixLike, userID,
			filter.OnlyTrashed, filter.OnlyDeparted, filter.IncludeTrashed, includeTeammates, textArray(runSpaceIDs(ctx)), window.Limit+1, window.Offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanMemoryFile(rows)
			if err != nil {
				return err
			}
			if len(out) == window.Limit {
				more = true
				continue
			}
			out = append(out, *item)
			ids = append(ids, item.ID)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return noteRunMemoryTx(ctx, tx, ids)
	})
	slices.SortStableFunc(out, func(a, b MemoryFile) int {
		return cmp.Or(compareBool(a.OwnerUserID != userID, b.OwnerUserID != userID), compareBool(a.SpaceID == nil, b.SpaceID == nil),
			cmp.Compare(textOf(a.SpaceID), textOf(b.SpaceID)), cmp.Compare(a.Path, b.Path), cmp.Compare(a.ID, b.ID))
	})
	return out, more, err
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	default:
		return 1
	}
}

func textOf(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

func (db *Database) GetMemoryFile(ctx context.Context, userID, fileID string) (*MemoryFile, error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" {
		return nil, ErrMemoryInvalid
	}
	var out *MemoryFile
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `
			SELECT `+memoryFileSelectCols+`
			FROM memory_files mf
			JOIN users u ON u.id = mf.owner_user_id
			WHERE mf.id = $1 AND mf.server_id = $2
			  AND (
			      mf.owner_user_id = $3
			      OR (
			          mf.is_public = true
			          AND mf.trashed_at IS NULL
			          AND mf.departed_at IS NULL
			          AND mf.space_id IS NOT NULL
			          AND EXISTS (
			              SELECT 1 FROM space_members sm
			              JOIN spaces s ON s.id = sm.space_id
			              WHERE sm.space_id = mf.space_id
			                AND sm.user_id = $3
			                AND s.lifecycle_state = 'active'
			          )
			      )
			  )
		`, fileID, serverID, userID)
		item, err := scanMemoryFile(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMemoryNotFound
		}
		if err != nil {
			return err
		}
		out = item
		return noteRunMemoryTx(ctx, tx, []string{item.ID})
	})
	return out, err
}

func (db *Database) ListMemoryFileVersions(ctx context.Context, userID, fileID string) ([]MemoryFileVersion, error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" {
		return nil, ErrMemoryInvalid
	}
	out := []MemoryFileVersion{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM memory_files WHERE id=$1 AND owner_user_id=$2 AND server_id=$3)`,
			fileID, userID, serverID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrMemoryNotFound
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, file_id, owner_user_id, version, path, content, writer_kind, writer_id, origin, source_detail, created_at
			FROM memory_file_versions
			WHERE file_id = $1 AND owner_user_id = $2
			ORDER BY version DESC
			LIMIT $3
		`, fileID, userID, MaxMemoryVersionsRetained)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v MemoryFileVersion
			if err := rows.Scan(&v.ID, &v.FileID, &v.OwnerUserID, &v.Version, &v.Path, &v.Content,
				&v.WriterKind, &v.WriterID, &v.Origin, &v.SourceDetail, &v.CreatedAt); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}
