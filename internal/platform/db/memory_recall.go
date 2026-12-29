package db

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

const (
	MaxMemoryHits    = 8
	memoryBriefChars = 2600
)

// MemoryHit is one line of what a search found. Kind is fact, event or how_to.
type MemoryHit struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	Line      string    `json:"line"`
	When      time.Time `json:"when"`
	OwnerName string    `json:"owner_name,omitempty"`
	NeedsLook bool      `json:"needs_look,omitempty"`
	score     float64
}

type MemoryCounts struct {
	Facts  int `json:"facts"`
	Events int `json:"events"`
	HowTos int `json:"how_tos"`
}

// MemoryBrief is what a chat starts with. It stays small however much there is to remember.
type MemoryBrief struct {
	AboutYou []MemoryHit  `json:"about_you"`
	Fitting  []MemoryHit  `json:"fitting"`
	Recent   []MemoryHit  `json:"recent"`
	HowTos   []MemoryHit  `json:"how_tos"`
	Counts   MemoryCounts `json:"counts"`
	// Spaces are where these came from. Private holds when some of them only the owner knows, and SharedOnly when
	// those were left out.
	Spaces     []MemoryBriefSpace `json:"spaces"`
	Private    bool               `json:"private"`
	SharedOnly bool               `json:"shared_only"`
}

type MemoryBriefSpace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// memoryLook says which memories a search may answer with.
type memoryLook struct {
	// ownOnly leaves out teammates' and whatever waits for a look. sharedOnly leaves out what no Space shares.
	ownOnly, sharedOnly bool
}

// memoryWords matches any word of what was asked, so a whole request finds what it touches. More words rank higher.
const memoryWords = `(SELECT replace(plainto_tsquery('english',$3)::text,' & ',' | ')::tsquery)`

func (db *Database) RecallMemory(ctx context.Context, userID string, spaceIDs []string, sessionID, asked string, limit int) ([]MemoryHit, error) {
	if limit < 1 || limit > MaxMemoryHits {
		limit = MaxMemoryHits
	}
	var hits []MemoryHit
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		if hits, err = recallTx(ctx, tx, userID, spaceIDs, asked, limit, memoryLook{}); err != nil {
			return err
		}
		if err := noteRunHitsTx(ctx, tx, hits); err != nil {
			return err
		}
		return useMemoryTx(ctx, tx, userID, sessionID, hits)
	})
	return hits, err
}

