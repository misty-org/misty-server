package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
)

// FindOpenPlainQuestionInDocument inspects a turn's saved document and verifies `requestID`
// refers to an open, unanswered plain `input_request` (never approval_request, proposed_plan, or unclear).
func FindOpenPlainQuestionInDocument(docRaw json.RawMessage, requestID string) ([]plainQuestionEntry, bool) {
	requestID = strings.TrimSpace(requestID)
	if len(docRaw) == 0 || requestID == "" || len(requestID) > maxSharedQuestionRequestID {
		return nil, false
	}
	var doc struct {
		Events []struct {
			Kind    string         `json:"kind"`
			Payload map[string]any `json:"payload"`
		} `json:"events"`
	}
	if err := json.Unmarshal(docRaw, &doc); err != nil {
		return nil, false
	}
	blockedIDs := map[string]bool{}
	latestByReq := map[string]map[string]any{}
	for _, ev := range doc.Events {
		if ev.Payload == nil {
			continue
		}
		switch ev.Kind {
		case "approval_request", "approval_decision":
			if aid, _ := ev.Payload["approval_id"].(string); aid != "" {
				blockedIDs[aid] = true
			}
		case "item":
			item, ok := ev.Payload["item"].(map[string]any)
			if !ok || item == nil {
				continue
			}
			itemType, _ := item["type"].(string)
			reqID, _ := item["requestId"].(string)
			itemID, _ := item["id"].(string)
			if itemType == "approval_request" || itemType == "proposed_plan" {
				if reqID != "" {
					blockedIDs[reqID] = true
				}
				if itemID != "" {
					blockedIDs[itemID] = true
				}
				continue
			}
			if reqID != "" {
				latestByReq[reqID] = item
			}
		}
	}
	if blockedIDs[requestID] {
		return nil, false
	}
	item, found := latestByReq[requestID]
	if !found {
		return nil, false
	}
	return IsPlainQuestionItem(item, requestID)
}

func validateTeammateAnswerPayload(raw json.RawMessage, questions []plainQuestionEntry) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > maxSharedQuestionAnswerLen || strings.ContainsRune(string(raw), 0) {
		return nil, ErrSpaceInvalid
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, ErrSpaceInvalid
	}
	obj, ok := decoded.(map[string]any)
	if !ok || len(obj) == 0 {
		return nil, ErrSpaceInvalid
	}
	if ContainsSecretInJSONValue(obj) {
		return nil, ErrSharedAnswerSecret
	}
	if len(questions) > 0 {
		allowed := make(map[string]bool, len(questions)*2)
		for _, q := range questions {
			allowed[q.Question] = true
			if q.ID != "" {
				allowed[q.ID] = true
			}
		}
		for k, val := range obj {
			if !allowed[k] {
				return nil, ErrSpaceInvalid
			}
			switch typed := val.(type) {
			case string:
				if strings.TrimSpace(typed) == "" {
					return nil, ErrSpaceInvalid
				}
			case []any:
				if len(typed) == 0 {
					return nil, ErrSpaceInvalid
				}
				for _, entry := range typed {
					s, ok := entry.(string)
					if !ok || strings.TrimSpace(s) == "" {
						return nil, ErrSpaceInvalid
					}
				}
			default:
				return nil, ErrSpaceInvalid
			}
		}
	}
	return obj, nil
}

