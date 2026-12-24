package db

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	DefaultBotQuestionTTL   = 10 * time.Minute
	MaxBotQuestionTTL       = time.Hour
	AccountTopicBotQuestion = "bot_question"
)

var (
	ErrQuestionAlreadyAnswered = errors.New("bot question has already been answered")
	ErrQuestionExpired         = errors.New("bot question timed out")
	ErrInvalidAnswerSignature  = errors.New("invalid approval answer signature")
)

var validQuestionDecisions = map[string]bool{
	"allowed_once":   true,
	"allowed_run":    true,
	"allowed_always": true,
	"refused":        true,
	"canceled":       true,
}

type OwnerBotQuestion struct {
	ID                 string          `json:"id"`
	OwnerUserID        string          `json:"owner_user_id"`
	BotID              string          `json:"bot_id"`
	JobID              string          `json:"job_id"`
	Action             string          `json:"action"`
	Summary            string          `json:"summary"`
	DetailsJSON        json.RawMessage `json:"details_json"`
	TaintSources       json.RawMessage `json:"taint_sources"`
	Audience           string          `json:"audience,omitempty"`
	TargetVersion      int64           `json:"target_version,omitempty"`
	State              string          `json:"state"`
	AnsweredByDeviceID string          `json:"answered_by_device_id,omitempty"`
	AnswerSignature    string          `json:"answer_signature,omitempty"`
	ExpiresAt          time.Time       `json:"expires_at"`
	CreatedAt          time.Time       `json:"created_at"`
	AnsweredAt         *time.Time      `json:"answered_at,omitempty"`
}

type CreateBotQuestionInput struct {
	ID            string
	BotID         string
	JobID         string
	Action        string
	Summary       string
	DetailsJSON   json.RawMessage
	TaintSources  json.RawMessage
	Audience      string
	TargetVersion int64
	TTL           time.Duration
}

type AnswerBotQuestionInput struct {
	Decision        string
	DeviceID        string
	AnswerSignature string
	SignedPayload   json.RawMessage
}

const ownerBotQuestionColumns = `id, owner_user_id, bot_id, job_id, action, summary, details_json,
	taint_sources, audience, target_version, state, answered_by_device_id, answer_signature,
	expires_at, created_at, answered_at`

func scanOwnerBotQuestion(scanner interface{ Scan(...any) error }) (*OwnerBotQuestion, error) {
	var (
		q          OwnerBotQuestion
		details    []byte
		taint      []byte
		answeredAt sql.NullTime
	)
	if err := scanner.Scan(
		&q.ID, &q.OwnerUserID, &q.BotID, &q.JobID, &q.Action, &q.Summary, &details,
		&taint, &q.Audience, &q.TargetVersion, &q.State, &q.AnsweredByDeviceID, &q.AnswerSignature,
		&q.ExpiresAt, &q.CreatedAt, &answeredAt,
	); err != nil {
		return nil, err
	}
	q.DetailsJSON = json.RawMessage(details)
	q.TaintSources = json.RawMessage(taint)
	if answeredAt.Valid {
		t := answeredAt.Time
		q.AnsweredAt = &t
	}
	return &q, nil
}

// CanonicalApprovalAnswerPayload builds the deterministic JSON payload signed for DomainApprovalAnswer:
// {"decision":"<decision>","question_id":"<questionID>"}
func CanonicalApprovalAnswerPayload(questionID, decision string) []byte {
	raw, _ := security.CanonicalJSONValue(map[string]any{
		"decision":    decision,
		"question_id": questionID,
	})
	return raw
}

