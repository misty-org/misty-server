package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

var memorySubjectKinds = []string{"person", "project", "topic"}

// NewMemoryFact is a fact to keep. ReplacesID names the one it takes the place of.
type NewMemoryFact struct {
	SpaceID    string
	Shared     bool
	Statement  string
	Origin     string
	NeedsLook  bool
	About      []MemorySubject
	Sources    []MemorySource
	ReplacesID string
}

func normalizeStatement(raw string) (string, error) {
	statement := strings.Join(strings.Fields(raw), " ")
	if statement == "" || !utf8.ValidString(statement) || utf8.RuneCountInString(statement) > MaxMemoryStatement ||
		strings.ContainsFunc(statement, unicode.IsControl) {
		return "", ErrMemoryInvalid
	}
	if ContainsMemorySecret(statement) {
		return "", ErrMemorySecretDetected
	}
	return statement, nil
}

func normalizeSubjects(raw []MemorySubject) []MemorySubject {
	out := []MemorySubject{}
	for _, subject := range raw {
		subject.Name = strings.Join(strings.Fields(subject.Name), " ")
		subject.Key = strings.ToLower(subject.Name)
		if subject.Name == "" || utf8.RuneCountInString(subject.Name) > 60 || ContainsMemorySecret(subject.Name) ||
			slices.ContainsFunc(out, func(known MemorySubject) bool { return known.Key == subject.Key }) {
			continue
		}
		if !slices.Contains(memorySubjectKinds, subject.Kind) {
			subject.Kind = "topic"
		}
		if out = append(out, subject); len(out) == maxMemorySubjects {
			break
		}
	}
	return out
}

// addMemoryFactTx keeps a fact, or confirms the one that already says the same.
func addMemoryFactTx(ctx context.Context, tx *sql.Tx, userID string, in NewMemoryFact) (string, error) {
	statement, err := normalizeStatement(in.Statement)
	if err != nil {
		return "", err
	}
	if in.Origin != "you" && in.Origin != "website" {
		in.Origin = "agent"
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('memory_facts:' || $1, 0))`, userID); err != nil {
		return "", err
	}
	var same string
	err = tx.QueryRowContext(ctx, `UPDATE memory_facts SET confirmed_at=now(),needs_look=needs_look AND $5,updated_at=now() WHERE id=(
		SELECT id FROM memory_facts WHERE owner_user_id=$1 AND shared=$2 AND COALESCE(space_id,'')=$3 AND lower(statement)=lower($4)
			AND forgotten_at IS NULL AND replaced_by IS NULL LIMIT 1) RETURNING id`,
		userID, in.Shared, in.SpaceID, statement, in.NeedsLook).Scan(&same)
	if err == nil {
		return same, addMemorySourcesTx(ctx, tx, same, in)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	count, err := countedTx(ctx, tx, `SELECT count(*) FROM memory_facts WHERE owner_user_id=$1`, userID)
	if err != nil {
		return "", err
	}
	if count >= MaxMemoryFacts {
		return "", ErrMemoryQuotaExceeded
	}
	serverID, err := getOrInitServerIDTx(ctx, tx)
	if err != nil {
		return "", err
	}
	id := "fact_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_facts(id,server_id,owner_user_id,space_id,shared,statement,origin,needs_look)
		VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8)`, id, serverID, userID, in.SpaceID, in.Shared, statement, in.Origin, in.NeedsLook); err != nil {
		return "", err
	}
	if err := addMemorySourcesTx(ctx, tx, id, in); err != nil {
		return "", err
	}
	// Something from a website never takes the place of what the person said.
	if in.ReplacesID == "" || in.ReplacesID == id || in.NeedsLook {
		return id, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE memory_facts SET replaced_by=$1,replaced_at=now(),updated_at=now() WHERE id=$2 AND replaced_by IS NULL
		AND shared=$3 AND ((shared AND space_id=$4) OR (NOT shared AND owner_user_id=$5))`, id, in.ReplacesID, in.Shared, in.SpaceID, userID)
	return id, err
}

func addMemorySourcesTx(ctx context.Context, tx *sql.Tx, factID string, in NewMemoryFact) error {
	for at, subject := range normalizeSubjects(in.About) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO memory_fact_subjects(fact_id,subject_key,kind,name,position)
			SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM memory_fact_subjects WHERE fact_id=$1)<$6 ON CONFLICT DO NOTHING`,
			factID, subject.Key, subject.Kind, subject.Name, at, maxMemorySubjects); err != nil {
			return err
		}
	}
	for _, source := range in.Sources {
		if _, err := tx.ExecContext(ctx, `INSERT INTO memory_fact_sources(fact_id,kind,place_id,item_id,happened_at)
			SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM memory_fact_sources WHERE fact_id=$1)<$6 ON CONFLICT DO NOTHING`,
			factID, source.Kind, source.PlaceID, source.ItemID, source.HappenedAt, maxMemoryFactSource); err != nil {
			return err
		}
	}
	return nil
}

