package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

const (
	MaxMemoryStatement  = 400
	MaxMemoryFacts      = 5000
	maxMemorySubjects   = 4
	memoryGraphFacts    = 2000
	memoryGraphEvents   = 400
	memoryGraphHowTos   = 200
	memoryHowToFolder   = "how-tos/"
	maxMemoryFactSource = 8
)

type MemorySubject struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type MemorySource struct {
	Kind       string    `json:"kind"`
	PlaceID    string    `json:"place_id"`
	ItemID     string    `json:"item_id,omitempty"`
	Label      string    `json:"label"`
	HappenedAt time.Time `json:"happened_at"`
}

type MemoryBefore struct {
	ID        string    `json:"id"`
	Statement string    `json:"statement"`
	Until     time.Time `json:"until"`
}

// MemoryFact is one thing agents know, with where it came from and what it replaced.
type MemoryFact struct {
	ID          string          `json:"id"`
	OwnerUserID string          `json:"owner_user_id"`
	OwnerName   string          `json:"owner_name"`
	Mine        bool            `json:"mine"`
	SpaceID     string          `json:"space_id,omitempty"`
	Shared      bool            `json:"shared"`
	Statement   string          `json:"statement"`
	Origin      string          `json:"origin"`
	NeedsLook   bool            `json:"needs_look,omitempty"`
	LearnedAt   time.Time       `json:"learned_at"`
	Revision    int64           `json:"revision"`
	Uses        int             `json:"uses"`
	Subjects    []MemorySubject `json:"subjects"`
	Sources     []MemorySource  `json:"sources"`
	Before      []MemoryBefore  `json:"before"`
}

// memoryScope names the facts someone may see, as `seen` with everything and `known` without what was replaced. $1 is
// the person and $2 the Spaces to look in, or NULL for all of theirs. A fact shows while every place it came from is
// still open to its whole Space and the message, task or page is still there. The rule reads the switches themselves,
// so nothing has to be told when one of them changes.
const memoryScope = `WITH RECURSIVE mine AS MATERIALIZED (
	SELECT m.space_id FROM space_members m JOIN spaces s ON s.id=m.space_id
	WHERE m.user_id=$1 AND s.lifecycle_state='active' AND ($2::text[] IS NULL OR m.space_id=ANY($2))
), places AS MATERIALIZED (
	SELECT kind,place_id FROM misty_memory_places(ARRAY(SELECT space_id FROM mine)) WHERE remember
		AND NOT misty_run_hides(kind,place_id,$1) AND NOT misty_run_hides('page',parent_id,$1)
), seen AS MATERIALIZED (
	SELECT f.* FROM memory_facts f
	WHERE f.forgotten_at IS NULL AND (
		(NOT f.shared AND f.owner_user_id=$1 AND ($2::text[] IS NULL OR COALESCE(f.space_id,'')='' OR f.space_id=ANY($2)))
		OR (f.shared AND f.space_id IN (SELECT space_id FROM mine)
			AND EXISTS(SELECT 1 FROM space_members o WHERE o.space_id=f.space_id AND o.user_id=f.owner_user_id)))
	AND NOT EXISTS (SELECT 1 FROM memory_fact_sources s WHERE s.fact_id=f.id AND s.kind IN ('channel','team','page') AND NOT (
		(s.kind,s.place_id) IN (SELECT kind,place_id FROM places) AND (s.item_id='' OR CASE s.kind
			WHEN 'channel' THEN EXISTS(SELECT 1 FROM space_messages m WHERE m.id=s.item_id AND m.conversation_id=s.place_id)
			WHEN 'team' THEN EXISTS(SELECT 1 FROM space_tasks t WHERE t.id=s.item_id AND t.team_id=s.place_id)
				OR EXISTS(SELECT 1 FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id WHERE c.id=s.item_id AND t.team_id=s.place_id)
			ELSE true END)))
), old AS (
	SELECT f.id,f.replaced_by AS by_id,s.id AS root FROM memory_facts f JOIN seen s ON f.replaced_by=s.id
	UNION SELECT f.id,f.replaced_by,o.root FROM memory_facts f JOIN old o ON f.replaced_by=o.id
), known AS MATERIALIZED (
	SELECT * FROM seen WHERE id NOT IN (SELECT id FROM old)
) `

const memoryFactColumns = `f.id,f.owner_user_id,COALESCE(u.username,''),COALESCE(f.space_id,''),f.shared,f.statement,f.origin,f.needs_look,
	f.learned_at,f.revision,(SELECT count(*) FROM memory_uses n WHERE n.owner_user_id=$1 AND n.kind='fact' AND n.memory_id=f.id)`

