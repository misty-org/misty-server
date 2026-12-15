package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"path"
	"strings"

	"github.com/google/uuid"
)

// IDs and byte locations of private sources are never written into the destination.
type LibrarySource struct {
	Kind           string `json:"kind"`
	SpaceID        string `json:"space_id,omitempty"`
	ID             string `json:"id"`
	Version        int64  `json:"version"`
	ConversationID string `json:"conversation_id,omitempty"`
	Path           string `json:"path,omitempty"`
}

type LibraryCopy struct {
	Source       LibrarySource `json:"source"`
	Destination  string        `json:"destination"` // "personal" or the exact Space ID
	Nonce        string        `json:"nonce"`
	Confirmation string        `json:"confirmation,omitempty"`
}

type LibraryDestination struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Audience string `json:"audience"`
}

type LibraryReview struct {
	Name         string             `json:"name"`
	MIME         string             `json:"mime"`
	Size         int64              `json:"size"`
	Version      int64              `json:"version"`
	Destination  LibraryDestination `json:"destination"`
	Confirmation string             `json:"confirmation"`
	Key          string             `json:"-"`
	SHA256       string             `json:"-"`
	Response     []byte             `json:"-"`
	Chunks       []string           `json:"-"`
}

func libraryDestinationTx(ctx context.Context, tx *sql.Tx, actor, id string) (LibraryDestination, error) {
	if id == "personal" {
		_, err := personalDomainTx(ctx, tx, actor)
		return LibraryDestination{id, "My Library", "Only you"}, err
	}
	if err := requireArtifactWriteTx(ctx, tx, actor, id); err != nil {
		return LibraryDestination{}, err
	}
	var name string
	err := tx.QueryRowContext(ctx, `SELECT s.name FROM spaces s JOIN space_members m ON m.space_id=s.id WHERE s.id=$1 AND m.user_id=$2 FOR SHARE OF s,m`, id, actor).Scan(&name)
	return LibraryDestination{id, name, "Everyone in " + name}, err
}

func (db *Database) LibraryDestinations(ctx context.Context, actor string) ([]LibraryDestination, error) {
	var out []LibraryDestination
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		personal, err := libraryDestinationTx(ctx, tx, actor, "personal")
		if err != nil {
			return err
		}
		out = append(out, personal)
		rows, err := tx.QueryContext(ctx, `SELECT space_id FROM space_members WHERE user_id=$1 ORDER BY space_id`, actor)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			dest, err := libraryDestinationTx(ctx, tx, actor, id)
			if errors.Is(err, ErrLibraryForbidden) {
				continue
			}
			if err != nil {
				return err
			}
			out = append(out, dest)
		}
		return nil
	})
	return out, err
}

type LibraryOutput struct {
	Path   string   `json:"path"`
	Size   int64    `json:"size"`
	Chunks []string `json:"chunks"`
}

func (db *Database) outputSourceTx(ctx context.Context, tx *sql.Tx, actor string, s LibrarySource) (LibraryReview, error) {
	var out LibraryReview
	if !strings.HasPrefix(s.Path, "outputs/") || path.Clean(s.Path) != s.Path || strings.Contains(s.Path, "\\") {
		return out, ErrLibraryInvalid
	}
	ch, _, err := agentThreadAccessTx(ctx, tx, actor, s.SpaceID, s.ConversationID, s.ID, true)
	if err != nil {
		return out, err
	}
	if ch.outsider {
		return out, ErrLibraryForbidden
	}
	var stored []byte
	var maker string
	err = tx.QueryRowContext(ctx, `SELECT body,created_by FROM space_agent_thread_manifests WHERE thread_id=$1 AND version=$2 AND space_id=$3 FOR SHARE`, s.ID, s.Version, s.SpaceID).Scan(&stored, &maker)
	if err != nil {
		return out, err
	}
	if maker != actor {
		if err := requireSpacePermissionTx(ctx, tx, actor, s.SpaceID, PermissionArtifactsManage); err != nil {
			return out, err
		}
	}
	plain, err := db.openAtRest("space_agent_thread_manifests", "body", agentManifestRow(s.ID, s.Version), stored)
	if err != nil {
		return out, err
	}
	var body struct {
		Files []LibraryOutput `json:"files"`
	}
	if json.Unmarshal(plain, &body) != nil {
		return out, ErrLibraryInvalid
	}
	for _, file := range body.Files {
		if file.Path != s.Path {
			continue
		}
		if len(out.Chunks) > 0 || file.Size <= 0 || file.Size > MaxArtifactBytes || len(file.Chunks) == 0 || len(file.Chunks) > MaxAgentManifestChunks {
			return out, ErrLibraryInvalid
		}
		for _, chunk := range file.Chunks {
			if !AgentChunkHash(chunk) {
				return out, ErrLibraryInvalid
			}
		}
		out.Name = path.Base(s.Path)
		out.MIME, _, _ = mime.ParseMediaType(mime.TypeByExtension(path.Ext(out.Name)))
		if out.MIME == "" {
			out.MIME = ArtifactBlobMIME
		}
		out.Size, out.Chunks = file.Size, file.Chunks
	}
	if len(out.Chunks) == 0 {
		return out, ErrArtifactNotFound
	}
	return out, nil
}