// RememberFact keeps something someone told an agent to remember. It is always their own, never the Space's.
func (db *Database) RememberFact(ctx context.Context, userID string, in NewMemoryFact) (*MemoryFact, error) {
	var out *MemoryFact
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		in.SpaceID, in.Shared = "", false
		for _, source := range in.Sources {
			if err := requireOwnMemorySourceTx(ctx, tx, userID, source); err != nil {
				return err
			}
		}
		id, err := addMemoryFactTx(ctx, tx, userID, in)
		if err != nil {
			return err
		}
		if out, err = memoryFactTx(ctx, tx, userID, nil, id); err != nil {
			return err
		}
		return tellMemoryTx(ctx, tx, userID)
	})
	return out, err
}

func requireOwnMemorySourceTx(ctx context.Context, tx *sql.Tx, userID string, source MemorySource) error {
	table := map[string]string{"chat": "owner_agent_sessions", "job": "owner_bot_jobs", "file": "memory_files"}[source.Kind]
	if table == "" {
		return ErrMemoryInvalid
	}
	if source.PlaceID == "" || len(source.PlaceID) > 128 {
		return ErrMemoryInvalid
	}
	var mine bool
	err := tx.QueryRowContext(ctx, `SELECT owner_user_id=$2 FROM `+table+` WHERE id=$1`, source.PlaceID, userID).Scan(&mine)
	// A chat is saved when its turn ends, so its first turn remembers before the server knows the chat.
	if errors.Is(err, sql.ErrNoRows) && source.Kind == "chat" {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !mine) {
		return ErrMemoryInvalid
	}
	return err
}

// MemoryFactPatch changes what is set, and only on someone's own fact.
type MemoryFactPatch struct {
	Statement *string `json:"statement"`
	Private   *bool   `json:"private"`
	NeedsLook *bool   `json:"needs_look"`
	Revision  int64   `json:"revision"`
}

func (db *Database) UpdateMemoryFact(ctx context.Context, userID, factID string, patch MemoryFactPatch) (*MemoryFact, error) {
	var out *MemoryFact
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := memoryFactTx(ctx, tx, userID, nil, factID)
		if err != nil {
			return err
		}
		if cur.OwnerUserID != userID {
			return ErrSpaceForbidden
		}
		if patch.Revision != 0 && patch.Revision != cur.Revision {
			out = cur
			return ErrMemoryConflict
		}
		statement, origin, shared, look := cur.Statement, cur.Origin, cur.Shared, cur.NeedsLook
		if patch.Statement != nil {
			if statement, err = normalizeStatement(*patch.Statement); err != nil {
				return err
			}
			origin, look = "you", false
		}
		if patch.NeedsLook != nil {
			look = *patch.NeedsLook
		}
		if patch.Private != nil {
			shared = !*patch.Private
		}
		// Only what came from a Space in the first place goes back to it.
		if shared && (cur.SpaceID == "" || !slices.ContainsFunc(cur.Sources, func(s MemorySource) bool { return s.Kind == "channel" || s.Kind == "team" || s.Kind == "page" })) {
			return ErrMemoryInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memory_facts SET statement=$2,origin=$3,shared=$4,needs_look=$5,revision=revision+1,updated_at=now() WHERE id=$1`,
			factID, statement, origin, shared, look); err != nil {
			return err
		}
		if out, err = memoryFactTx(ctx, tx, userID, nil, factID); err != nil {
			return err
		}
		return tellMemoryFactTx(ctx, tx, userID, cur.SpaceID, cur.Shared || out.Shared)
	})
	return out, err
}

func tellMemoryFactTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, shared bool) error {
	if shared {
		return tellMemorySpaceTx(ctx, tx, spaceID)
	}
	return tellMemoryTx(ctx, tx, userID)
}

// ForgetMemoryFact lets go of someone's own fact, or brings it back. What it had replaced shows again meanwhile. An agent
// can only let go of one it may see.
func (db *Database) ForgetMemoryFact(ctx context.Context, userID, factID string, forget bool) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if runAccessFrom(ctx) != nil {
			if seen, err := memoryFactsTx(ctx, tx, userID, runSpaceIDs(ctx), `WHERE f.id=$3`, factID); err != nil {
				return err
			} else if len(seen) == 0 {
				return ErrMemoryNotFound
			}
		}
		var spaceID string
		var shared bool
		err := tx.QueryRowContext(ctx, `UPDATE memory_facts SET forgotten_at=CASE WHEN $3 THEN now() END,revision=revision+1,updated_at=now()
			WHERE id=$1 AND owner_user_id=$2 RETURNING COALESCE(space_id,''),shared`, factID, userID, forget).Scan(&spaceID, &shared)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMemoryNotFound
		}
		if err != nil {
			return err
		}
		return tellMemoryFactTx(ctx, tx, userID, spaceID, shared)
	})
}