func memoryFactsTx(ctx context.Context, tx *sql.Tx, userID string, spaceIDs []string, rest string, args ...any) ([]MemoryFact, error) {
	rows, err := tx.QueryContext(ctx, memoryScope+`SELECT `+memoryFactColumns+` FROM known f LEFT JOIN users u ON u.id=f.owner_user_id `+rest,
		append([]any{userID, textArray(spaceIDs)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	facts := []MemoryFact{}
	for rows.Next() {
		fact := MemoryFact{Subjects: []MemorySubject{}, Sources: []MemorySource{}, Before: []MemoryBefore{}}
		if err := rows.Scan(&fact.ID, &fact.OwnerUserID, &fact.OwnerName, &fact.SpaceID, &fact.Shared, &fact.Statement, &fact.Origin,
			&fact.NeedsLook, &fact.LearnedAt, &fact.Revision, &fact.Uses); err != nil {
			return nil, err
		}
		fact.Mine = fact.OwnerUserID == userID
		facts = append(facts, fact)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return facts, fillMemoryFactsTx(ctx, tx, userID, spaceIDs, facts)
}

func fillMemoryFactsTx(ctx context.Context, tx *sql.Tx, userID string, spaceIDs []string, facts []MemoryFact) error {
	if len(facts) == 0 {
		return nil
	}
	at, ids := map[string]*MemoryFact{}, make([]string, len(facts))
	for i := range facts {
		at[facts[i].ID], ids[i] = &facts[i], facts[i].ID
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var subject MemorySubject
		if err := rows.Scan(&id, &subject.Key, &subject.Kind, &subject.Name); err != nil {
			return err
		}
		at[id].Subjects = append(at[id].Subjects, subject)
		return nil
	}, `SELECT fact_id,subject_key,kind,name FROM memory_fact_subjects WHERE fact_id=ANY($1) ORDER BY fact_id,position,subject_key`, pq.Array(ids)); err != nil {
		return err
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var source MemorySource
		if err := rows.Scan(&id, &source.Kind, &source.PlaceID, &source.ItemID, &source.HappenedAt, &source.Label); err != nil {
			return err
		}
		at[id].Sources = append(at[id].Sources, source)
		return nil
	}, `SELECT s.fact_id,s.kind,s.place_id,s.item_id,s.happened_at,COALESCE(CASE s.kind
			WHEN 'channel' THEN (SELECT '#'||title FROM space_conversations WHERE id=s.place_id)
			WHEN 'team' THEN (SELECT title FROM space_tasks WHERE id=COALESCE((SELECT task_id FROM space_task_comments WHERE id=s.item_id),s.item_id))
			WHEN 'page' THEN (SELECT name FROM space_artifacts WHERE id=s.place_id)
			WHEN 'chat' THEN (SELECT title FROM owner_agent_sessions WHERE id=s.place_id AND owner_user_id=$2)
			WHEN 'job' THEN (SELECT title FROM owner_bot_jobs WHERE id=s.place_id AND owner_user_id=$2)
			ELSE s.place_id END,'')
		FROM memory_fact_sources s WHERE s.fact_id=ANY($1) ORDER BY s.fact_id,s.happened_at DESC`, pq.Array(ids), userID); err != nil {
		return err
	}
	return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var root string
		var before MemoryBefore
		if err := rows.Scan(&root, &before.ID, &before.Statement, &before.Until); err != nil {
			return err
		}
		if fact := at[root]; fact != nil {
			fact.Before = append(fact.Before, before)
		}
		return nil
	}, memoryScope+`SELECT o.root,f.id,f.statement,f.replaced_at FROM old o JOIN seen f ON f.id=o.id
		WHERE o.root=ANY($3) ORDER BY f.replaced_at DESC`, userID, textArray(spaceIDs), pq.Array(ids))
}

func eachRowTx(ctx context.Context, tx *sql.Tx, read func(*sql.Rows) error, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func memoryFactTx(ctx context.Context, tx *sql.Tx, userID string, spaceIDs []string, factID string) (*MemoryFact, error) {
	facts, err := memoryFactsTx(ctx, tx, userID, spaceIDs, `WHERE f.id=$3`, factID)
	if err != nil {
		return nil, err
	}
	if len(facts) == 0 {
		return nil, ErrMemoryNotFound
	}
	return &facts[0], nil
}

// MemoryFact reads one fact someone may see. spaceIDs narrows the Spaces it may come from, for a Bot's run.
func (db *Database) MemoryFact(ctx context.Context, userID string, spaceIDs []string, factID string) (*MemoryFact, error) {
	var out *MemoryFact
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		if out, err = memoryFactTx(ctx, tx, userID, spaceIDs, factID); err != nil {
			return err
		}
		return noteRunMemoryTx(ctx, tx, []string{factID})
	})
	return out, err
}

func countedTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, query, args...).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return count, err
}
