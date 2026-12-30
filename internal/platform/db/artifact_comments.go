package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	ArtifactCommentStatusOpen     = "open"
	ArtifactCommentStatusResolved = "resolved"

	PushCodeCommentMention = "comment_mention"

	maxArtifactCommentsPerArtifact = 500
	maxArtifactRepliesPerThread    = 500
	maxArtifactCommentBodyRunes    = 10000
	maxArtifactCommentAnchorBytes  = 8192
	maxArtifactCommentMentions     = 50
	defaultSpaceCommentLimit       = 100
	maxSpaceCommentLimit           = 250
)

var validArtifactCommentTypes = []string{
	"page", "doc", "sheet", "slide", "whiteboard", "html", "file",
}

var validArtifactAnchorKinds = []string{
	"", "general", "text", "cell", "slide", "canvas", "html",
}

type ArtifactCommentReply struct {
	ID           string    `json:"id"`
	ThreadID     string    `json:"thread_id"`
	SpaceID      string    `json:"space_id"`
	ArtifactID   string    `json:"artifact_id"`
	AuthorUserID string    `json:"author_user_id,omitempty"`
	AuthorName   string    `json:"author_name,omitempty"`
	Body         string    `json:"body"`
	Mentions     []string  `json:"mentions"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	CanDelete    bool      `json:"can_delete"`
	// ActorBotID and ActorRunID record agent attribution without leaking to teammates.
	ActorBotID string `json:"-"`
	ActorRunID string `json:"-"`
}

type ArtifactCommentThread struct {
	ID             string                 `json:"id"`
	SpaceID        string                 `json:"space_id"`
	ArtifactID     string                 `json:"artifact_id"`
	ArtifactName   string                 `json:"artifact_name,omitempty"`
	ArtifactType   string                 `json:"artifact_type"`
	Anchor         json.RawMessage        `json:"anchor"`
	AuthorUserID   string                 `json:"author_user_id,omitempty"`
	AuthorName     string                 `json:"author_name,omitempty"`
	Body           string                 `json:"body"`
	Mentions       []string               `json:"mentions"`
	Status         string                 `json:"status"`
	ResolvedBy     string                 `json:"resolved_by,omitempty"`
	ResolvedByName string                 `json:"resolved_by_name,omitempty"`
	ResolvedAt     *time.Time             `json:"resolved_at,omitempty"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	CanDelete      bool                   `json:"can_delete"`
	Replies        []ArtifactCommentReply `json:"replies"`
	ActorBotID     string                 `json:"-"`
	ActorRunID     string                 `json:"-"`
}

type ArtifactCommentCreateInput struct {
	ArtifactType string          `json:"artifact_type"`
	Anchor       json.RawMessage `json:"anchor"`
	Body         string          `json:"body"`
	Mentions     []string        `json:"mentions"`
}

type ArtifactCommentReplyInput struct {
	Body     string   `json:"body"`
	Mentions []string `json:"mentions"`
}

type PageCommentMentionInput struct {
	ThreadID string   `json:"thread_id"`
	ReplyID  string   `json:"reply_id"`
	Body     string   `json:"body"`
	Quote    string   `json:"quote"`
	Mentions []string `json:"mentions"`
}

type ArtifactCommentMentionResult struct {
	SpaceID          string
	ArtifactID       string
	ArtifactName     string
	ThreadID         string
	ReplyID          string
	ActorUserID      string
	ActorName        string
	MentionedUserIDs []string
	Excerpt          string
	Source           string
}

type CommentMentionPushDigest struct {
	Count int
	Space string
	From  []string
	Quiet bool
}

func normalizeArtifactCommentBody(raw string) (string, error) {
	body := strings.TrimSpace(raw)
	if body == "" || !utf8.ValidString(body) || utf8.RuneCountInString(body) > maxArtifactCommentBodyRunes {
		return "", ErrSpaceInvalid
	}
	return body, nil
}

