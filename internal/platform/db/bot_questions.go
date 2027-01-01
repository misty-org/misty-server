package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	DefaultBotQuestionTTL = 10 * time.Minute
	// Signing in on a website takes a person longer than a yes or no.
	signInQuestionTTL = 30 * time.Minute
	// A question may stay open this long for an answer that comes late.
	MaxBotQuestionTTL       = 24 * time.Hour
	maxQuestionsShown       = 200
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

var validQuestionKinds = map[string]bool{"approval": true, "sign_in": true, "choice": true}

// OwnerBotQuestion is something a run wants from its owner. BotID and JobID are empty when an ordinary agent asks.
type OwnerBotQuestion struct {
	ID          string `json:"id"`
	OwnerUserID string `json:"owner_user_id"`
	Kind        string `json:"kind"`
	BotID       string `json:"bot_id"`
	JobID       string `json:"job_id"`
	RunID       string `json:"run_id"`
	SessionID   string `json:"session_id"`
	// DeviceID is the computer that asks and acts on the answer. The server reads it from the run, or from the job of a
	// computer that doesn't register runs yet, and it is empty when neither is there anymore.
	DeviceID string `json:"device_id"`
	// Page, Rule, SpaceID and Place are what a yes is for, and From what the run would carry elsewhere.
	Page               string              `json:"page"`
	Rule               string              `json:"rule"`
	SpaceID            string              `json:"space_id"`
	Place              string              `json:"place"`
	From               []agentrules.Source `json:"from"`
	Action             string              `json:"action"`
	Summary            string              `json:"summary"`
	DetailsJSON        json.RawMessage     `json:"details_json"`
	TaintSources       json.RawMessage     `json:"taint_sources"`
	Audience           string              `json:"audience,omitempty"`
	TargetVersion      int64               `json:"target_version,omitempty"`
	State              string              `json:"state"`
	AnsweredByDeviceID string              `json:"answered_by_device_id,omitempty"`
	AnswerSignature    string              `json:"answer_signature,omitempty"`
	ExpiresAt          time.Time           `json:"expires_at"`
	CreatedAt          time.Time           `json:"created_at"`
	AnsweredAt         *time.Time          `json:"answered_at,omitempty"`
}

type CreateBotQuestionInput struct {
	ID            string
	Kind          string
	BotID         string
	JobID         string
	RunID         string
	SessionID     string
	Page          string
	Rule          string
	SpaceID       string
	Place         string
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

// addedSpaceNames is the line of a question's details that names the Spaces its yes adds.
const addedSpaceNames = "also_works_in"

const ownerBotQuestionColumns = `id, owner_user_id, kind, bot_id, job_id, run_id, session_id, page, rule, space_id, place, sources, action, summary, details_json,
	taint_sources, audience, target_version, state, answered_by_device_id, answer_signature,
	expires_at, created_at, answered_at,
	COALESCE((SELECT r.device_id FROM owner_runs r WHERE r.id=owner_bot_questions.run_id AND r.owner_user_id=owner_bot_questions.owner_user_id),
		(SELECT j.device_id FROM owner_bot_jobs j WHERE j.id=owner_bot_questions.job_id AND j.owner_user_id=owner_bot_questions.owner_user_id),'')`

func scanOwnerBotQuestion(scanner interface{ Scan(...any) error }) (*OwnerBotQuestion, error) {
	var (
		q          OwnerBotQuestion
		from       []byte
		details    []byte
		taint      []byte
		answeredAt sql.NullTime
	)
	if err := scanner.Scan(
		&q.ID, &q.OwnerUserID, &q.Kind, &q.BotID, &q.JobID, &q.RunID, &q.SessionID, &q.Page, &q.Rule, &q.SpaceID, &q.Place, &from, &q.Action, &q.Summary, &details,
		&taint, &q.Audience, &q.TargetVersion, &q.State, &q.AnsweredByDeviceID, &q.AnswerSignature,
		&q.ExpiresAt, &q.CreatedAt, &answeredAt, &q.DeviceID,
	); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(from, &q.From); err != nil {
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
	for _, text := range []*string{&in.ID, &in.Kind, &in.BotID, &in.JobID, &in.RunID, &in.SessionID, &in.Page, &in.Rule, &in.SpaceID, &in.Place, &in.Action, &in.Summary, &in.Audience} {
		*text = strings.TrimSpace(*text)
	}
	in.Kind, in.RunID, in.ID = cmp.Or(in.Kind, "approval"), cmp.Or(in.RunID, in.JobID), cmp.Or(in.ID, "bask_"+uuid.NewString())
	details, okD := normalizeJSONObject(in.DetailsJSON)
	taint, okT := normalizeJSONArray(in.TaintSources)
	if in.RunID == "" || in.Action == "" || in.Summary == "" || !validQuestionKinds[in.Kind] || len(in.ID) > 128 || len(in.Place) > 256 || !okD || !okT {
		return nil, ErrOwnerSyncInvalid
	}
	ttl := DefaultBotQuestionTTL
	if in.Kind == "sign_in" {
		ttl = signInQuestionTTL
	}
	if in.TTL > 0 {
		ttl = min(in.TTL, MaxBotQuestionTTL)
	}
	expiresAt := time.Now().UTC().Add(ttl)

	var out *OwnerBotQuestion
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The same lock as a stop, so a run that is being stopped leaves no question behind.
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		from, err := questionRunTx(ctx, tx, userID, &in)
		if err != nil {
			return err
		}
		if details, err = nameAddedSpacesTx(ctx, tx, userID, details); err != nil {
			return err
		}
		sources, err := json.Marshal(from)
		if err != nil {
			return err
		}
		out, err = scanOwnerBotQuestion(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_questions (
				id, owner_user_id, kind, bot_id, job_id, run_id, session_id, page, rule, space_id, place, sources, action, summary, details_json,
				taint_sources, audience, target_version, state, expires_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, $14, $15::jsonb, $16::jsonb, $17, $18, 'pending', $19)
			RETURNING `+ownerBotQuestionColumns,
			in.ID, userID, in.Kind, in.BotID, in.JobID, in.RunID, in.SessionID, in.Page, in.Rule, in.SpaceID, in.Place, string(sources), in.Action, in.Summary,
			string(details), string(taint), in.Audience, in.TargetVersion, expiresAt))
		if isUniqueViolation(err) {
			return ErrOwnerSyncConflict
		}
		if err != nil {
			return err
		}
		if in.JobID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET state = 'waiting', updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND state = 'running'`, in.JobID, userID); err != nil {
				return err
			}
		}
		return tellQuestionTx(ctx, tx, userID, out.ID)
	})
	return out, err
}