// recallTx looks in facts, the past and how-tos at once, because a search that must first pick the right place misses.
func recallTx(ctx context.Context, tx *sql.Tx, userID string, spaceIDs []string, asked string, limit int, look memoryLook) ([]MemoryHit, error) {
	asked = strings.ToValidUTF8(strings.ReplaceAll(asked, "\x00", ""), "")
	if runes := []rune(asked); len(runes) > 2000 {
		asked = string(runes[:2000])
	}
	hits := []MemoryHit{}
	if strings.TrimSpace(asked) == "" {
		return hits, nil
	}
	now := time.Now()
	add := func(kind string, fade float64) func(*sql.Rows) error {
		return func(rows *sql.Rows) error {
			hit := MemoryHit{Kind: kind}
			var rank float64
			var uses int
			if err := rows.Scan(&hit.ID, &hit.Line, &hit.When, &hit.OwnerName, &hit.NeedsLook, &rank, &uses); err != nil {
				return err
			}
			hit.score = rank * (1 + math.Log1p(float64(uses))/4)
			if fade > 0 {
				hit.score *= math.Exp2(-now.Sub(hit.When).Hours() / 24 / fade)
			}
			hits = append(hits, hit)
			return nil
		}
	}
	// A fact is found by the names of what it is about too.
	if err := eachRowTx(ctx, tx, add("fact", 0), memoryScope+`,words AS (SELECT `+memoryWords+` AS q), found AS (
			SELECT f.*,f.search_tsv||COALESCE((SELECT to_tsvector('english',string_agg(s.name,' ')) FROM memory_fact_subjects s WHERE s.fact_id=f.id),''::tsvector) AS doc
			FROM known f WHERE (NOT $4 OR (f.owner_user_id=$1 AND NOT f.needs_look)) AND (NOT $5 OR f.shared))
		SELECT f.id,f.statement,f.learned_at,CASE WHEN f.owner_user_id=$1 THEN '' ELSE COALESCE(u.username,'') END,f.needs_look,
			ts_rank(f.doc,words.q)::float8,(SELECT count(*) FROM memory_uses n WHERE n.owner_user_id=$1 AND n.kind='fact' AND n.memory_id=f.id)
		FROM found f CROSS JOIN words LEFT JOIN users u ON u.id=f.owner_user_id WHERE f.doc @@ words.q ORDER BY 6 DESC LIMIT 40`,
		userID, textArray(spaceIDs), asked, look.ownOnly, look.sharedOnly); err != nil {
		return nil, err
	}
	// The past is the owner's own chats and jobs, which no Space shares.
	if err := eachRowTx(ctx, tx, add("event", 60), `WITH words AS (SELECT `+memoryWords+` AS q)
		SELECT e.id,CASE WHEN e.line='' THEN e.title ELSE e.title||': '||e.line END,e.happened_at,'',false,ts_rank(e.search_tsv,words.q)::float8,0
		FROM memory_events e CROSS JOIN words WHERE e.owner_user_id=$1 AND e.forgotten_at IS NULL AND e.search_tsv @@ words.q AND NOT $4`+eventInSpacesSQL+`
		ORDER BY 6 DESC LIMIT 40`, userID, textArray(spaceIDs), asked, look.sharedOnly); err != nil {
		return nil, err
	}
	if err := eachRowTx(ctx, tx, add("how_to", 0), `WITH words AS (SELECT `+memoryWords+` AS q)
		SELECT f.id,f.path,f.updated_at,CASE WHEN f.owner_user_id=$1 THEN '' ELSE COALESCE(u.username,'') END,false,ts_rank(f.search_tsv,words.q)::float8,
			(SELECT count(*) FROM memory_uses n WHERE n.owner_user_id=$1 AND n.kind='how_to' AND n.memory_id=f.id)
		FROM memory_files f CROSS JOIN words LEFT JOIN users u ON u.id=f.owner_user_id
		WHERE f.trashed_at IS NULL AND f.departed_at IS NULL AND ($2::text[] IS NULL OR f.space_id=ANY($2)) AND f.search_tsv @@ words.q
			AND (NOT $5 OR f.is_public) AND (f.owner_user_id=$1 OR (NOT $4 AND f.is_public AND EXISTS(SELECT 1 FROM space_members m JOIN spaces s ON s.id=m.space_id
				WHERE m.space_id=f.space_id AND m.user_id=$1 AND s.lifecycle_state='active')))
		ORDER BY 6 DESC LIMIT 20`, userID, textArray(spaceIDs), asked, look.ownOnly, look.sharedOnly); err != nil {
		return nil, err
	}
	for at := range hits {
		if hits[at].Kind == "how_to" {
			hits[at].Line = howToTitle(hits[at].Line)
		}
	}
	slices.SortStableFunc(hits, func(a, b MemoryHit) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return 0
	})
	return hits[:min(limit, len(hits))], nil
}

// howToTitle turns a file's path into its name: "how-tos/run-tests-first.md" is "Run tests first".
func howToTitle(path string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	name = strings.TrimSpace(strings.ReplaceAll(strings.TrimSuffix(name, ".md"), "-", " "))
	if name == "" {
		return path
	}
	first, size := utf8.DecodeRuneInString(name)
	return strings.ToUpper(string(first)) + name[size:]
}