func normalizeArtifactCommentStatusFilter(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "all", nil
	case ArtifactCommentStatusOpen:
		return ArtifactCommentStatusOpen, nil
	case ArtifactCommentStatusResolved:
		return ArtifactCommentStatusResolved, nil
	default:
		return "", ErrSpaceInvalid
	}
}

func normalizeArtifactCommentType(raw string, artifact Artifact) (string, error) {
	cleaned := strings.ToLower(strings.TrimSpace(raw))
	if cleaned == "" {
		return inferArtifactCommentType(artifact), nil
	}
	if !slices.Contains(validArtifactCommentTypes, cleaned) {
		return "", ErrSpaceInvalid
	}
	return cleaned, nil
}

func inferArtifactCommentType(artifact Artifact) string {
	ext := strings.ToLower(filepath.Ext(artifact.Name))
	mime := strings.ToLower(artifact.MIME)
	switch {
	case artifact.Notebook || ext == ".page" || ext == ".md" || ext == ".markdown":
		return "page"
	case ext == ".docx" || ext == ".doc" || ext == ".odt" || ext == ".rtf":
		return "doc"
	case ext == ".xlsx" || ext == ".xls" || ext == ".ods" || ext == ".csv":
		return "sheet"
	case ext == ".pptx" || ext == ".ppt" || ext == ".odp":
		return "slide"
	case ext == ".excalidraw" || ext == ".whiteboard" || ext == ".board" || strings.Contains(mime, "excalidraw"):
		return "whiteboard"
	case ext == ".html" || ext == ".htm" || mime == "text/html":
		return "html"
	default:
		return "file"
	}
}

func normalizeArtifactCommentAnchor(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{"kind":"general"}`), nil
	}
	if len(trimmed) > maxArtifactCommentAnchorBytes {
		return nil, ErrSpaceInvalid
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return nil, ErrSpaceInvalid
	}
	if rawKind, ok := obj["kind"]; ok {
		kind, ok := rawKind.(string)
		if !ok || !slices.Contains(validArtifactAnchorKinds, kind) {
			return nil, ErrSpaceInvalid
		}
		if kind == "" {
			obj["kind"] = "general"
		}
	} else {
		obj["kind"] = "general"
	}
	encoded, err := json.Marshal(obj)
	if err != nil || len(encoded) > maxArtifactCommentAnchorBytes {
		return nil, ErrSpaceInvalid
	}
	return json.RawMessage(encoded), nil
}

func canDeleteArtifactComment(authorID, userID string, access *memberAccess, isAgent bool) bool {
	if isAgent || userID == "" {
		return false
	}
	if authorID != "" && authorID == userID {
		return true
	}
	return access != nil && (access.owner || access.base.Has(PermissionArtifactsManage))
}

func resolveCommentMentionsTx(ctx context.Context, tx *sql.Tx, spaceID, artifactID, actorID, body string, explicit []string) ([]string, error) {
	names := mentionedNames(body)
	explicitIDs := make([]string, 0, min(len(explicit), maxArtifactCommentMentions))
	explicitNames := make([]string, 0, min(len(explicit), maxArtifactCommentMentions))
	for _, raw := range explicit {
		if len(explicitIDs)+len(explicitNames) >= maxArtifactCommentMentions {
			break
		}
		item := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if item == "" {
			continue
		}
		explicitIDs = append(explicitIDs, item)
		explicitNames = append(explicitNames, strings.ToLower(item))
	}
	allNames := append([]string{}, names...)
	for _, name := range explicitNames {
		if !slices.Contains(allNames, name) {
			allNames = append(allNames, name)
		}
	}
	if len(allNames) == 0 && len(explicitIDs) == 0 {
		return []string{}, nil
	}
	ids, err := idsTx(ctx, tx, `SELECT DISTINCT u.id
		FROM space_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.space_id = $1
		  AND u.id <> $2
		  AND misty_sees_artifact($3, u.id)
		  AND (lower(u.username) = ANY($4) OR u.id = ANY($5))
		ORDER BY u.id
		LIMIT $6`,
		spaceID, actorID, artifactID, pq.Array(allNames), pq.Array(explicitIDs), maxArtifactCommentMentions)
	if err != nil {
		return nil, err
	}
	if ids == nil {
		return []string{}, nil
	}
	return ids, nil
}

func recordCommentMentionsTx(
	ctx context.Context,
	tx *sql.Tx,
	spaceID string,
	artifact Artifact,
	threadID, replyID, actorID, source, body string,
	mentionedIDs []string,
) (*ArtifactCommentMentionResult, error) {
	if len(mentionedIDs) == 0 {
		return nil, nil
	}
	snippet := excerpt(body)
	var actorName string
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, actorID).Scan(&actorName)
	inserted := make([]string, 0, len(mentionedIDs))
	for _, targetID := range mentionedIDs {
		if targetID == "" || targetID == actorID {
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO space_comment_mentions(
				id, space_id, artifact_id, thread_id, reply_id, mentioned_user_id, actor_user_id, source, excerpt
			) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9)
			ON CONFLICT (mentioned_user_id, artifact_id, thread_id, reply_id) DO NOTHING`,
			"cmt_mnt_"+uuid.NewString(), spaceID, artifact.ID, threadID, replyID, targetID, actorID, source, snippet)
		if err != nil {
			return nil, err
		}
		if rows, _ := res.RowsAffected(); rows > 0 {
			inserted = append(inserted, targetID)
		}
	}
	if len(inserted) == 0 {
		return nil, nil
	}
	_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "artifact.comment.mentioned", artifact.ID, map[string]any{
		"artifact_id":        artifact.ID,
		"artifact_name":      artifact.Name,
		"thread_id":          threadID,
		"reply_id":           replyID,
		"source":             source,
		"actor_user_id":      actorID,
		"actor_name":         actorName,
		"mentioned_user_ids": inserted,
		"excerpt":            snippet,
	})
	if err != nil {
		return nil, err
	}
	return &ArtifactCommentMentionResult{
		SpaceID:          spaceID,
		ArtifactID:       artifact.ID,
		ArtifactName:     artifact.Name,
		ThreadID:         threadID,
		ReplyID:          replyID,
		ActorUserID:      actorID,
		ActorName:        actorName,
		MentionedUserIDs: inserted,
		Excerpt:          snippet,
		Source:           source,
	}, nil
}