// questionRunTx fills in who asks from its run, and answers what the run would carry elsewhere. Computers that don't
// register runs yet ask for a Bot's job.
func questionRunTx(ctx context.Context, tx *sql.Tx, userID string, in *CreateBotQuestionInput) ([]agentrules.Source, error) {
	from := []agentrules.Source{}
	run, err := ownerRunTx(ctx, tx, userID, in.RunID)
	if err != nil && !errors.Is(err, ErrOwnerSyncNotFound) {
		return nil, err
	}
	if run != nil {
		if run.Stopped {
			return nil, ErrRunStopped
		}
		if run.State != "running" || (in.BotID != "" && in.BotID != run.BotID) {
			return nil, ErrOwnerSyncForbidden
		}
		in.BotID, in.JobID, in.SessionID = run.BotID, run.JobID, run.SessionID
	}
	if in.JobID != "" {
		var botID, state, sessionID string
		err := tx.QueryRowContext(ctx, `SELECT bot_id, state, session_id FROM owner_bot_jobs
			WHERE id = $1 AND owner_user_id = $2`, in.JobID, userID).Scan(&botID, &state, &sessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrOwnerSyncNotFound
		}
		if err != nil {
			return nil, err
		}
		if botID != in.BotID {
			return nil, ErrOwnerSyncForbidden
		}
		if state != "queued" && state != "running" && state != "waiting" {
			return nil, ErrBotJobNotActive
		}
		in.SessionID = cmp.Or(in.SessionID, sessionID)
	} else if run == nil {
		return nil, ErrOwnerSyncNotFound
	}
	tool, known := agentrules.FindTool(in.Action)
	page, _ := agentrules.FindPage(cmp.Or(in.Page, tool.Page))
	if run == nil || (in.Page == "" && (!known || (page.Space && in.SpaceID == ""))) {
		return from, nil
	}
	request := RunRequest{Tool: in.Action, Page: in.Page, Rule: in.Rule, SpaceID: in.SpaceID}
	if in.Place != "" {
		kind, id, named := strings.Cut(in.Place, ":")
		if !named || id == "" {
			return nil, ErrOwnerSyncInvalid
		}
		request.Places = map[string][]string{kind: {id}}
	}
	switch in.Audience {
	case agentrules.Outside:
		request.Audience = agentrules.Outside
	case agentrules.Space, "space_members":
		request.Audience = agentrules.Space
	}
	// A Bot also asks for a Space its card doesn't have. It still has to be one of its owner's.
	asking := *run
	if err := asking.holdTx(ctx, tx); err != nil {
		return nil, err
	}
	asking.openSpaces()
	decided, err := decideRunTx(ctx, tx, &asking, request, false)
	if err != nil {
		return nil, err
	}
	in.Page, in.Rule, in.SpaceID = decided.Page, decided.Rule, decided.SpaceID
	if in.Place != "" && len(decided.places) > 0 && !slices.Contains(decided.places, in.Place) {
		in.Place = decided.places[0]
	}
	return decided.From, nil
}

