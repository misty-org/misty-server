package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/lib/pq"
)

// MemoryGraph is everything the Memory page draws, small enough for a phone. Details of a fact are read one at a time.
type MemoryGraph struct {
	SpaceID string             `json:"space_id"`
	Facts   []MemoryGraphFact  `json:"facts"`
	Events  []MemoryEvent      `json:"events"`
	HowTos  []MemoryGraphHowTo `json:"how_tos"`
	Now     []MemoryNow        `json:"now"`
	Offers  []MemoryOffer      `json:"offers"`
	Refresh MemoryRefresh      `json:"refresh"`
}

type MemoryGraphFact struct {
	ID        string          `json:"id"`
	Statement string          `json:"statement"`
	OwnerName string          `json:"owner_name"`
	Mine      bool            `json:"mine"`
	Shared    bool            `json:"shared"`
	NeedsLook bool            `json:"needs_look,omitempty"`
	LearnedAt time.Time       `json:"learned_at"`
	Until     *time.Time      `json:"until,omitempty"`
	Subjects  []MemorySubject `json:"subjects"`
	// Chats are the person's own chats and jobs it came from, which join it to the past.
	Chats []string `json:"chats"`
}

type MemoryGraphHowTo struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Path      string    `json:"path"`
	Mine      bool      `json:"mine"`
	OwnerName string    `json:"owner_name"`
	Shared    bool      `json:"shared"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// MemoryNow is a chat or job that is going on, with the memories it loaded.
type MemoryNow struct {
	SessionID string    `json:"session_id"`
	JobID     string    `json:"job_id,omitempty"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Since     time.Time `json:"since"`
	Uses      []string  `json:"uses"`
}

func (db *Database) MemoryGraph(ctx context.Context, userID, spaceID string) (*MemoryGraph, error) {
	out := &MemoryGraph{SpaceID: spaceID, Facts: []MemoryGraphFact{}, HowTos: []MemoryGraphHowTo{}, Now: []MemoryNow{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		if _, err = requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err = graphFactsTx(ctx, tx, userID, spaceID, out); err != nil {
			return err
		}
		if out.Events, err = memoryEventsTx(ctx, tx, `ORDER BY e.happened_at DESC LIMIT $2`, userID, memoryGraphEvents); err != nil {
			return err
		}
		if err = eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var howTo MemoryGraphHowTo
			err := rows.Scan(&howTo.ID, &howTo.Path, &howTo.Mine, &howTo.OwnerName, &howTo.Shared, &howTo.CreatedAt, &howTo.UpdatedAt)
			howTo.Title = howToTitle(howTo.Path)
			out.HowTos = append(out.HowTos, howTo)
			return err
		}, `SELECT f.id,f.path,f.owner_user_id=$1,COALESCE(u.username,''),f.is_public,f.created_at,f.updated_at
			FROM memory_files f LEFT JOIN users u ON u.id=f.owner_user_id
			WHERE f.space_id=$2 AND f.trashed_at IS NULL AND f.departed_at IS NULL AND (f.owner_user_id=$1 OR f.is_public)
			ORDER BY f.updated_at DESC LIMIT $3`, userID, spaceID, memoryGraphHowTos); err != nil {
			return err
		}
		if err = eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var now MemoryNow
			err := rows.Scan(&now.SessionID, &now.JobID, &now.Title, &now.State, &now.Since, pq.Array(&now.Uses))
			out.Now = append(out.Now, now)
			return err
		}, `SELECT DISTINCT ON (t.session_id) t.session_id,t.job_id,COALESCE(NULLIF(j.title,''),s.title),t.state,t.started_at,
				ARRAY(SELECT u.memory_id FROM memory_uses u WHERE u.owner_user_id=$1 AND u.session_id IN (t.session_id,t.job_id) ORDER BY u.used_at DESC LIMIT 40)
			FROM owner_agent_turns t JOIN owner_agent_sessions s ON s.id=t.session_id LEFT JOIN owner_bot_jobs j ON j.id=NULLIF(t.job_id,'')
			WHERE t.owner_user_id=$1 AND t.state IN ('running','needs_you') AND t.updated_at>now()-interval '1 day'
			ORDER BY t.session_id,t.started_at DESC LIMIT 40`, userID); err != nil {
			return err
		}
		if out.Offers, err = memoryOffersTx(ctx, tx, userID); err != nil {
			return err
		}
		out.Refresh, _, err = memoryRefreshTx(ctx, tx, userID)
		return err
	})
	return out, err
}

func graphFactsTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, out *MemoryGraph) error {
	at := map[string]int{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		fact := MemoryGraphFact{Subjects: []MemorySubject{}}
		var until sql.NullTime
		if err := rows.Scan(&fact.ID, &fact.Statement, &fact.OwnerName, &fact.Mine, &fact.Shared, &fact.NeedsLook, &fact.LearnedAt, &until, pq.Array(&fact.Chats)); err != nil {
			return err
		}
		if until.Valid {
			fact.Until = &until.Time
		}
		at[fact.ID] = len(out.Facts)
		out.Facts = append(out.Facts, fact)
		return nil
	}, memoryScope+`SELECT f.id,f.statement,COALESCE(u.username,''),f.owner_user_id=$1,f.shared,f.needs_look,f.learned_at,
			CASE WHEN f.id IN (SELECT id FROM old) THEN f.replaced_at END,
			ARRAY(SELECT s.place_id FROM memory_fact_sources s WHERE s.fact_id=f.id AND s.kind IN ('chat','job') AND f.owner_user_id=$1)
		FROM seen f LEFT JOIN users u ON u.id=f.owner_user_id ORDER BY (f.replaced_by IS NULL) DESC,f.learned_at DESC LIMIT $3`,
		userID, pq.Array([]string{spaceID}), memoryGraphFacts); err != nil {
		return err
	}
	ids := make([]string, 0, len(at))
	for id := range at {
		ids = append(ids, id)
	}
	return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var subject MemorySubject
		if err := rows.Scan(&id, &subject.Key, &subject.Kind, &subject.Name); err != nil {
			return err
		}
		fact := &out.Facts[at[id]]
		fact.Subjects = append(fact.Subjects, subject)
		return nil
	}, `SELECT fact_id,subject_key,kind,name FROM memory_fact_subjects WHERE fact_id=ANY($1) ORDER BY fact_id,position,subject_key`, pq.Array(ids))
}

// CleanMemory lets go of facts that were forgotten, or whose place has been private, for 30 days. A place that opens
// again within that time brings its facts back.
func (db *Database) CleanMemory(ctx context.Context, limit int) (int, error) {
	var gone int64
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `WITH places AS MATERIALIZED (SELECT kind,place_id FROM misty_memory_places(NULL) WHERE remember),
			state AS (SELECT f.id,EXISTS(SELECT 1 FROM memory_fact_sources s WHERE s.fact_id=f.id AND s.kind IN ('channel','team','page')
				AND (s.kind,s.place_id) NOT IN (SELECT kind,place_id FROM places))
				OR (f.shared AND NOT EXISTS(SELECT 1 FROM space_members m WHERE m.space_id=f.space_id AND m.user_id=f.owner_user_id)) AS closed
				FROM memory_facts f WHERE f.space_id IS NOT NULL)
			UPDATE memory_facts f SET closed_since=CASE WHEN state.closed THEN now() END FROM state
			WHERE state.id=f.id AND state.closed<>(f.closed_since IS NOT NULL)`); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM memory_facts WHERE id IN (SELECT id FROM memory_facts
			WHERE COALESCE(forgotten_at,closed_since)<now()-interval '30 days' AND (forgotten_at IS NOT NULL OR closed_since IS NOT NULL) LIMIT $1)`, limit)
		if err != nil {
			return err
		}
		if gone, err = result.RowsAffected(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM memory_events WHERE forgotten_at<now()-interval '30 days'`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM memory_uses WHERE used_at<now()-interval '180 days'`)
		return err
	})
	return int(gone), err
}