func loadRepliesForThreadsTx(
	ctx context.Context,
	tx *sql.Tx,
	threadIDs []string,
	userID string,
	access *memberAccess,
	isAgent bool,
) (map[string][]ArtifactCommentReply, error) {
	out := make(map[string][]ArtifactCommentReply, len(threadIDs))
	if len(threadIDs) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id, r.thread_id, r.space_id, r.artifact_id,
			COALESCE(r.author_user_id,''), COALESCE(u.username,''),
			r.body, COALESCE(r.mentions,'{}'::text[]), r.created_at, r.updated_at,
			r.actor_bot_id, r.actor_run_id
		FROM space_artifact_comment_replies r
		LEFT JOIN users u ON u.id = r.author_user_id
		WHERE r.thread_id = ANY($1) AND r.deleted_at IS NULL
		ORDER BY r.created_at ASC, r.id ASC`, pq.Array(threadIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var reply ArtifactCommentReply
		if err := rows.Scan(
			&reply.ID, &reply.ThreadID, &reply.SpaceID, &reply.ArtifactID,
			&reply.AuthorUserID, &reply.AuthorName,
			&reply.Body, pq.Array(&reply.Mentions), &reply.CreatedAt, &reply.UpdatedAt,
			&reply.ActorBotID, &reply.ActorRunID,
		); err != nil {
			return nil, err
		}
		if reply.Mentions == nil {
			reply.Mentions = []string{}
		}
		reply.CanDelete = canDeleteArtifactComment(reply.AuthorUserID, userID, access, isAgent)
		out[reply.ThreadID] = append(out[reply.ThreadID], reply)
	}
	return out, rows.Err()
}