func useMemoryTx(ctx context.Context, tx *sql.Tx, userID, sessionID string, hits []MemoryHit) error {
	if sessionID = strings.TrimSpace(sessionID); sessionID == "" || len(sessionID) > 128 || len(hits) == 0 {
		return nil
	}
	kinds, ids := make([]string, len(hits)), make([]string, len(hits))
	for at, hit := range hits {
		kinds[at], ids[at] = hit.Kind, hit.ID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_uses(owner_user_id,session_id,kind,memory_id)
		SELECT $1,$2,u.kind,u.id FROM unnest($3::text[],$4::text[]) AS u(kind,id) ORDER BY u.kind,u.id ON CONFLICT(owner_user_id,session_id,kind,memory_id) DO UPDATE SET used_at=now()`,
		userID, sessionID, pq.Array(kinds), pq.Array(ids)); err != nil {
		return err
	}
	return tellMemoryTx(ctx, tx, userID)
}

func memoryCountsTx(ctx context.Context, tx *sql.Tx, userID string, spaceIDs []string) (counts MemoryCounts, err error) {
	err = tx.QueryRowContext(ctx, memoryScope+`SELECT (SELECT count(*) FROM known),
		(SELECT count(*) FROM memory_events WHERE owner_user_id=$1 AND forgotten_at IS NULL),
		(SELECT count(*) FROM memory_files WHERE owner_user_id=$1 AND trashed_at IS NULL AND departed_at IS NULL)`,
		userID, textArray(spaceIDs)).Scan(&counts.Facts, &counts.Events, &counts.HowTos)
	return counts, err
}

// MemoryBrief picks what a chat starts with: what is known about the person, the few facts and how-tos that fit what
// they asked, and what happened lately. Teammates' facts and anything from a website arrive only when an agent looks.
//
// A Bot starts with what its Spaces share. Were it handed what only its owner knows, everything it does in a Space
// would have to ask first, whatever its owner allowed there.
func (db *Database) MemoryBrief(ctx context.Context, userID string, spaceIDs []string, sessionID, asked string, sharedOnly bool) (*MemoryBrief, error) {
	out := &MemoryBrief{AboutYou: []MemoryHit{}, Fitting: []MemoryHit{}, Recent: []MemoryHit{}, HowTos: []MemoryHit{},
		Spaces: []MemoryBriefSpace{}, SharedOnly: sharedOnly}
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		if out.Counts, err = memoryCountsTx(ctx, tx, userID, spaceIDs); err != nil {
			return err
		}
		left := memoryBriefChars
		taken := map[string]bool{}
		used := []MemoryHit{}
		take := func(list *[]MemoryHit, hit MemoryHit, limit int) {
			size := utf8.RuneCountInString(hit.Line) + 24
			if taken[hit.ID] || len(*list) >= limit || size > left {
				return
			}
			left, taken[hit.ID] = left-size, true
			*list, used = append(*list, hit), append(used, hit)
		}
		facts, err := memoryFactsTx(ctx, tx, userID, spaceIDs, `WHERE f.owner_user_id=$1 AND NOT f.needs_look AND (NOT $3 OR f.shared)
			AND EXISTS(SELECT 1 FROM memory_fact_subjects s WHERE s.fact_id=f.id AND s.subject_key='you') ORDER BY f.confirmed_at DESC LIMIT 12`, sharedOnly)
		if err != nil {
			return err
		}
		for _, fact := range facts {
			take(&out.AboutYou, MemoryHit{Kind: "fact", ID: fact.ID, Line: fact.Statement, When: fact.LearnedAt}, 6)
		}
		fitting, err := recallTx(ctx, tx, userID, spaceIDs, asked, 24, memoryLook{ownOnly: true, sharedOnly: sharedOnly})
		if err != nil {
			return err
		}
		for _, hit := range fitting {
			switch hit.Kind {
			case "fact":
				take(&out.Fitting, hit, 6)
			case "how_to":
				take(&out.HowTos, hit, 4)
			}
		}
		events, err := memoryEventsTx(ctx, tx, `AND e.happened_at>now()-interval '14 days' AND e.source_id<>$3 AND NOT $4`+eventInSpacesSQL+` ORDER BY e.happened_at DESC LIMIT 5`,
			userID, textArray(spaceIDs), sessionID, sharedOnly)
		if err != nil {
			return err
		}
		for _, event := range events {
			take(&out.Recent, MemoryHit{Kind: "event", ID: event.ID, Line: clipText(event.Title, 100), When: event.HappenedAt}, 5)
		}
		if err := noteRunHitsTx(ctx, tx, used); err != nil {
			return err
		}
		ids := make([]string, len(used))
		for at, hit := range used {
			ids[at] = hit.ID
		}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var space MemoryBriefSpace
			err := rows.Scan(&space.ID, &space.Name)
			out.Spaces = append(out.Spaces, space)
			return err
		}, `SELECT s.id,s.name FROM spaces s WHERE s.id IN (SELECT space_id FROM memory_facts WHERE id=ANY($1)
			UNION SELECT space_id FROM memory_files WHERE id=ANY($1)) ORDER BY s.name,s.id`, pq.Array(ids)); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM memory_events WHERE id=ANY($1))
			OR EXISTS(SELECT 1 FROM memory_facts WHERE id=ANY($1) AND NOT shared)
			OR EXISTS(SELECT 1 FROM memory_files WHERE id=ANY($1) AND NOT is_public)`, pq.Array(ids)).Scan(&out.Private); err != nil {
			return err
		}
		return useMemoryTx(ctx, tx, userID, sessionID, slices.DeleteFunc(used, func(hit MemoryHit) bool { return hit.Kind == "event" }))
	})
	return out, err
}