func validSharedRequestID(id string) bool {
	if len(id) < 1 || len(id) > maxSharedQuestionRequestID {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// SetSharedQuestionSharing toggles whether teammates may answer plain questions from userID's agent in this workspace.
func (db *Database) SetSharedQuestionSharing(ctx context.Context, userID, spaceID, workspaceID string, allow bool) (*SharedWorkspace, error) {
	var out *SharedWorkspace
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.joinedTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_members SET allow_teammate_answers=$3 WHERE workspace_id=$1 AND user_id=$2`,
			w.ID, userID, allow); err != nil {
			return err
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		var err error
		out, err = sharedWorkspaceTx(ctx, tx, spaceID, w.ID)
		return err
	})
	return out, err
}

// AnswerSharedQuestion records an atomic first-valid-answer-wins response to an open plain question on a running turn.
func (db *Database) AnswerSharedQuestion(
	ctx context.Context,
	userID, spaceID, workspaceID, turnID, requestID string,
	answer json.RawMessage,
) (*SharedQuestionAnswer, error) {
	requestID = strings.TrimSpace(requestID)
	if !sharedIDPattern.MatchString(turnID) || !validSharedRequestID(requestID) {
		return nil, ErrSpaceInvalid
	}
	if len(answer) == 0 || len(answer) > maxSharedQuestionAnswerLen || strings.ContainsRune(string(answer), 0) {
		return nil, ErrSpaceInvalid
	}
	var rawCheck any
	if err := json.Unmarshal(answer, &rawCheck); err != nil {
		return nil, ErrSpaceInvalid
	}
	if _, ok := rawCheck.(map[string]any); !ok {
		return nil, ErrSpaceInvalid
	}
	if ContainsSecretInJSONValue(rawCheck) {
		return nil, ErrSharedAnswerSecret
	}

	var out *SharedQuestionAnswer
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var chatID, senderID, deviceID, state string
		var claimValid bool
		var docBytes []byte
		err := tx.QueryRowContext(ctx, `SELECT chat_id,COALESCE(user_id,''),device_id,state,COALESCE(claimed_until>=now(),false),document
			FROM space_shared_turns WHERE id=$1 AND workspace_id=$2 FOR UPDATE`, turnID, w.ID).
			Scan(&chatID, &senderID, &deviceID, &state, &claimValid, &docBytes)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if state != "running" {
			return ErrSharedTurnOver
		}
		var hostOnline bool
		if senderID != "" && deviceID != "" {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM device_presence p WHERE p.user_id=$1 AND p.device_id=$2 AND p.role='host')`,
				senderID, deviceID).Scan(&hostOnline); err != nil {
				return err
			}
		}
		if !claimValid || !hostOnline {
			return ErrSharedSenderOffline
		}

		isTeammate := senderID != userID
		if isTeammate {
			var allow bool
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT allow_teammate_answers FROM space_shared_members WHERE workspace_id=$1 AND user_id=$2),false)`,
				w.ID, senderID).Scan(&allow); err != nil {
				return err
			}
			if !allow {
				return ErrSharedTeammateAnswersOff
			}
			questions, ok := FindOpenPlainQuestionInDocument(json.RawMessage(docBytes), requestID)
			if !ok {
				return ErrSharedOnlySenderCanAnswer
			}
			if _, err := validateTeammateAnswerPayload(answer, questions); err != nil {
				return err
			}
		}

		var createdAt time.Time
		err = tx.QueryRowContext(ctx, `INSERT INTO space_shared_turn_question_answers
			(turn_id,workspace_id,space_id,request_id,answered_by_user_id,answer)
			VALUES($1,$2,$3,$4,$5,$6::jsonb)
			ON CONFLICT (turn_id, request_id) DO NOTHING
			RETURNING created_at`, turnID, w.ID, spaceID, requestID, userID, string(answer)).Scan(&createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			var winnerID, winnerName string
			if lookupErr := tx.QueryRowContext(ctx, `SELECT COALESCE(a.answered_by_user_id,''),COALESCE(NULLIF(u.username,''),'Someone')
				FROM space_shared_turn_question_answers a
				LEFT JOIN users u ON u.id=a.answered_by_user_id
				WHERE a.turn_id=$1 AND a.request_id=$2`, turnID, requestID).Scan(&winnerID, &winnerName); lookupErr != nil {
				return lookupErr
			}
			return &SharedAlreadyAnsweredError{
				AnsweredByUserID: winnerID,
				AnsweredByName:   winnerName,
			}
		}
		if err != nil {
			return err
		}

		var responderName string
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&responderName)

		change, err := w.changeTx(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_turns SET change=$2 WHERE id=$1`, turnID, change); err != nil {
			return err
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{
			ChatID:           chatID,
			TurnID:           turnID,
			Change:           change,
			State:            "running",
			QuestionAnswer:   true,
			RequestID:        requestID,
			AnsweredByUserID: userID,
		}); err != nil {
			return err
		}

		out = &SharedQuestionAnswer{
			RequestID:        requestID,
			AnsweredByUserID: userID,
			AnsweredByName:   responderName,
			Answer:           answer,
			CreatedAt:        createdAt,
		}
		return nil
	})
	return out, err
}

func markDeliveredQuestionAnswersTx(ctx context.Context, tx *sql.Tx, workspaceID, turnID string, requestIDs []string) error {
	clean := make([]string, 0, len(requestIDs))
	for _, id := range requestIDs {
		id = strings.TrimSpace(id)
		if validSharedRequestID(id) {
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_shared_turn_question_answers
		SET delivered_at=COALESCE(delivered_at,now())
		WHERE turn_id=$1 AND workspace_id=$2 AND request_id=ANY($3)`,
		turnID, workspaceID, pq.Array(clean))
	return err
}

func pendingQuestionAnswersTx(ctx context.Context, tx *sql.Tx, workspaceID, turnID string) ([]SharedQuestionAnswer, error) {
	out := []SharedQuestionAnswer{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var item SharedQuestionAnswer
		var raw []byte
		if err := rows.Scan(&item.RequestID, &item.AnsweredByUserID, &item.AnsweredByName, &raw, &item.CreatedAt); err != nil {
			return err
		}
		item.Answer = json.RawMessage(raw)
		out = append(out, item)
		return nil
	}, `SELECT a.request_id,COALESCE(a.answered_by_user_id,''),COALESCE(u.username,''),a.answer,a.created_at
		FROM space_shared_turn_question_answers a
		LEFT JOIN users u ON u.id=a.answered_by_user_id
		WHERE a.turn_id=$1 AND a.workspace_id=$2 AND a.delivered_at IS NULL
		ORDER BY a.created_at,a.request_id`, turnID, workspaceID)
	return out, err
}