func (db *Database) librarySourceTx(ctx context.Context, tx *sql.Tx, actor string, in LibraryCopy) (LibraryReview, error) {
	s := in.Source
	var out LibraryReview
	if s.ID == "" || s.Version <= 0 || in.Destination == "" {
		return out, ErrLibraryInvalid
	}
	if s.Kind == "result" {
		if s.Path != "" || s.ConversationID == "" {
			return out, ErrLibraryInvalid
		}
		return db.resultSourceTx(ctx, tx, actor, in)
	}
	if s.Kind != "output" && (s.Path != "" || s.ConversationID != "") {
		return out, ErrLibraryInvalid
	}
	// A write role alone never authorizes export from a Space.
	if s.Kind != "personal" && s.SpaceID != in.Destination {
		if err := requireSpacePermissionTx(ctx, tx, actor, s.SpaceID, PermissionArtifactsManage); err != nil {
			return out, err
		}
	}
	var a Artifact
	var v ArtifactVersion
	var err error
	switch s.Kind {
	case "output":
		return db.outputSourceTx(ctx, tx, actor, s)
	case "attachment":
		if s.Version != 1 {
			return out, ErrLibraryInvalid
		}
		var d LibraryDownload
		if err := messageAttachmentDownloadTx(ctx, tx, actor, s.SpaceID, s.ID, &d); err != nil {
			return out, err
		}
		var uploader string
		if err := tx.QueryRowContext(ctx, `SELECT uploader_user_id FROM space_message_attachments WHERE id=$1 AND space_id=$2 AND lifecycle_state='ready' FOR SHARE`, s.ID, s.SpaceID).Scan(&uploader); err != nil {
			return out, err
		}
		if uploader != actor {
			if err := requireSpacePermissionTx(ctx, tx, actor, s.SpaceID, PermissionArtifactsManage); err != nil {
				return out, err
			}
		}
		typ, _, _ := mime.ParseMediaType(d.MIMEType)
		if typ == "" {
			typ = ArtifactBlobMIME
		}
		return LibraryReview{Name: d.Filename, MIME: typ, Size: d.ByteSize, SHA256: d.SHA256, Key: d.ObjectKey}, nil
	case "personal":
		if s.SpaceID != "" {
			return out, ErrLibraryInvalid
		}
		a, err = personalArtifactTx(ctx, tx, actor, s.ID, true)
		if err == nil {
			v, err = personalVersionTx(ctx, tx, a, s.Version)
		}
	case "space":
		a, err = artifactTx(ctx, tx, actor, s.SpaceID, s.ID, true)
		if err == nil {
			v, err = artifactVersionTx(ctx, tx, a.ID, s.Version)
		}
		if err == nil {
			err = requireLibraryExportOriginTx(ctx, tx, actor, a, v)
		}
		if err == nil {
			err = artifactBlobReadyTx(ctx, tx, v.BlobKey)
		}
	default:
		return out, ErrLibraryInvalid
	}
	if err != nil {
		return out, err
	}
	return LibraryReview{Name: a.Name, MIME: a.MIME, Size: v.Size, SHA256: v.SHA256, Key: v.BlobKey}, nil
}

