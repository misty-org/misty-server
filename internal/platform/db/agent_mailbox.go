package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxMailHops        = 2
	MaxMailPerPairHour = 20
	MaxMailBodyRunes   = 8000
	maxMailPage        = 200
)

var (
	ErrMailRateLimited = errors.New("these agents have sent each other enough for now")
	ErrMailHops        = errors.New("a message caused by messages stops here")
)

type AgentMessage struct {
	ID          int64      `json:"id"`
	FromAgentID string     `json:"from_agent_id"`
	FromUserID  string     `json:"from_user_id"`
	ToAgentID   string     `json:"to_agent_id"`
	Body        string     `json:"body"`
	Hop         int        `json:"hop"`
	CausedBy    *int64     `json:"caused_by,omitempty"`
	ReadAt      *time.Time `json:"read_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	WakesAgent  bool       `json:"wakes_agent"`
}

type agentInProject struct {
	allowWake bool
}

func projectAgentTx(ctx context.Context, tx *sql.Tx, projectID, agentID, actorID string) (agentInProject, error) {
	var agent agentInProject
	err := tx.QueryRowContext(ctx, `SELECT allow_wake FROM space_agents WHERE project_id=$1 AND agent_id=$2 AND (visibility='public' OR private_viewer_id=$3)`,
		projectID, agentID, actorID).Scan(&agent.allowWake)
	if errors.Is(err, sql.ErrNoRows) {
		return agent, ErrProjectNotFound
	}
	return agent, err
}

func cleanMailBody(body string) (string, bool) {
	runes := utf8.RuneCountInString(body)
	return body, runes > 0 && runes <= MaxMailBodyRunes && utf8.ValidString(body) && !strings.ContainsRune(body, 0) &&
		strings.TrimSpace(body) != ""
}

func (db *Database) SendAgentMessage(ctx context.Context, actorID, projectID, fromAgent, toAgent, body string, causedBy *int64) (AgentMessage, error) {
	out := AgentMessage{FromAgentID: fromAgent, ToAgentID: toAgent, FromUserID: actorID}
	body, ok := cleanMailBody(body)
	if !ok || fromAgent == toAgent {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		if _, err := projectAgentTx(ctx, tx, projectID, fromAgent, actorID); err != nil {
			return err
		}
		recipient, err := projectAgentTx(ctx, tx, projectID, toAgent, actorID)
		if err != nil {
			return err
		}
		if causedBy != nil {
			var parentTo string
			var parentHop int
			err := tx.QueryRowContext(ctx, `SELECT to_agent_id,hop FROM project_agent_messages WHERE id=$1 AND project_id=$2`,
				*causedBy, projectID).Scan(&parentTo, &parentHop)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && parentTo != fromAgent) {
				return ErrSpaceInvalid
			}
			if err != nil {
				return err
			}
			if parentHop+1 > MaxMailHops {
				return ErrMailHops
			}
			out.Hop = parentHop + 1
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "mail:"+projectID+":"+fromAgent+":"+toAgent); err != nil {
			return err
		}
		var recent int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_agent_messages WHERE project_id=$1 AND
			((from_agent_id=$2 AND to_agent_id=$3) OR (from_agent_id=$3 AND to_agent_id=$2)) AND created_at>now()-interval '1 hour'`,
			projectID, fromAgent, toAgent).Scan(&recent); err != nil {
			return err
		}
		if recent >= MaxMailPerPairHour {
			return ErrMailRateLimited
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO project_agent_messages(project_id,from_agent_id,from_user_id,to_agent_id,body,hop,caused_by)
			VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id,created_at`, projectID, fromAgent, actorID, toAgent, body, out.Hop, causedBy).
			Scan(&out.ID, &out.CreatedAt); err != nil {
			return err
		}
		out.Body, out.CausedBy = body, causedBy
		out.WakesAgent = recipient.allowWake && out.Hop < MaxMailHops
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.mail", projectID,
			map[string]any{"project_id": projectID, "to_agent_id": toAgent, "id": out.ID, "wakes": out.WakesAgent})
		if err != nil || !out.WakesAgent {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.mail_wake", projectID,
			map[string]any{"project_id": projectID, "to_agent_id": toAgent, "id": out.ID, "sender_user_id": actorID})
		return err
	})
	return out, err
}

func (db *Database) AgentMailbox(ctx context.Context, actorID, projectID, agentID string, since int64) ([]AgentMessage, error) {
	messages := []AgentMessage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		agent, err := projectAgentTx(ctx, tx, projectID, agentID, actorID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,from_agent_id,from_user_id,to_agent_id,body,hop,caused_by,read_at,created_at
			FROM project_agent_messages WHERE project_id=$1 AND (to_agent_id=$2 OR from_agent_id=$2) AND id>$3
			ORDER BY id LIMIT $4`, projectID, agentID, since, maxMailPage)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var message AgentMessage
			if err := rows.Scan(&message.ID, &message.FromAgentID, &message.FromUserID, &message.ToAgentID, &message.Body,
				&message.Hop, &message.CausedBy, &message.ReadAt, &message.CreatedAt); err != nil {
				return err
			}
			message.WakesAgent = message.ToAgentID == agentID && agent.allowWake && message.Hop < MaxMailHops
			messages = append(messages, message)
		}
		return rows.Err()
	})
	return messages, err
}

func (db *Database) MarkAgentMessageRead(ctx context.Context, actorID, projectID string, messageID int64) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE project_agent_messages m SET read_at=COALESCE(read_at,now())
			FROM space_agents a WHERE m.id=$1 AND m.project_id=$2 AND a.project_id=m.project_id AND a.agent_id=m.to_agent_id AND (a.visibility='public' OR a.private_viewer_id=$3)`,
			messageID, projectID, actorID)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrProjectNotFound
		}
		return nil
	})
}

func (db *Database) SetAgentWake(ctx context.Context, actorID, spaceID, agentID string, allow bool) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !canEditSpaceAgent(access) {
			return ErrSpaceForbidden
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_agents SET allow_wake=$4 WHERE space_id=$1 AND agent_id=$2 AND (visibility='public' OR private_viewer_id=$3)`,
			spaceID, agentID, actorID, allow)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrSpaceNotFound
		}
		return nil
	})
}
