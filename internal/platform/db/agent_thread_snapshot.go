package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type AgentEnvironmentRequest struct {
	ConnectionID string `json:"connection_id"`
	MessageID    string `json:"message_id"`
	Scope        string `json:"session_scope"`
	DeviceID     string `json:"-"`
}

type AgentRunSnapshot struct {
	Schema         int            `json:"schema"`
	Scope          string         `json:"scope"`
	ActorID        string         `json:"actor_id"`
	SpaceID        string         `json:"space_id"`
	ConversationID string         `json:"conversation_id"`
	ThreadID       string         `json:"thread_id"`
	MessageID      string         `json:"message_id"`
	Engine         string         `json:"engine"`
	AgentID        string         `json:"agent_id"`
	Revision       int64          `json:"revision"`
	Mode           string         `json:"mode"`
	OutputScope    string         `json:"output_scope"`
	ExpiresAt      time.Time      `json:"expires_at"`
	Model          string         `json:"model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	Instructions   string         `json:"instructions,omitempty"`
	Skills         []AgentSkill   `json:"skills"`
	Bindings       []AgentBinding `json:"bindings"`
	Document       *Artifact      `json:"-"`
	Context        *AgentDocument `json:"context,omitempty"`
}
type AgentDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int64  `json:"version"`
	Text       string `json:"text"`
}

func requireAgentHostTx(ctx context.Context, tx *sql.Tx, connection, user, device string) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM device_presence p
 JOIN account_devices d ON d.device_id=p.device_id AND d.user_id=p.user_id
 WHERE p.connection_id=$1 AND p.user_id=$2 AND p.role='host' AND d.remote_control AND ($3='' OR p.device_id=$3))`, connection, user, device).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrAgentOtherDevice
	}
	return nil
}

func (db *Database) ResolveThreadEnvironment(ctx context.Context, user, space, conversation, thread string, in AgentEnvironmentRequest) (AgentRunSnapshot, error) {
	var out AgentRunSnapshot
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if in.Scope == "" || in.MessageID == "" || in.DeviceID == "" {
			return ErrSpaceInvalid
		}
		ch, _, err := agentThreadAccessTx(ctx, tx, user, space, conversation, thread, true)
		if err != nil {
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, thread, user, in.ConnectionID)
		if err != nil {
			return err
		}
		if !lease.host || lease.device.String != in.DeviceID || lease.messageID != in.MessageID || lease.scope != in.Scope || lease.stoppedBy.Valid {
			return ErrAgentRequestStale
		}
		if err = requireAgentHostTx(ctx, tx, in.ConnectionID, user, in.DeviceID); err != nil {
			return err
		}
		e, err := agentEnvironmentTx(ctx, tx, ch, user, thread)
		if err != nil {
			return err
		}
		if e.State != "enforced" || !e.CanRun {
			return ErrSpaceForbidden
		}
		scope, err := agentSessionScopeTx(ctx, tx, ch, user, thread)
		if err != nil {
			return err
		}
		if scope != lease.scope {
			return ErrAgentRequestStale
		}
		if e.OwnerKind == "personal" {
			a, err := db.scanPersonalAgent(tx.QueryRowContext(ctx, personalAgentSelect+` AND a.id=$2`, user, conversation))
			if err != nil {
				return err
			}
			if a.Revision != e.Revision {
				return ErrAgentRequestStale
			}
			e.instructions = a.Instructions
		}
		out = AgentRunSnapshot{Schema: 1, Scope: scope, ActorID: user, SpaceID: space, ConversationID: conversation, ThreadID: thread,
			MessageID: lease.messageID, Engine: e.Engine, AgentID: e.AgentID, Revision: e.Revision, Mode: e.Mode, OutputScope: e.OutputScope,
			ExpiresAt: time.Now().UTC().Add(time.Minute), Model: e.model, Effort: e.effort, Instructions: e.instructions, Skills: e.Skills, Bindings: e.Bindings, Document: e.artifact}
		return nil
	})
	return out, err
}

// Check the turn's authorization against live state, including revocation of
// the target machine. Import and move leases have no permission to run.
func validateAgentRunTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, thread string, l *agentLease) error {
	return validateAgentCheckpointTx(ctx, tx, ch, thread, l, false)
}

// Stop still needs a final checkpoint to record who stopped the turn and
// release the lease. It cannot authorize new progress or a resume marker.
func validateAgentCheckpointTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, thread string, l *agentLease, final bool) error {
	if l != nil && l.stoppedBy.Valid && !final {
		return ErrAgentRequestStale
	}
	_, err := verifiedRunReadersTx(ctx, tx, ch, thread, l)
	return err
}

func verifiedRunReadersTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, thread string, l *agentLease) ([]string, error) {
	if l == nil || l.scope == "" || l.messageID == "" || !ch.canSend {
		return nil, ErrAgentNotRunner
	}
	readers, err := agentThreadReadersTx(ctx, tx, thread)
	if err != nil {
		return nil, err
	}
	scope, err := agentScopeForReadersTx(ctx, tx, ch, l.userID, thread, readers)
	if err != nil {
		return nil, err
	}
	if scope != l.scope {
		return nil, ErrAgentRequestStale
	}
	if l.host {
		if err = requireAgentHostTx(ctx, tx, l.connectionID, l.userID, l.device.String); err != nil {
			return nil, err
		}
	}
	return readers, nil
}

func (db *Database) AgentRunReaders(ctx context.Context, user, connection, thread string) ([]string, error) {
	var readers []string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		space, channel, err := agentThreadPlaceTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		ch, _, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, true)
		if err != nil {
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, thread, user, connection)
		if err != nil {
			return err
		}
		if lease.stoppedBy.Valid {
			return ErrAgentNotRunner
		}
		readers, err = verifiedRunReadersTx(ctx, tx, ch, thread, lease)
		return err
	})
	return readers, err
}

// Activity and thread rows apply the same predicate as a live decision. A
// stale document, permission downgrade or disabled device removes the action.
func actionableAgentRunTx(ctx context.Context, tx *sql.Tx, user, space, channel, thread string) (bool, error) {
	ch, _, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, false)
	if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !ch.canSend {
		return false, nil
	}
	l, err := agentLeaseTx(ctx, tx, thread)
	if err != nil {
		return false, err
	}
	if l == nil || l.userID != user || l.stoppedBy.Valid {
		return false, nil
	}
	err = validateAgentRunTx(ctx, tx, ch, thread, l)
	if errors.Is(err, ErrAgentNotRunner) || errors.Is(err, ErrAgentRequestStale) || errors.Is(err, ErrAgentOtherDevice) || errors.Is(err, ErrSpaceNotFound) || errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrAgentProjectMember) {
		return false, nil
	}
	return err == nil, err
}
