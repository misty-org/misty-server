package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) AnswerBotQuestion(ctx context.Context, userID, questionID string, in AnswerBotQuestionInput) (*OwnerBotQuestion, error) {
	questionID = strings.TrimSpace(questionID)
	decision := strings.TrimSpace(in.Decision)
	deviceID := strings.TrimSpace(in.DeviceID)
	sig := strings.TrimSpace(in.AnswerSignature)
	if questionID == "" || !validQuestionDecisions[decision] || len(sig) > 8192 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotQuestion
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The same lock as a stop, which closes the question too.
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		cur, err := scanOwnerBotQuestion(tx.QueryRowContext(ctx, `SELECT `+ownerBotQuestionColumns+`
			FROM owner_bot_questions WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, questionID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if cur.State != "pending" {
			return ErrQuestionAlreadyAnswered
		}
		if !cur.ExpiresAt.After(time.Now().UTC()) {
			if _, uErr := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET state = 'timed_out', answered_at = now()
				WHERE id = $1`, questionID); uErr != nil {
				return uErr
			}
			return ErrQuestionExpired
		}
		if sig != "" {
			jkt, err := confirmedDeviceUserPresentJKTTx(ctx, tx, userID, deviceID)
			if err != nil {
				return err
			}
			expectedPayload := CanonicalApprovalAnswerPayload(questionID, decision)
			if rawSigned := bytes.TrimSpace(in.SignedPayload); len(rawSigned) > 0 {
				canonSigned, err := security.CanonicalJSON(rawSigned)
				if err != nil || !bytes.Equal(canonSigned, expectedPayload) {
					return ErrInvalidAnswerSignature
				}
			}
			if _, err := security.VerifySignedRecord(sig, security.DomainApprovalAnswer, expectedPayload, jkt); err != nil {
				return ErrInvalidAnswerSignature
			}
		} else if deviceID != "" {
			if err := requireConfirmedDeviceTx(ctx, tx, userID, deviceID); err != nil {
				return err
			}
		}
		updated, err := scanOwnerBotQuestion(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_questions
			SET state = $3, answered_by_device_id = $4, answer_signature = $5, answered_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND state = 'pending'
			RETURNING `+ownerBotQuestionColumns, questionID, userID, decision, deviceID, sig))
		if err != nil {
			return err
		}
		if decision != "canceled" {
			if err := jobWaitsNoMoreTx(ctx, tx, userID, cur.JobID); err != nil {
				return err
			}
		}
		if sig != "" && (decision == "allowed_run" || decision == "allowed_always") {
			if err := widenRunTx(ctx, tx, cur); err != nil {
				return err
			}
		}
		out = updated
		return tellQuestionTx(ctx, tx, userID, questionID)
	})
	return out, err
}

// jobWaitsNoMoreTx lets a job go on, unless it waits for another answer.
func jobWaitsNoMoreTx(ctx context.Context, tx *sql.Tx, userID, jobID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET state = 'running', updated_at = now()
		WHERE id = $1 AND owner_user_id = $2 AND state = 'waiting' AND NOT EXISTS (SELECT 1 FROM owner_bot_questions q
			WHERE q.owner_user_id = $2 AND q.job_id = $1 AND q.state = 'pending' AND q.expires_at > now())`, jobID, userID)
	return err
}

// WithdrawBotQuestion takes back what a run's family asked, when it no longer needs to know. That only ever takes a
// question away, so it needs nobody's key. One that is answered or closed already stays as it is.
func (db *Database) WithdrawBotQuestion(ctx context.Context, userID, questionID string) (*OwnerBotQuestion, error) {
	questionID, family := strings.TrimSpace(questionID), ofRunFamily(ctx)
	if questionID == "" || family == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotQuestion
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		withdrawn, err := idsTx(ctx, tx, `UPDATE owner_bot_questions SET state = 'canceled', answered_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND state = 'pending'`+questionOfFamilySQL+` RETURNING id`, questionID, userID, family)
		if err != nil {
			return err
		}
		out, err = scanOwnerBotQuestion(tx.QueryRowContext(ctx, `SELECT `+ownerBotQuestionColumns+`
			FROM owner_bot_questions WHERE id = $1 AND owner_user_id = $2`+questionOfFamilySQL, questionID, userID, family))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil || len(withdrawn) == 0 {
			return err
		}
		if err := jobWaitsNoMoreTx(ctx, tx, userID, out.JobID); err != nil {
			return err
		}
		return tellQuestionTx(ctx, tx, userID, questionID)
	})
	return out, err
}

func (db *Database) TimeoutExpiredBotQuestions(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	count := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		type gone struct{ id, userID string }
		questions := []gone{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var question gone
			err := rows.Scan(&question.id, &question.userID)
			questions = append(questions, question)
			return err
		}, `UPDATE owner_bot_questions SET state = 'timed_out', answered_at = now()
			WHERE id IN (SELECT id FROM owner_bot_questions WHERE state = 'pending' AND expires_at <= $1
				ORDER BY expires_at LIMIT 500 FOR UPDATE SKIP LOCKED)
			RETURNING id, owner_user_id`, now.UTC()); err != nil {
			return err
		}
		count = len(questions)
		for _, question := range questions {
			if err := tellQuestionTx(ctx, tx, question.userID, question.id); err != nil {
				return err
			}
		}
		return nil
	})
	return count, err
}

// widenRunTx lets one Bot's job work in the Spaces its owner just said yes to with their fingerprint, also when the
// answer came after the run that asked had ended and the job went on with a later one. The card and the runs around it
// stay as they are.
func widenRunTx(ctx context.Context, tx *sql.Tx, question *OwnerBotQuestion) error {
	var details struct {
		Add struct {
			Spaces []string `json:"spaces"`
		} `json:"add"`
	}
	// The details are free text to the server, so anything else in them is none of its business.
	if err := json.Unmarshal(question.DetailsJSON, &details); err != nil || len(details.Add.Spaces) == 0 {
		return nil
	}
	theirs, err := idsTx(ctx, tx, `SELECT space_id FROM space_members WHERE user_id=$1 AND space_id=ANY($2)`,
		question.OwnerUserID, pq.Array(details.Add.Spaces))
	if err != nil {
		return err
	}
	return changeJobGivenTx(ctx, tx, question.OwnerUserID, question.RunID, func(given permit.Given) permit.Given { return withSpaces(given, theirs) })
}