func libraryFingerprint(parts ...any) string {
	body, _ := json.Marshal(parts)
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:])
}

func (db *Database) reviewLibraryCopyTx(ctx context.Context, tx *sql.Tx, actor string, in LibraryCopy) (LibraryReview, error) {
	nonce, err := uuid.Parse(in.Nonce)
	if err != nil || nonce.String() != in.Nonce || nonce == uuid.Nil {
		return LibraryReview{}, ErrLibraryInvalid
	}
	out, err := db.librarySourceTx(ctx, tx, actor, in)
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryReview{}, ErrArtifactNotFound
	}
	if err != nil {
		return LibraryReview{}, err
	}
	out.Name, err = normalizeArtifactNameTx(ctx, tx, out.Name)
	if err != nil {
		return LibraryReview{}, err
	}
	out.MIME, err = normalizeArtifactMIME(out.MIME)
	if err != nil {
		return LibraryReview{}, err
	}
	out.Destination, err = libraryDestinationTx(ctx, tx, actor, in.Destination)
	if err != nil {
		return LibraryReview{}, err
	}
	out.Version = in.Source.Version
	out.Confirmation = libraryFingerprint(actor, in.Nonce, in.Source, out, out.SHA256, out.Chunks)
	return out, nil
}

func (db *Database) ReviewLibraryCopy(ctx context.Context, actor string, in LibraryCopy) (out LibraryReview, err error) {
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var e error
		out, e = db.reviewLibraryCopyTx(ctx, tx, actor, in)
		return e
	})
	return
}

