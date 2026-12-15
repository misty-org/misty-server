package db

import (
	"context"
	"database/sql"
	"errors"
	"github.com/misty-org/misty-server/internal/platform/config"
)

const AgentDocumentLimit = 32 << 10

type AgentEnvironmentChange struct {
	ReviewDigest string `json:"review_digest,omitempty"`
	Revision     int64  `json:"revision"`
	Enabled      *bool  `json:"enabled"`
	ArtifactID   string `json:"artifact_id"`
	Version      int64  `json:"version"`
}

type AgentSkill struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
}
type AgentBinding struct {
	ID         string   `json:"id"`
	Actions    []string `json:"actions"`
	ArtifactID string   `json:"artifact_id"`
	Version    int64    `json:"version"`
}
type ProposedAgentEnvironment struct {
	Mode         string `json:"mode"`
	CanRun       bool   `json:"can_run"`
	HostRequired bool   `json:"host_required"`
	Reason       string `json:"reason,omitempty"`
}

type AgentEnvironment struct {
	ReviewDigest                string                    `json:"review_digest,omitempty"`
	Proposed                    *ProposedAgentEnvironment `json:"proposed,omitempty"`
	Schema                      int                       `json:"schema"`
	OwnerKind                   string                    `json:"owner_kind"`
	SpaceID                     string                    `json:"space_id"`
	ConversationID              string                    `json:"conversation_id"`
	ThreadID                    string                    `json:"thread_id"`
	ProjectID                   string                    `json:"project_id"`
	AgentID                     string                    `json:"agent_id"`
	AgentRevision               int64                     `json:"agent_revision"`
	Revision                    int64                     `json:"revision"`
	Engine                      string                    `json:"engine"`
	Mode                        string                    `json:"mode"`
	OutputScope                 string                    `json:"output_scope"`
	MemoryScope                 string                    `json:"memory_scope"`
	State                       string                    `json:"state"`
	CanEdit                     bool                      `json:"can_edit"`
	CanRun                      bool                      `json:"can_run"`
	Skills                      []AgentSkill              `json:"skills"`
	Bindings                    []AgentBinding            `json:"bindings"`
	model, effort, instructions string
	artifact                    *Artifact
}

