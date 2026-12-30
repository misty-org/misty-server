package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

var (
	ErrArtifactNotFound         = errors.New("artifact not found")
	ErrArtifactIDTaken          = errors.New("artifact id is taken")
	ErrArtifactCurrentVersion   = errors.New("the current version of an artifact can't be deleted")
	ErrArtifactUploadIncomplete = errors.New("artifact upload has not landed")
	ErrArtifactBlobMissing      = errors.New("artifact content is not on the server")
	ErrArtifactTrashed          = errors.New("artifact is in Trash")
	ErrArtifactPrivate          = errors.New("artifact is private")
)

type ArtifactStaleError struct{ Revision int64 }

func (e ArtifactStaleError) Error() string {
	return fmt.Sprintf("artifact changed, now at revision %d", e.Revision)
}

const (
	DefaultArtifactPage = 50
	MaxArtifactPage     = 200

	maxArtifactPath = 4096
)

var (
	artifactIDPattern   = regexp.MustCompile(`^art_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	artifactMIMEPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/[a-z0-9][a-z0-9!#$&^_.+-]{0,126}$`)
)

func ValidArtifactID(id string) bool { return artifactIDPattern.MatchString(id) }

type Artifact struct {
	ID             string    `json:"id"`
	SpaceID        string    `json:"space_id"`
	Name           string    `json:"name"`
	MIME           string    `json:"mime"`
	Path           string    `json:"path"`
	Size           int64     `json:"size"`
	CurrentVersion int64     `json:"current_version"`
	LastVersion    int64     `json:"last_version"`
	VersionCount   int64     `json:"version_count"`
	CreatedBy      string    `json:"created_by"`
	UpdatedBy      string    `json:"updated_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// A notebook is a page that holds other pages.
	Notebook   bool   `json:"notebook"`
	NotebookID string `json:"notebook_id,omitempty"`
	// ParentArtifactID nests any document inside another document (arbitrary depth).
	ParentArtifactID string `json:"parent_artifact_id,omitempty"`
	// DocType tags planning and review artifacts (spec, ticket, story, review, walkthrough, brief, plan).
	DocType  string `json:"doc_type,omitempty"`
	TaskID   string `json:"task_id,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
	// PageID is set for a file put inside a page. Whoever can see the page can see it.
	PageID   string  `json:"page_id,omitempty"`
	Icon     string  `json:"icon"`
	Position float64 `json:"position"`
	// Shared is its own switch. Open is what comes of it: a page is only as open as its notebook or parent.
	Shared          bool       `json:"shared"`
	Open            bool       `json:"open"`
	TrashedAt       *time.Time `json:"trashed_at,omitempty"`
	NotebookTrashed bool       `json:"-"`
	Revision        int64      `json:"-"`
	SHA256          string     `json:"-"`
	BlobKey         string     `json:"-"`
}

// Trashed holds for something in Trash itself or through its notebook or page.
func (a Artifact) Trashed() bool { return a.TrashedAt != nil || a.NotebookTrashed }