func (db *Database) CreateBotQuestion(ctx context.Context, userID string, in CreateBotQuestionInput) (*OwnerBotQuestion, error) {
	botID := strings.TrimSpace(in.BotID)
	jobID := strings.TrimSpace(in.JobID)
	action := strings.TrimSpace(in.Action)
	summary := strings.TrimSpace(in.Summary)
	if botID == "" || jobID == "" || action == "" || summary == "" {
		return nil, ErrOwnerSyncInvalid
	}
	details, okD := normalizeJSONObject(in.DetailsJSON)
	taint, okT := normalizeJSONArray(in.TaintSources)
	if !okD || !okT {
		return nil, ErrOwnerSyncInvalid
	}
	ttl := in.TTL
	if ttl <= 0 {
		ttl = DefaultBotQuestionTTL
	}
	if ttl > MaxBotQuestionTTL {
		ttl = MaxBotQuestionTTL
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "bask_" + uuid.NewString()
	}
	expiresAt := time.Now().UTC().Add(ttl)

	var out *OwnerBotQuestion
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var jobBotID, jobState string
		err := tx.QueryRowContext(ctx, `SELECT bot_id, state FROM owner_bot_jobs
			WHERE id = $1 AND owner_user_id = $2`, jobID, userID).Scan(&jobBotID, &jobState)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if jobBotID != botID {
			return ErrOwnerSyncForbidden
		}
		if jobState != "queued" && jobState != "running" && jobState != "waiting" {
			return ErrBotJobNotActive
		}
		q, err := scanOwnerBotQuestion(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_questions (
				id, owner_user_id, bot_id, job_id, action, summary, details_json,
				taint_sources, audience, target_version, state, expires_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9, $10, 'pending', $11)
			RETURNING `+ownerBotQuestionColumns,
			id, userID, botID, jobID, action, summary, string(details),
			string(taint), strings.TrimSpace(in.Audience), in.TargetVersion, expiresAt))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET state = 'waiting', updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND state = 'running'`, jobID, userID); err != nil {
			return err
		}
		out = q
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotQuestion, ID: q.ID})
	})
	return out, err
}

func (db *Database) GetBotQuestion(ctx context.Context, userID, questionID string) (*OwnerBotQuestion, error) {
	questionID = strings.TrimSpace(questionID)
	if questionID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotQuestion
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET state = 'timed_out', answered_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND state = 'pending' AND expires_at <= now()`, questionID, userID); err != nil {
			return err
		}
		q, err := scanOwnerBotQuestion(tx.QueryRowContext(ctx, `SELECT `+ownerBotQuestionColumns+`
			FROM owner_bot_questions WHERE id = $1 AND owner_user_id = $2`, questionID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		out = q
		return err
	})
	return out, err
}

func (db *Database) ListPendingBotQuestions(ctx context.Context, userID, botID string) ([]OwnerBotQuestion, error) {
	botID = strings.TrimSpace(botID)
	out := []OwnerBotQuestion{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET state = 'timed_out', answered_at = now()
			WHERE owner_user_id = $1 AND state = 'pending' AND expires_at <= now()`, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+ownerBotQuestionColumns+`
			FROM owner_bot_questions
			WHERE owner_user_id = $1 AND state = 'pending' AND ($2 = '' OR bot_id = $2)
			ORDER BY created_at DESC, id ASC`, userID, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			q, err := scanOwnerBotQuestion(rows)
			if err != nil {
				return err
			}
			out = append(out, *q)
		}
		return rows.Err()
	})
	return out, err
}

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
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET state = 'running', updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND state = 'waiting'`, cur.JobID, userID); err != nil {
				return err
			}
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotQuestion, ID: questionID})
	})
	return out, err
}

func (db *Database) TimeoutExpiredBotQuestions(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	count := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			UPDATE owner_bot_questions
			SET state = 'timed_out', answered_at = now()
			WHERE state = 'pending' AND expires_at <= $1
			RETURNING id, owner_user_id
		`, now.UTC())
		if err != nil {
			return err
		}
		events := []AccountEvent{}
		for rows.Next() {
			var id, uid string
			if err := rows.Scan(&id, &uid); err != nil {
				rows.Close()
				return err
			}
			events = append(events, AccountEvent{UserID: uid, Topic: AccountTopicBotQuestion, ID: id})
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		count = len(events)
		for _, ev := range events {
			if err := notifyAccountEventTx(ctx, tx, ev); err != nil {
				return err
			}
		}
		return nil
	})
	return count, err
}