// Every read re-derives the audience and checks the current definition and
// exact Library version. The grant never follows an overwrite or replacement.
func agentEnvironmentTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, actor, thread string) (AgentEnvironment, error) {
	e := AgentEnvironment{Schema: 1, OwnerKind: "space", SpaceID: ch.spaceID, ConversationID: ch.conversationID, ThreadID: thread, ProjectID: ch.projectID,
		Mode: "supervised", OutputScope: "thread", MemoryScope: "thread", State: "legacy", Skills: []AgentSkill{}, Bindings: []AgentBinding{}}
	if mentionThread(thread) {
		return mentionEnvironmentTx(ctx, tx, ch, actor, e)
	}
	if personalChannel(ch.conversationID) {
		e.OwnerKind = "personal"
		err := tx.QueryRowContext(ctx, `SELECT a.id,a.revision,a.engine_id FROM personal_agent_identities a JOIN space_agent_threads t ON t.personal_agent_id=a.id
      WHERE a.id=$1 AND a.owner_id=$2 AND a.domain_id=$3 AND t.id=$4`, ch.conversationID, actor, ch.spaceID, thread).Scan(&e.AgentID, &e.Revision, &e.Engine)
		if errors.Is(err, sql.ErrNoRows) {
			return e, ErrSpaceNotFound
		}
		e.AgentRevision = e.Revision
		e.State = "enforced"
		e.CanRun = ch.canSend && personalExecutionEnabled()
		return e, err
	}
	err := tx.QueryRowContext(ctx, `SELECT a.agent_id,a.revision,a.engine_id,a.engine_model,a.reasoning_effort,a.instructions
 FROM space_conversations c JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
 WHERE c.id=$1 AND c.space_id=$2 AND (a.visibility='public' OR a.private_viewer_id=$3)`, ch.conversationID, ch.spaceID, actor).
		Scan(&e.AgentID, &e.AgentRevision, &e.Engine, &e.model, &e.effort, &e.instructions)
	if errors.Is(err, sql.ErrNoRows) || ch.outsider {
		return e, ErrSpaceNotFound
	}
	if err != nil {
		return e, err
	}
	access, err := memberAccessTx(ctx, tx, ch.spaceID, actor)
	if err != nil {
		return e, err
	}
	e.CanEdit = ch.manage && canEditSpaceAgent(access) && config.Getenv("MISTY_AGENT_ENVIRONMENTS") == "1"
	var enabled bool
	var agentID, audience string
	var rev int64
	var id, hash sql.NullString
	var version sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT revision,enabled,agent_id,agent_revision,audience_digest,artifact_id,artifact_version,artifact_digest
 FROM space_agent_environments WHERE thread_id=$1`, thread).Scan(&e.Revision, &enabled, &agentID, &rev, &audience, &id, &version, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		e.CanRun = ch.canSend
		if config.Getenv("MISTY_AGENT_ENVIRONMENTS") == "shadow" {
			e.Proposed = &ProposedAgentEnvironment{Mode: "supervised", HostRequired: true, CanRun: ch.canSend && e.Engine == "claude"}
			if e.Engine != "claude" {
				e.Proposed.Reason = "unsupported_engine"
			} else if !ch.canSend {
				e.Proposed.Reason = "not_authorized"
			}
		}
		return e, nil
	}
	if err != nil {
		return e, err
	}
	e.State = "revoked"
	if !enabled {
		return e, nil
	}
	e.State = "stale"
	readers, err := agentThreadReadersTx(ctx, tx, thread)
	if err != nil {
		return e, err
	}
	if e.Engine != "claude" || agentID != e.AgentID || rev != e.AgentRevision || agentDigest(readers) != audience || config.Getenv("MISTY_AGENT_ENVIRONMENTS") != "1" {
		return e, nil
	}
	if id.Valid {
		a, err := agentDocumentTx(ctx, tx, actor, ch.spaceID, thread, id.String, version.Int64, false)
		if errors.Is(err, ErrSpaceConflict) || errors.Is(err, ErrSpaceNotFound) {
			return e, nil
		}
		if err != nil {
			return e, err
		}
		if a.SHA256 != hash.String {
			return e, nil
		}
		e.artifact = &a
		e.Skills = []AgentSkill{{ID: "summarize-document", Revision: 1}}
		e.Bindings = []AgentBinding{{ID: "space-library.read", Actions: []string{"read"}, ArtifactID: a.ID, Version: a.CurrentVersion}}
	}
	e.State = "enforced"
	e.CanRun = ch.canSend
	return e, nil
}

func agentDocumentTx(ctx context.Context, tx *sql.Tx, user, space, thread, id string, version int64, lock bool) (Artifact, error) {
	a, err := artifactTx(ctx, tx, user, space, id, lock)
	if errors.Is(err, ErrArtifactNotFound) {
		return a, ErrSpaceNotFound
	}
	if err != nil {
		return a, err
	}
	var versionThread, versionAgent string
	if err := tx.QueryRowContext(ctx, `SELECT saved_by_thread_id,saved_by_agent_id FROM space_artifact_versions
        WHERE space_id=$1 AND artifact_id=$2 AND version=$3`, space, id, a.CurrentVersion).Scan(&versionThread, &versionAgent); err != nil {
		return a, err
	}
	if (versionThread != "" && versionThread != thread) || (a.ThreadID != "" && a.ThreadID != thread) {
		return a, ErrSpaceNotFound
	}
	if err := requireVisibleArtifactAgentsTx(ctx, tx, "", space, a.AgentID, versionAgent); err != nil {
		if errors.Is(err, ErrLibraryForbidden) {
			return a, ErrSpaceNotFound
		}
		return a, err
	}
	if a.CurrentVersion != version || a.Size > AgentDocumentLimit || (a.MIME != "text/plain" && a.MIME != "text/markdown") {
		return a, ErrSpaceConflict
	}
	return a, nil
}

func reviewedEnvironmentTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, actor, thread string) (AgentEnvironment, []string, error) {
	e, err := agentEnvironmentTx(ctx, tx, ch, actor, thread)
	if err != nil || !e.CanEdit {
		return e, nil, err
	}
	readers, err := agentThreadReadersTx(ctx, tx, thread)
	if err != nil {
		return e, nil, err
	}
	e.ReviewDigest = agentDigest([]any{actor, e.SpaceID, e.ConversationID, e.ThreadID, e.ProjectID, e.AgentID, e.AgentRevision, e.Revision, e.Engine, readers})
	return e, readers, nil
}

func (db *Database) ThreadEnvironment(ctx context.Context, user, space, channel, thread string, update *AgentEnvironmentChange) (AgentEnvironment, error) {
	var e AgentEnvironment
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ch, _, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, update != nil)
		if err != nil {
			return err
		}
		var readers []string
		e, readers, err = reviewedEnvironmentTx(ctx, tx, ch, user, thread)
		if err != nil || update == nil {
			return err
		}
		if !e.CanEdit {
			return ErrSpaceForbidden
		}
		if update.Enabled == nil || (update.ArtifactID == "") != (update.Version == 0) || (!*update.Enabled && update.ArtifactID != "") {
			return ErrSpaceInvalid
		}
		if update.Revision != e.Revision || (update.ReviewDigest != "" && update.ReviewDigest != e.ReviewDigest) {
			return ErrSpaceConflict
		}
		if *update.Enabled && (e.Engine != "claude" || !ch.canSend) {
			return ErrSpaceForbidden
		}
		var hash string
		if update.ArtifactID != "" {
			a, err := agentDocumentTx(ctx, tx, user, space, thread, update.ArtifactID, update.Version, true)
			if err != nil {
				return err
			}
			hash = a.SHA256
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO space_agent_environments(thread_id,agent_id,agent_revision,revision,enabled,audience_digest,artifact_id,artifact_version,artifact_digest,reviewed_by)
 VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,0),NULLIF($9,''),$10)
 ON CONFLICT(thread_id) DO UPDATE SET agent_id=$2,agent_revision=$3,revision=$4,enabled=$5,audience_digest=$6,artifact_id=excluded.artifact_id,
 artifact_version=excluded.artifact_version,artifact_digest=excluded.artifact_digest,reviewed_by=$10,reviewed_at=now(),automatic=false`, thread, e.AgentID, e.AgentRevision, e.Revision+1, *update.Enabled, agentDigest(readers), update.ArtifactID, update.Version, hash, user)
		if err != nil {
			return err
		}
		// Revocation and replacement are atomic with invalidation of the running lease.
		if err = retireAgentRequestsTx(ctx, tx, thread, "revoked"); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM space_agent_leases WHERE thread_id=$1`, thread); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE space_agent_threads SET session_scope=NULL WHERE id=$1`, thread); err != nil {
			return err
		}
		if err = recordAgentThreadEventTx(ctx, tx, ch, user, "agent_thread.lease", thread, map[string]any{"user_id": nil, "environment_revision": e.Revision + 1}); err != nil {
			return err
		}
		e, _, err = reviewedEnvironmentTx(ctx, tx, ch, user, thread)
		return err
	})
	return e, err
}

func initializeAgentEnvironmentTx(ctx context.Context, tx *sql.Tx, space, channel, thread string) error {
	if config.Getenv("MISTY_AGENT_ENVIRONMENTS") != "1" {
		var protected bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_environments e
          JOIN space_agent_threads t ON t.id=e.thread_id WHERE t.space_id=$1 AND t.channel_id=$2)`, space, channel).Scan(&protected); err != nil {
			return err
		}
		if !protected {
			return nil
		}
	}
	readers, err := agentThreadReadersTx(ctx, tx, thread)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO space_agent_environments
        (thread_id,agent_id,agent_revision,revision,enabled,audience_digest,reviewed_by,automatic)
        SELECT $1,a.agent_id,a.revision,1,true,$4,'',true FROM space_conversations c
        JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
        WHERE c.id=$2 AND c.space_id=$3`, thread, channel, space, agentDigest(readers))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrAgentRequestStale
	}
	return nil
}