type ArtifactVersion struct {
	Version             int64     `json:"version"`
	Size                int64     `json:"size"`
	SHA256              string    `json:"sha256"`
	SavedByUserID       string    `json:"saved_by_user_id"`
	ActorBotID          string    `json:"actor_bot_id,omitempty"`
	ActorRunID          string    `json:"actor_run_id,omitempty"`
	ActorKind           string    `json:"actor_kind,omitempty"`
	ActorAgentLabel     string    `json:"actor_agent_label,omitempty"`
	ActorConversationID string    `json:"actor_conversation_id,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	BlobKey             string    `json:"-"`
}

type ArtifactFilter struct {
	Cursor string
	Limit  int
	// Trash lists what is in Trash in place of what isn't.
	Trash    bool
	TaskID   string
	ThreadID string
	DocType  string
}

type ArtifactPage struct {
	Artifacts  []Artifact `json:"artifacts"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

type ArtifactCreateInput struct {
	UserID   string
	SpaceID  string
	ID       string
	Name     string
	MIME     string
	Path     string
	UploadID string

	Notebook         bool
	NotebookID       string
	ParentArtifactID string
	DocType          string
	TaskID           string
	ThreadID         string
	// PageID puts a file inside a page in place of the Library's lists.
	PageID   string
	Icon     string
	Position float64
	// Shared is left out for a page that follows its notebook, or a private one outside any.
	Shared *bool

	ActorKind           string
	ActorAgentLabel     string
	ActorConversationID string
}

type ArtifactVersionInput struct {
	UserID              string
	SpaceID             string
	ArtifactID          string
	Version             int64
	UploadID            string
	ActorKind           string
	ActorAgentLabel     string
	ActorConversationID string
}

type ArtifactWrite struct {
	Artifact    Artifact
	Created     bool
	DiscardKeys []string
	RetireKeys  []string
}

const artifactSelect = `SELECT a.id,a.space_id,a.name,a.mime,a.path,v.byte_size,a.current_version,a.last_version,
	(SELECT count(*) FROM space_artifact_versions c WHERE c.artifact_id=a.id),
	a.created_by,a.updated_by,a.created_at,a.updated_at,
	a.notebook,COALESCE(a.notebook_id,''),COALESCE(a.parent_artifact_id,''),a.doc_type,COALESCE(a.task_id,''),a.thread_id,
	COALESCE(a.page_id,''),a.icon,a.position,a.shared,` + artifactOpen + `,
	a.trashed_at,anc_info.ancestor_trashed,
	a.revision,v.sha256,v.blob_key
	FROM space_artifacts a JOIN space_artifact_versions v ON v.artifact_id=a.id AND v.version=a.current_version` + artifactAround

// artifactAround walks the full ancestor chain (page_id, parent_artifact_id, notebook_id) up to 32 levels
// so open, trashed, and run-hidden checks hold across arbitrary nesting depth.
const artifactAround = ` CROSS JOIN LATERAL (
	WITH RECURSIVE anc AS (
		SELECT a.id, a.shared, a.trashed_at, a.page_id, a.parent_artifact_id, a.notebook_id, 0 AS depth
		UNION ALL
		SELECT p.id, p.shared, p.trashed_at, p.page_id, p.parent_artifact_id, p.notebook_id, anc.depth + 1
		FROM anc
		JOIN space_artifacts p ON p.id = COALESCE(anc.page_id, anc.parent_artifact_id, anc.notebook_id)
		WHERE anc.depth < 32
	)
	SELECT
		NOT EXISTS (
			SELECT 1 FROM anc
			WHERE (anc.depth = 0 AND anc.page_id IS NULL AND NOT anc.shared)
			   OR (anc.depth > 0 AND NOT anc.shared)
		) AS is_open,
		EXISTS (
			SELECT 1 FROM anc
			WHERE anc.depth > 0 AND anc.trashed_at IS NOT NULL
		) AS ancestor_trashed,
		EXISTS (
			SELECT 1 FROM anc
			WHERE misty_run_hides('page', anc.id, current_setting('app.run_owner', true))
		) AS run_hidden
) anc_info`

// artifactOpen holds for what everyone in the Space may see.
const artifactOpen = `anc_info.is_open`

func scanArtifact(row interface{ Scan(...any) error }) (Artifact, error) {
	var out Artifact
	err := row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.MIME, &out.Path, &out.Size, &out.CurrentVersion, &out.LastVersion, &out.VersionCount,
		&out.CreatedBy, &out.UpdatedBy, &out.CreatedAt, &out.UpdatedAt,
		&out.Notebook, &out.NotebookID, &out.ParentArtifactID, &out.DocType, &out.TaskID, &out.ThreadID,
		&out.PageID, &out.Icon, &out.Position, &out.Shared, &out.Open, &out.TrashedAt, &out.NotebookTrashed,
		&out.Revision, &out.SHA256, &out.BlobKey)
	return out, err
}

const artifactVersionSelect = `SELECT version,byte_size,sha256,saved_by_user_id,actor_bot_id,actor_run_id,actor_kind,actor_agent_label,actor_conversation_id,created_at,blob_key FROM space_artifact_versions`

func scanArtifactVersion(row interface{ Scan(...any) error }) (ArtifactVersion, error) {
	var out ArtifactVersion
	err := row.Scan(&out.Version, &out.Size, &out.SHA256, &out.SavedByUserID, &out.ActorBotID, &out.ActorRunID, &out.ActorKind, &out.ActorAgentLabel, &out.ActorConversationID, &out.CreatedAt, &out.BlobKey)
	return out, err
}