// Re-authorize after staging. A failed or retried request cannot create an
// extra version or consume additional quota. The caller retires unused staging.
func (db *Database) CommitLibraryCopy(ctx context.Context, actor string, in LibraryCopy, key, sha string) (out Artifact, err error) {
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		// Match savePersonalTx's lock order so an edit cannot wait for a
		// source row held by a copy that is waiting for the same storage lock.
		if in.Source.Kind == "personal" {
			if err := lockAccountStorageTx(ctx, tx, actor); err != nil {
				return err
			}
		}
		review, err := db.reviewLibraryCopyTx(ctx, tx, actor, in)
		if err != nil {
			return err
		}
		if review.Confirmation != in.Confirmation || review.SHA256 != "" && review.SHA256 != sha {
			return ErrLibraryConflict
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "copy:"+actor+":"+in.Nonce); err != nil {
			return err
		}
		var fingerprint, id string
		err = tx.QueryRowContext(ctx, `SELECT fingerprint,result_id FROM library_copy_operations WHERE actor_id=$1 AND nonce=$2`, actor, in.Nonce).Scan(&fingerprint, &id)
		if err == nil {
			if fingerprint != review.Confirmation {
				return ErrLibraryConflict
			}
			if in.Destination == "personal" {
				out, err = personalArtifactTx(ctx, tx, actor, id, false)
			} else {
				out, err = artifactTx(ctx, tx, actor, in.Destination, id, false)
			}
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id = "art_" + uuid.NewString()
		if in.Destination == "personal" {
			out, err = savePersonalTx(ctx, tx, actor, PersonalArtifactInput{ID: id, Version: 1, Name: review.Name, MIME: review.MIME, ObjectKey: key, SHA256: sha, Size: review.Size})
		} else {
			out, err = writeSpaceCopyTx(ctx, tx, actor, in.Destination, id, review, key, sha)
		}
		if err != nil {
			return err
		}
		// Staging, quota reservation and object registration may block while
		// a role or an export grant changes. Roll back the entire new copy if
		// either audience no longer authorizes this exact reviewed version.
		latest, err := db.reviewLibraryCopyTx(ctx, tx, actor, in)
		if err != nil {
			return err
		}
		if latest.Confirmation != review.Confirmation {
			return ErrLibraryConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO library_copy_operations(actor_id,nonce,fingerprint,result_id) VALUES($1,$2,$3,$4)`, actor, in.Nonce, review.Confirmation, id)
		return err
	})
	return
}

func writeSpaceCopyTx(ctx context.Context, tx *sql.Tx, actor, spaceID, id string, review LibraryReview, key, sha string) (Artifact, error) {
	if err := prepareStorageReservationTx(ctx, tx, actor, spaceID); err != nil {
		return Artifact{}, err
	}
	if err := RequireStorageRoomTx(ctx, tx, actor, spaceID, review.Size); err != nil {
		return Artifact{}, err
	}
	domain, err := spaceSecurityDomainTx(ctx, tx, spaceID)
	if err != nil {
		return Artifact{}, err
	}
	blob, err := registerLibraryObjectTx(ctx, tx, domain, artifactBlob{key: key, sha: sha, size: review.Size})
	if err != nil {
		return Artifact{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_artifacts(id,space_id,name,mime,current_version,last_version,created_by,updated_by)
 VALUES($1,$2,$3,$4,1,1,$5,$5)`, id, spaceID, review.Name, review.MIME, actor); err != nil {
		return Artifact{}, err
	}
	if err := insertArtifactVersionTx(ctx, tx, spaceID, id, 1, blob, actor, "", ""); err != nil {
		return Artifact{}, err
	}
	a, err := artifactTx(ctx, tx, actor, spaceID, id, false)
	if err != nil {
		return Artifact{}, err
	}
	return a, recordArtifactChangedTx(ctx, tx, spaceID, actor, a)
}

// Export exactly the completed assistant message. Never serialize the turn,
// tool events, prompts, workspace paths, checkpoints or native session.
func (db *Database) resultSourceTx(ctx context.Context, tx *sql.Tx, actor string, in LibraryCopy) (LibraryReview, error) {
	var out LibraryReview
	s := in.Source
	channel, _, err := agentThreadAccessTx(ctx, tx, actor, s.SpaceID, s.ConversationID, s.ID, true)
	if err != nil {
		return out, err
	}
	env, err := agentEnvironmentTx(ctx, tx, channel, actor, s.ID)
	if err != nil {
		return out, err
	}
	if env.State != "legacy" && env.State != "enforced" {
		return out, ErrLibraryForbidden
	}
	if env.OwnerKind != "personal" && in.Destination != s.SpaceID {
		if len(env.Bindings) > 0 {
			return out, ErrLibraryForbidden
		}
		if err := requireSpacePermissionTx(ctx, tx, actor, s.SpaceID, PermissionArtifactsManage); err != nil {
			return out, err
		}
		// An earlier connector must not become exportable when detached. For
		// historical rows, a replaced grant has no verifiable prior provenance.
		var restricted bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_messages
			WHERE thread_id=$1 AND seq=$2 AND kind='agent' AND runner_user_id=$3
			AND COALESCE(space_result_only,$4))`, s.ID, s.Version, actor, env.Revision > 1).Scan(&restricted); err != nil {
			return out, err
		}
		if restricted {
			return out, ErrLibraryForbidden
		}
	}
	msg, err := db.scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages m
 WHERE thread_id=$1 AND seq=$2 AND kind='agent' AND runner_user_id=$3 AND stopped_by IS NULL
 AND NOT EXISTS(SELECT FROM space_agent_leases l WHERE l.thread_id=m.thread_id AND l.turn_id=m.id) FOR SHARE`, s.ID, s.Version, actor))
	if err != nil {
		return out, err
	}
	var body struct {
		Done    bool
		Message struct{ Role, Content, State string }
	}
	if json.Unmarshal(msg.Body, &body) != nil || !body.Done || body.Message.Role != "assistant" || body.Message.State != "completed" || strings.TrimSpace(body.Message.Content) == "" {
		return out, ErrLibraryInvalid
	}
	out.Response = []byte(body.Message.Content)
	out.Name = "Response.md"
	out.MIME = "text/markdown"
	out.Size = int64(len(out.Response))
	digest := sha256.Sum256(out.Response)
	out.SHA256 = hex.EncodeToString(digest[:])
	return out, nil
}
