package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	MaxAgentChunkBytes            = 2 << 20
	MaxAgentManifestBytes         = 4 << 20
	MaxAgentManifestChunks        = 50000
	DefaultAgentFolderVersionPage = 50
	MaxAgentFolderVersionPage     = 100
)

var (
	agentChunkHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ErrAgentNoFolder      = errors.New("the thread has no folder yet")
)

type AgentFolderStaleError struct{ Version int64 }

func (e AgentFolderStaleError) Error() string { return "the thread's folder moved on" }

type AgentChunksMissingError struct{ Missing []string }

func (e AgentChunksMissingError) Error() string {
	return "the manifest names chunks the server doesn't hold"
}

type AgentFolderManifest struct {
	Version int64           `json:"version"`
	Body    json.RawMessage `json:"body"`
}

type AgentFolderVersion struct {
	Version   int64     `json:"version"`
	TurnNonce string    `json:"turn_nonce"`
	CreatedAt time.Time `json:"created_at"`
}

type AgentFolderWrite struct {
	Version      int64
	Expected     int64
	Body         json.RawMessage
	Chunks       []string
	TurnNonce    string
	ConnectionID string
}

type AgentChunkObject struct {
	ObjectKey string
	Size      int64
}

func AgentChunkHash(hash string) bool { return agentChunkHashPattern.MatchString(hash) }

func NewAgentChunkObjectKey() string {
	return "library/" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func agentManifestRow(threadID string, version int64) string {
	return threadID + "#" + strconv.FormatInt(version, 10)
}

func cleanAgentChunkHashes(hashes []string) ([]string, error) {
	if len(hashes) > MaxAgentManifestChunks {
		return nil, ErrSpaceInvalid
	}
	seen := make(map[string]bool, len(hashes))
	out := make([]string, 0, len(hashes))
	for _, hash := range hashes {
		if !AgentChunkHash(hash) {
			return nil, ErrSpaceInvalid
		}
		if !seen[hash] {
			seen[hash] = true
			out = append(out, hash)
		}
	}
	return out, nil
}

func agentThreadChunkKeysTx(ctx context.Context, tx *sql.Tx, threadID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT object_key FROM space_agent_thread_chunks WHERE thread_id=$1`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func missingAgentChunksTx(ctx context.Context, tx *sql.Tx, threadID string, hashes []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT u.h FROM unnest($2::text[]) WITH ORDINALITY AS u(h,i)
		WHERE NOT EXISTS(SELECT 1 FROM space_agent_thread_chunks c WHERE c.thread_id=$1 AND c.hash=u.h)
		ORDER BY u.i`, threadID, pq.Array(hashes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	missing := []string{}
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		missing = append(missing, hash)
	}
	return missing, rows.Err()
}

func (db *Database) MissingAgentChunks(ctx context.Context, userID, spaceID, conversationID, threadID string, hashes []string) ([]string, error) {
	hashes, err := cleanAgentChunkHashes(hashes)
	if err != nil {
		return nil, err
	}
	var missing []string
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		missing, err = missingAgentChunksTx(ctx, tx, threadID, hashes)
		return err
	})
	return missing, err
}

func agentChunkWriteTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, threadID, connectionID string, lock bool) (*agentChannel, error) {
	channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, lock)
	if err != nil {
		return nil, err
	}
	if channel.outsider {
		return nil, ErrAgentProjectMember
	}
	if err := requireLegacyFolderTx(ctx, tx, channel, threadID); err != nil {
		return nil, err
	}
	lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, connectionID)
	if err != nil {
		return nil, err
	}
	if lease.stoppedBy.Valid {
		return nil, ErrAgentRequestStale
	}
	if !lease.importing && !lease.moving {
		if err = validateAgentRunTx(ctx, tx, channel, threadID, lease); err != nil {
			return nil, err
		}
	}
	return channel, nil
}

func agentChunkHeldTx(ctx context.Context, tx *sql.Tx, threadID, hash string) (bool, error) {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_thread_chunks WHERE thread_id=$1 AND hash=$2)`, threadID, hash).Scan(&held)
	return held, err
}

func (db *Database) PrepareAgentChunk(ctx context.Context, userID, spaceID, conversationID, threadID, hash, connectionID string, size int64) (bool, error) {
	if !AgentChunkHash(hash) || size < 1 || size > MaxAgentChunkBytes {
		return false, ErrSpaceInvalid
	}
	held := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := agentChunkWriteTx(ctx, tx, userID, spaceID, conversationID, threadID, connectionID, false); err != nil {
			return err
		}
		var err error
		if held, err = agentChunkHeldTx(ctx, tx, threadID, hash); err != nil || held {
			return err
		}
		return RequireStorageRoomTx(ctx, tx, userID, spaceID, size)
	})
	return held, err
}

func (db *Database) RecordAgentChunk(ctx context.Context, userID, spaceID, conversationID, threadID, hash, connectionID, objectKey string, size int64) (bool, error) {
	if !AgentChunkHash(hash) || size < 1 || size > MaxAgentChunkBytes {
		return false, ErrSpaceInvalid
	}
	stored := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, err := agentChunkWriteTx(ctx, tx, userID, spaceID, conversationID, threadID, connectionID, true)
		if err != nil {
			return err
		}
		held, err := agentChunkHeldTx(ctx, tx, threadID, hash)
		if err != nil || held {
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, size); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_thread_chunks(thread_id,hash,space_id,object_key,byte_size,uploaded_by)
			VALUES($1,$2,$3,$4,$5,$6)`, threadID, hash, channel.spaceID, objectKey, size, userID); err != nil {
			return err
		}
		stored = true
		return syncAgentThreadStorageTx(ctx, tx, channel.spaceID, threadID, userID)
	})
	if err != nil {
		stored = false
	}
	return stored, err
}