func stripForeignArtifactBotAttribution(v *ArtifactVersion, viewerUserID string) {
	if v.SavedByUserID == "" || v.SavedByUserID != viewerUserID {
		v.ActorBotID = ""
		v.ActorRunID = ""
		v.ActorAgentLabel = ""
		v.ActorConversationID = ""
	}
}

// artifactTx reads something the person may see. Someone else's private page is not there for them at all.
func artifactTx(ctx context.Context, tx *sql.Tx, userID, spaceID, artifactID string, lock bool) (Artifact, error) {
	if !ValidArtifactID(artifactID) || userID == "" {
		return Artifact{}, ErrArtifactNotFound
	}
	if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
		return Artifact{}, err
	}
	if lock {
		var found string
		err := tx.QueryRowContext(ctx, `SELECT id FROM space_artifacts WHERE id=$1 AND space_id=$2 FOR UPDATE`, artifactID, spaceID).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return Artifact{}, ErrArtifactNotFound
		}
		if err != nil {
			return Artifact{}, err
		}
	}
	out, err := scanArtifact(tx.QueryRowContext(ctx, artifactSelect+` WHERE a.id=$1 AND a.space_id=$2 AND misty_sees_artifact(a.id,$3)`,
		artifactID, spaceID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, ErrArtifactNotFound
	}
	return out, err
}

func artifactVersionTx(ctx context.Context, tx *sql.Tx, artifactID string, version int64) (ArtifactVersion, error) {
	out, err := scanArtifactVersion(tx.QueryRowContext(ctx, artifactVersionSelect+` WHERE artifact_id=$1 AND version=$2`, artifactID, version))
	if errors.Is(err, sql.ErrNoRows) {
		return ArtifactVersion{}, ErrArtifactNotFound
	}
	return out, err
}