// nameAddedSpacesTx writes into a question which Spaces its yes adds to the job, by the names the server knows. The rest
// of a question is the agent's own words, so without this a yes could add a Space the owner was never shown.
func nameAddedSpacesTx(ctx context.Context, tx *sql.Tx, userID string, raw []byte) ([]byte, error) {
	details := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &details); err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	delete(details, addedSpaceNames)
	add := map[string]json.RawMessage{}
	var spaceIDs []string
	if len(details["add"]) > 0 && json.Unmarshal(details["add"], &add) == nil && len(add["spaces"]) > 0 {
		if err := json.Unmarshal(add["spaces"], &spaceIDs); err != nil {
			return nil, ErrOwnerSyncInvalid
		}
	}
	if len(spaceIDs) > 0 {
		names, known := []string{}, map[string]bool{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var id, name string
			err := rows.Scan(&id, &name)
			names, known[id] = append(names, name), true
			return err
		}, `SELECT s.id,s.name FROM spaces s JOIN space_members m ON m.space_id=s.id AND m.user_id=$1
			WHERE s.id=ANY($2) ORDER BY s.name,s.id`, userID, pq.Array(spaceIDs)); err != nil {
			return nil, err
		}
		for _, id := range spaceIDs {
			if !known[id] {
				return nil, ErrOwnerSyncNotFound
			}
		}
		named, err := json.Marshal(strings.Join(names, ", "))
		if err != nil {
			return nil, err
		}
		details[addedSpaceNames] = named
	}
	return json.Marshal(details)
}

// tellQuestionTx tells the owner's screens that a question came up or went away.
func tellQuestionTx(ctx context.Context, tx *sql.Tx, userID, questionID string) error {
	if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotQuestion, ID: questionID}); err != nil {
		return err
	}
	var conversationID string
	if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN bot_id='' THEN '' ELSE session_id END FROM owner_bot_questions WHERE id=$1`,
		questionID).Scan(&conversationID); err != nil {
		return err
	}
	if conversationID != "" {
		if err := tellBotConversationTx(ctx, tx, userID, conversationID); err != nil {
			return err
		}
	}
	return tellWaitingTx(ctx, tx, userID, questionID)
}

// ofRunFamily narrows questions to those of the asking run's family. People see all of theirs.
func ofRunFamily(ctx context.Context) string {
	if access := runAccessFrom(ctx); access != nil {
		return access.run.RootRunID
	}
	return ""
}

const questionOfFamilySQL = ` AND ($3='' OR run_id IN (SELECT id FROM owner_runs WHERE root_run_id=$3))`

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
			FROM owner_bot_questions WHERE id = $1 AND owner_user_id = $2`+questionOfFamilySQL, questionID, userID, ofRunFamily(ctx)))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		out = q
		return err
	})
	return out, err
}

// ListPendingBotQuestions lists the questions still open, newest first. One whose time ran out isn't shown anymore, and the
// tidy job closes it.
func (db *Database) ListPendingBotQuestions(ctx context.Context, userID, botID string) ([]OwnerBotQuestion, error) {
	out := []OwnerBotQuestion{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			q, err := scanOwnerBotQuestion(rows)
			if err == nil {
				out = append(out, *q)
			}
			return err
		}, `SELECT `+ownerBotQuestionColumns+` FROM owner_bot_questions
			WHERE owner_user_id = $1 AND state = 'pending' AND expires_at > now() AND ($2 = '' OR bot_id = $2)`+questionOfFamilySQL+`
			ORDER BY created_at DESC, id ASC LIMIT $4`, userID, strings.TrimSpace(botID), ofRunFamily(ctx), maxQuestionsShown)
	})
	return out, err
}