func (db *Database) AgentChunk(ctx context.Context, userID, spaceID, conversationID, threadID, hash string) (AgentChunkObject, error) {
	var out AgentChunkObject
	if !AgentChunkHash(hash) {
		return out, ErrSpaceNotFound
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT object_key,byte_size FROM space_agent_thread_chunks WHERE thread_id=$1 AND hash=$2`,
			threadID, hash).Scan(&out.ObjectKey, &out.Size)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return out, err
}

func (db *Database) AgentFolder(ctx context.Context, userID, spaceID, conversationID, threadID string, version int64) (AgentFolderManifest, error) {
	var out AgentFolderManifest
	if version < 0 {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		query := `SELECT version,body FROM space_agent_thread_manifests WHERE thread_id=$1 AND version=$2`
		args := []any{threadID, version}
		if version == 0 {
			query = `SELECT version,body FROM space_agent_thread_manifests WHERE thread_id=$1 ORDER BY version DESC LIMIT 1`
			args = args[:1]
		}
		var stored []byte
		err := tx.QueryRowContext(ctx, query, args...).Scan(&out.Version, &stored)
		if errors.Is(err, sql.ErrNoRows) {
			if version == 0 {
				return ErrAgentNoFolder
			}
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		out.Body, err = db.openAtRest("space_agent_thread_manifests", "body", agentManifestRow(threadID, out.Version), stored)
		return err
	})
	return out, err
}

func (db *Database) AgentFolderVersions(ctx context.Context, userID, spaceID, conversationID, threadID string, before int64, limit int) ([]AgentFolderVersion, error) {
	if limit <= 0 {
		limit = DefaultAgentFolderVersionPage
	}
	if limit > MaxAgentFolderVersionPage {
		limit = MaxAgentFolderVersionPage
	}
	if before <= 0 {
		before = 1<<63 - 1
	}
	versions := []AgentFolderVersion{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT version,turn_nonce,created_at FROM space_agent_thread_manifests
			WHERE thread_id=$1 AND version<$2 ORDER BY version DESC LIMIT $3`, threadID, before, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item AgentFolderVersion
			if err := rows.Scan(&item.Version, &item.TurnNonce, &item.CreatedAt); err != nil {
				return err
			}
			versions = append(versions, item)
		}
		return rows.Err()
	})
	return versions, err
}

func (db *Database) PutAgentFolder(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentFolderWrite) (int64, error) {
	body, err := cleanAgentBody(in.Body, MaxAgentManifestBytes)
	if err != nil {
		return 0, err
	}
	if in.Expected < 0 || in.Version != in.Expected+1 {
		return 0, ErrSpaceInvalid
	}
	nonce, err := cleanAgentNonce(in.TurnNonce)
	if err != nil {
		return 0, err
	}
	chunks, err := cleanAgentChunkHashes(in.Chunks)
	if err != nil {
		return 0, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, err := agentChunkWriteTx(ctx, tx, userID, spaceID, conversationID, threadID, in.ConnectionID, true)
		if err != nil {
			return err
		}
		if err := agentThreadManifestBaseTx(ctx, tx, channel.conversationID, body); err != nil {
			return err
		}
		var current int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(version),0) FROM space_agent_thread_manifests WHERE thread_id=$1`, threadID).
			Scan(&current); err != nil {
			return err
		}
		if current != in.Expected {
			if current == in.Version {
				var sameNonce, sameBy string
				var sameStored []byte
				if err := tx.QueryRowContext(ctx, `SELECT turn_nonce,created_by,body FROM space_agent_thread_manifests WHERE thread_id=$1 AND version=$2`,
					threadID, current).Scan(&sameNonce, &sameBy, &sameStored); err != nil {
					return err
				}
				same, err := db.openAtRest("space_agent_thread_manifests", "body", agentManifestRow(threadID, current), sameStored)
				if err != nil {
					return err
				}
				if sameNonce == nonce && sameBy == userID && bytes.Equal(same, body) {
					return nil
				}
			}
			return AgentFolderStaleError{Version: current}
		}
		missing, err := missingAgentChunksTx(ctx, tx, threadID, chunks)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			return AgentChunksMissingError{Missing: missing}
		}
		stored, err := db.sealAtRest("space_agent_thread_manifests", "body", agentManifestRow(threadID, in.Version), body)
		if err != nil {
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(stored))); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_thread_manifests(thread_id,version,space_id,body,turn_nonce,created_by)
			VALUES($1,$2,$3,$4,$5,$6)`, threadID, in.Version, channel.spaceID, stored, nonce, userID); err != nil {
			return err
		}
		return syncAgentThreadStorageTx(ctx, tx, channel.spaceID, threadID, userID)
	})
	if err != nil {
		return 0, err
	}
	return in.Version, nil
}

func requireLegacyFolderTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, thread string) error {
	if personalChannel(ch.conversationID) {
		return ErrSpaceForbidden
	}
	var bounded bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_environments WHERE thread_id=$1)`, thread).Scan(&bounded); err != nil {
		return err
	}
	if bounded {
		return ErrSpaceForbidden
	}
	return nil
}