func normalizeArtifactNameTx(ctx context.Context, tx *sql.Tx, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 || !utf8.ValidString(raw) || strings.ContainsAny(raw, "/\\") {
		return "", ErrLibraryInvalid
	}
	for _, r := range raw {
		if unicode.IsControl(r) || hiddenNameRune(r) {
			return "", ErrLibraryInvalid
		}
	}
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT normalize($1::text, NFC)`, raw).Scan(&name); err != nil {
		return "", err
	}
	if len(name) < 1 || len(name) > 255 || name == "." || name == ".." {
		return "", ErrLibraryInvalid
	}
	return name, nil
}

func hiddenNameRune(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) ||
		(r >= 0x200B && r <= 0x200D) || r == 0x2060 || r == 0xFEFF
}

func normalizeArtifactMIME(raw string) (string, error) {
	mime := strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	if mime == "" {
		return ArtifactBlobMIME, nil
	}
	if !artifactMIMEPattern.MatchString(mime) {
		return "", ErrLibraryInvalid
	}
	return mime, nil
}

func validArtifactTag(value string, most int) bool {
	if len(value) > most || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func requireArtifactRemoveTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact) error {
	if artifact.CreatedBy == userID {
		return requireArtifactWriteTx(ctx, tx, userID, spaceID)
	}
	return requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionArtifactsManage)
}

func artifactSourceID(artifactID string, version int64) string {
	return fmt.Sprintf("%s#%d", artifactID, version)
}

type artifactVersionActor struct {
	Kind           string
	AgentLabel     string
	ConversationID string
}

func normalizeArtifactDocType(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "", "spec", "ticket", "story", "review", "walkthrough", "brief", "plan", "canvas", "html":
		return trimmed, nil
	default:
		return "", ErrLibraryInvalid
	}
}

func normalizeArtifactActorKind(raw string, hasAgent bool) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agent":
		return "agent"
	case "agents":
		return "agents"
	case "external":
		return "external"
	case "you":
		if hasAgent {
			return "agent"
		}
		return "you"
	default:
		if hasAgent {
			return "agent"
		}
		return "you"
	}
}

func insertArtifactVersionTx(ctx context.Context, tx *sql.Tx, spaceID, artifactID string, version int64, blob artifactBlob, userID string, meta ...artifactVersionActor) error {
	actor := BotActorFromContext(ctx)
	var extra artifactVersionActor
	if len(meta) > 0 {
		extra = meta[0]
	}
	hasAgent := actor.BotID != "" || actor.RunID != "" || agentKey(ctx) != ""
	actorKind := normalizeArtifactActorKind(extra.Kind, hasAgent)
	agentLabel := strings.TrimSpace(extra.AgentLabel)
	if len(agentLabel) > 128 {
		agentLabel = agentLabel[:128]
	}
	convID := strings.TrimSpace(extra.ConversationID)
	if len(convID) > 128 {
		convID = convID[:128]
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_artifact_versions(artifact_id,space_id,version,sha256,byte_size,blob_key,saved_by_user_id,actor_bot_id,actor_run_id,actor_kind,actor_agent_label,actor_conversation_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		artifactID, spaceID, version, blob.sha, blob.size, blob.key, userID, actor.BotID, actor.RunID, actorKind, agentLabel, convID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_storage_contributions(id,space_id,user_id,file_id,source_kind,source_id,logical_bytes,state)
		VALUES($1,$2,$3,NULL,'artifact',$4,$5,'active')
		ON CONFLICT (space_id,user_id,source_kind,source_id) DO UPDATE SET logical_bytes=EXCLUDED.logical_bytes,state='active',released_at=NULL,updated_at=NOW()`,
		"contribution_"+uuid.NewString(), spaceID, userID, artifactSourceID(artifactID, version), blob.size); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_storage_usage SET used_bytes=used_bytes+$1,version=version+1,updated_at=NOW() WHERE space_id=$2`, blob.size, spaceID)
	return err
}

func releaseArtifactContributionsTx(ctx context.Context, tx *sql.Tx, spaceID string, sourceIDs []string) error {
	if len(sourceIDs) == 0 {
		return nil
	}
	var released int64
	if err := tx.QueryRowContext(ctx, `WITH released AS (
		UPDATE space_storage_contributions SET state='released',released_at=NOW(),updated_at=NOW()
		WHERE space_id=$1 AND source_kind='artifact' AND source_id=ANY($2) AND state IN ('active','recovery')
		RETURNING logical_bytes)
		SELECT COALESCE(sum(logical_bytes),0) FROM released`, spaceID, pq.Array(sourceIDs)).Scan(&released); err != nil {
		return err
	}
	if released == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_storage_usage SET used_bytes=GREATEST(0,used_bytes-$1),version=version+1,updated_at=NOW() WHERE space_id=$2`, released, spaceID)
	return err
}

func dropArtifactVersionsTx(ctx context.Context, tx *sql.Tx, spaceID, artifactID, condition string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `DELETE FROM space_artifact_versions WHERE artifact_id=$1 `+condition+` RETURNING version,blob_key`,
		append([]any{artifactID}, args...)...)
	if err != nil {
		return nil, err
	}
	sources, keys, seen := []string{}, []string{}, map[string]bool{}
	for rows.Next() {
		var version int64
		var key string
		if err := rows.Scan(&version, &key); err != nil {
			rows.Close()
			return nil, err
		}
		sources = append(sources, artifactSourceID(artifactID, version))
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return keys, releaseArtifactContributionsTx(ctx, tx, spaceID, sources)
}

func recordArtifactChangedTx(ctx context.Context, tx *sql.Tx, spaceID, userID string, artifact Artifact) error {
	payload := map[string]any{"artifact": artifact}
	// Whoever has the file open takes in what an agent saved, which didn't pass through their live room.
	if agentKey(ctx) != "" {
		payload["by_agent"] = true
	}
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.changed", artifact.ID, payload)
	return err
}

func encodeArtifactCursor(artifact Artifact) string {
	return base64.RawURLEncoding.EncodeToString([]byte(artifact.UpdatedAt.UTC().Format(time.RFC3339Nano) + "|" + artifact.ID))
}

func decodeArtifactCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", ErrLibraryInvalid
	}
	at, id, found := strings.Cut(string(raw), "|")
	if !found || !ValidArtifactID(id) {
		return time.Time{}, "", ErrLibraryInvalid
	}
	parsed, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, "", ErrLibraryInvalid
	}
	return parsed, id, nil
}
