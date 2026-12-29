package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	memoryItemChars     = 1500
	memoryPageChars     = 3000
	memoryKnownFacts    = 80
	memoryCharsPerToken = 3
	memoryRefreshItems  = 200
)

var memoryRefreshEvery = []int{0, 15, 60, 360, 1440}

// MemoryRefresh is how often someone's memory refreshes and what the last time did. EveryMinutes is 0 when it is off.
type MemoryRefresh struct {
	EveryMinutes int        `json:"every_minutes"`
	DeviceID     string     `json:"device_id"`
	EngineID     string     `json:"engine_id"`
	Model        string     `json:"model"`
	TokenLimit   int        `json:"token_limit"`
	AskedAt      *time.Time `json:"asked_at,omitempty"`
	LastAt       *time.Time `json:"last_at,omitempty"`
	LastState    string     `json:"last_state"`
	LastLearned  int        `json:"last_learned"`
	LastTokens   int        `json:"last_tokens"`
}

func (refresh MemoryRefresh) due(now time.Time) bool {
	if refresh.AskedAt != nil && (refresh.LastAt == nil || refresh.AskedAt.After(*refresh.LastAt)) {
		return true
	}
	return refresh.EveryMinutes > 0 && (refresh.LastAt == nil || !now.Before(refresh.LastAt.Add(time.Duration(refresh.EveryMinutes)*time.Minute)))
}

func memoryRefreshTx(ctx context.Context, tx *sql.Tx, userID string) (refresh MemoryRefresh, since time.Time, err error) {
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory_refresh(user_id) VALUES($1) ON CONFLICT DO NOTHING`, userID); err != nil {
		return refresh, since, err
	}
	err = tx.QueryRowContext(ctx, `SELECT every_minutes,device_id,engine_id,model,token_limit,asked_at,last_at,last_state,last_learned,last_tokens,since
		FROM memory_refresh WHERE user_id=$1 FOR UPDATE`, userID).Scan(&refresh.EveryMinutes, &refresh.DeviceID, &refresh.EngineID, &refresh.Model,
		&refresh.TokenLimit, &refresh.AskedAt, &refresh.LastAt, &refresh.LastState, &refresh.LastLearned, &refresh.LastTokens, &since)
	return refresh, since, err
}

func (db *Database) MemoryRefresh(ctx context.Context, userID string) (*MemoryRefresh, error) {
	var out MemoryRefresh
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		out, _, err = memoryRefreshTx(ctx, tx, userID)
		return err
	})
	return &out, err
}

type MemoryRefreshPatch struct {
	EveryMinutes *int    `json:"every_minutes"`
	DeviceID     *string `json:"device_id"`
	EngineID     *string `json:"engine_id"`
	Model        *string `json:"model"`
	TokenLimit   *int    `json:"token_limit"`
	// Now asks the chosen computer to refresh as soon as it can.
	Now bool `json:"now"`
}

func (db *Database) UpdateMemoryRefresh(ctx context.Context, userID string, patch MemoryRefreshPatch) (*MemoryRefresh, error) {
	var out MemoryRefresh
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		next, _, err := memoryRefreshTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		for _, change := range []struct {
			to   *string
			from *string
		}{{&next.DeviceID, patch.DeviceID}, {&next.EngineID, patch.EngineID}, {&next.Model, patch.Model}} {
			if change.from != nil {
				if *change.to = strings.TrimSpace(*change.from); len(*change.to) > 128 {
					return ErrMemoryInvalid
				}
			}
		}
		if patch.EveryMinutes != nil {
			next.EveryMinutes = *patch.EveryMinutes
		}
		if patch.TokenLimit != nil {
			next.TokenLimit = *patch.TokenLimit
		}
		if !slices.Contains(memoryRefreshEvery, next.EveryMinutes) || next.TokenLimit < 2000 || next.TokenLimit > 200000 {
			return ErrMemoryInvalid
		}
		if patch.DeviceID != nil && next.DeviceID != "" {
			if err := requireConfirmedDeviceTx(ctx, tx, userID, next.DeviceID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memory_refresh SET every_minutes=$2,device_id=$3,engine_id=$4,model=$5,token_limit=$6,
			asked_at=CASE WHEN $7 THEN now() ELSE asked_at END,updated_at=now() WHERE user_id=$1`,
			userID, next.EveryMinutes, next.DeviceID, next.EngineID, next.Model, next.TokenLimit, patch.Now); err != nil {
			return err
		}
		if out, _, err = memoryRefreshTx(ctx, tx, userID); err != nil {
			return err
		}
		return tellMemoryTx(ctx, tx, userID)
	})
	return &out, err
}

// MemoryItem is one new thing to learn from. Text of a page is empty, because the server keeps only its file.
type MemoryItem struct {
	Kind       string    `json:"kind"`
	PlaceID    string    `json:"place_id"`
	ItemID     string    `json:"item_id"`
	Place      string    `json:"place"`
	Text       string    `json:"text"`
	Version    int64     `json:"version,omitempty"`
	HappenedAt time.Time `json:"happened_at"`
	outside    bool
	key        string
}

type MemoryKnown struct {
	ID        string `json:"id"`
	Statement string `json:"statement"`
}

// MemoryBatch is what one call to a model reads. The person's own things and each Space's never share a call, so a
// private sentence can't end up in a shared fact.
type MemoryBatch struct {
	SpaceID   string        `json:"space_id"`
	SpaceName string        `json:"space_name"`
	Document  string        `json:"document"`
	Items     []MemoryItem  `json:"items"`
	Known     []MemoryKnown `json:"known"`
	Through   time.Time     `json:"through"`
	AfterID   string        `json:"after_id"`
	More      bool          `json:"more"`
}

type MemoryRefreshStart struct {
	// State is ready, not_due or other_device.
	State   string        `json:"state"`
	Refresh MemoryRefresh `json:"refresh"`
	Batches []MemoryBatch `json:"batches"`
}

// StartMemoryRefresh hands the chosen computer what is new, already without anything private. The first computer that
// asks becomes the chosen one, and no other takes over when it is asleep.
func (db *Database) StartMemoryRefresh(ctx context.Context, userID, deviceID string) (*MemoryRefreshStart, error) {
	out := &MemoryRefreshStart{State: "ready", Batches: []MemoryBatch{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireConfirmedDeviceTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		refresh, since, err := memoryRefreshTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if refresh.DeviceID == "" {
			refresh.DeviceID = deviceID
			if _, err := tx.ExecContext(ctx, `UPDATE memory_refresh SET device_id=$2 WHERE user_id=$1`, userID, deviceID); err != nil {
				return err
			}
		}
		out.Refresh = refresh
		if refresh.DeviceID != deviceID {
			out.State = "other_device"
			return nil
		}
		if !refresh.due(time.Now()) {
			out.State = "not_due"
			return nil
		}
		left := refresh.TokenLimit * memoryCharsPerToken
		own, err := ownMemoryBatchTx(ctx, tx, userID, since, &left)
		if err != nil {
			return err
		}
		out.Batches = append(out.Batches, own)
		type space struct{ id, name string }
		spaces := []space{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var s space
			err := rows.Scan(&s.id, &s.name)
			spaces = append(spaces, s)
			return err
		}, `SELECT s.id,s.name FROM space_members m JOIN spaces s ON s.id=m.space_id WHERE m.user_id=$1 AND s.lifecycle_state='active' ORDER BY s.id`, userID); err != nil {
			return err
		}
		for _, s := range spaces {
			batch, err := spaceMemoryBatchTx(ctx, tx, userID, s.id, s.name, since, &left)
			if err != nil {
				return err
			}
			out.Batches = append(out.Batches, batch)
		}
		out.Batches = slices.DeleteFunc(out.Batches, func(batch MemoryBatch) bool { return len(batch.Items) == 0 })
		return nil
	})
	return out, err
}

func memoryReadTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, since time.Time) (through time.Time, after string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT through,after_id FROM memory_refresh_reads WHERE user_id=$1 AND space_id=$2`, userID, spaceID).Scan(&through, &after)
	if errors.Is(err, sql.ErrNoRows) {
		return since, "", nil
	}
	return through, after, err
}

// fill keeps the oldest items that still fit, so the next refresh goes on where this one stopped.
func (batch *MemoryBatch) fill(items []MemoryItem, left *int) {
	batch.Items = []MemoryItem{}
	for _, item := range items {
		item.Text = clipText(item.Text, memoryItemChars)
		size := utf8.RuneCountInString(item.Text) + 80
		if item.Kind == "page" {
			size += memoryPageChars
		}
		if size > *left {
			batch.More = true
			return
		}
		batch.Through, batch.AfterID = item.HappenedAt, item.key
		// Nothing with a password or key in it leaves for a model.
		if item.Kind != "page" && (item.Text == "" || ContainsMemorySecret(item.Text)) {
			continue
		}
		*left -= size
		batch.Items = append(batch.Items, item)
	}
	batch.More = len(items) == memoryRefreshItems
}

func ownMemoryBatchTx(ctx context.Context, tx *sql.Tx, userID string, since time.Time, left *int) (MemoryBatch, error) {
	batch := MemoryBatch{Document: memoryDocument("", nil)}
	through, after, err := memoryReadTx(ctx, tx, userID, "", since)
	if err != nil {
		return batch, err
	}
	items := []MemoryItem{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var item MemoryItem
		var document, sources []byte
		if err := rows.Scan(&item.Kind, &item.PlaceID, &item.ItemID, &item.Place, &document, &sources, &item.outside, &item.HappenedAt, &item.key); err != nil {
			return err
		}
		item.Text, item.outside = ownItemText(item.Kind, document, sources, item.outside)
		items = append(items, item)
		return nil
	}, `SELECT kind,place_id,item_id,place,document,sources,outside,at,key FROM (
			SELECT 'chat' AS kind,t.session_id AS place_id,t.id AS item_id,s.title AS place,t.document,COALESCE(t.taint_sources,'[]'::jsonb) AS sources,
				t.taint_outside AS outside,t.state_at AS at,('t:'||t.id) COLLATE "C" AS key
			FROM owner_agent_turns t JOIN owner_agent_sessions s ON s.id=t.session_id
			WHERE t.owner_user_id=$1 AND t.state='completed' AND t.job_id='' AND t.state_at>=$2
			UNION ALL
			SELECT 'job',j.id,'',j.title,COALESCE(j.report_json,'{}'::jsonb),COALESCE(j.taint_sources,'[]'::jsonb),j.taint_outside,j.finished_at,('j:'||j.id) COLLATE "C"
			FROM owner_bot_jobs j WHERE j.owner_user_id=$1 AND j.finished_at>=$2 AND j.state IN ('completed','failed','stuck')
			UNION ALL
			SELECT 'file',f.id,'',f.path,to_jsonb(f.content),'[]'::jsonb,f.origin='website',GREATEST(f.updated_at,$4),('f:'||f.id) COLLATE "C"
			FROM memory_files f WHERE f.owner_user_id=$1 AND f.trashed_at IS NULL AND f.departed_at IS NULL AND f.path NOT LIKE 'how-tos/%'
		) found WHERE (at,key)>($2,$3 COLLATE "C") ORDER BY at,key LIMIT $5`, userID, through, after, since, memoryRefreshItems); err != nil {
		return batch, err
	}
	if batch.fill(items, left); len(batch.Items) == 0 {
		return batch, saveMemoryReadTx(ctx, tx, userID, "", batch)
	}
	err = eachRowTx(ctx, tx, batch.know, `SELECT id,statement FROM memory_facts WHERE owner_user_id=$1 AND NOT shared AND forgotten_at IS NULL
		AND replaced_by IS NULL ORDER BY confirmed_at DESC LIMIT $2`, userID, memoryKnownFacts)
	return batch, err
}

func (batch *MemoryBatch) know(rows *sql.Rows) error {
	var known MemoryKnown
	err := rows.Scan(&known.ID, &known.Statement)
	batch.Known = append(batch.Known, known)
	return err
}

func ownItemText(kind string, document, sources []byte, outside bool) (string, bool) {
	switch kind {
	case "file":
		var text string
		_ = json.Unmarshal(document, &text)
		return text, outside
	case "job":
		var report struct {
			Done string `json:"done"`
		}
		saved := readSavedTurn([]byte(`{}`), sources, outside)
		if !saved.Private {
			_ = json.Unmarshal(document, &report)
		}
		return report.Done, saved.Outside
	}
	saved := readSavedTurn(document, sources, outside)
	lines := []string{}
	if saved.Asked != "" {
		lines = append(lines, "Person: "+clipText(saved.Asked, 900))
	}
	if saved.Answered != "" {
		lines = append(lines, "Agent: "+clipText(saved.Answered, 500))
	}
	return strings.Join(lines, "\n"), saved.Outside
}

// spaceMemoryBatchTx is what the person themself said, planned or wrote where everyone in the Space can read it.
// Fifteen teammates don't each pay to read the same channel.
func spaceMemoryBatchTx(ctx context.Context, tx *sql.Tx, userID, spaceID, name string, since time.Time, left *int) (MemoryBatch, error) {
	batch := MemoryBatch{SpaceID: spaceID, SpaceName: name}
	through, after, err := memoryReadTx(ctx, tx, userID, spaceID, since)
	if err != nil {
		return batch, err
	}
	items := []MemoryItem{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var item MemoryItem
		err := rows.Scan(&item.Kind, &item.PlaceID, &item.ItemID, &item.Place, &item.Text, &item.Version, &item.HappenedAt, &item.key)
		items = append(items, item)
		return err
	}, `WITH places AS MATERIALIZED (SELECT * FROM misty_memory_places(ARRAY[$1]::text[]) WHERE remember AND NOT is_group)
		SELECT * FROM (
			SELECT 'channel' AS kind,p.place_id,m.id AS item_id,'#'||p.name AS place,
				(SELECT COALESCE(string_agg(COALESCE(part->>'text',part->>'label',''),'' ORDER BY n),'') FROM jsonb_array_elements(m.content) WITH ORDINALITY AS parts(part,n)) AS body,
				0::bigint AS version,m.created_at AS at,('m:'||m.id) COLLATE "C" AS key
			FROM space_messages m JOIN places p ON p.kind='channel' AND p.place_id=m.conversation_id
			WHERE m.sender_user_id=$2 AND m.created_at>=$3
			UNION ALL
			SELECT 'team',p.place_id,t.id,p.name,t.title||CASE WHEN t.description='' THEN '' ELSE E'\n'||t.description END||E'\nStatus: '||t.status||
				COALESCE(E'\nDue: '||t.due_on::text,''),t.revision,t.updated_at,('k:'||t.id) COLLATE "C"
			FROM space_tasks t JOIN places p ON p.kind='team' AND p.place_id=t.team_id
			WHERE t.created_by_user_id=$2 AND t.updated_at>=$3 AND t.archived_at IS NULL
			UNION ALL
			SELECT 'team',p.place_id,c.id,t.title,c.body,0,c.created_at,('c:'||c.id) COLLATE "C"
			FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id JOIN places p ON p.kind='team' AND p.place_id=t.team_id
			WHERE c.author_user_id=$2 AND c.created_at>=$3
			UNION ALL
			SELECT 'page',p.place_id,'',a.name,'',a.current_version,a.updated_at,('p:'||a.id) COLLATE "C"
			FROM space_artifacts a JOIN places p ON p.kind='page' AND p.place_id=a.id
			WHERE a.created_by=$2 AND a.updated_at>=$3
		) found WHERE (at,key)>($3,$4 COLLATE "C") ORDER BY at,key LIMIT $5`, spaceID, userID, through, after, memoryRefreshItems); err != nil {
		return batch, err
	}
	if batch.fill(items, left); len(batch.Items) == 0 {
		return batch, saveMemoryReadTx(ctx, tx, userID, spaceID, batch)
	}
	places, err := memoryPlacesTx(ctx, tx, spaceID)
	if err != nil {
		return batch, err
	}
	batch.Document = memoryDocument(name, places)
	facts, err := memoryFactsTx(ctx, tx, userID, []string{spaceID}, `WHERE f.shared AND f.space_id=$3 ORDER BY f.confirmed_at DESC LIMIT $4`, spaceID, memoryKnownFacts)
	for _, fact := range facts {
		batch.Known = append(batch.Known, MemoryKnown{ID: fact.ID, Statement: fact.Statement})
	}
	return batch, err
}

func saveMemoryReadTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, batch MemoryBatch) error {
	if batch.Through.IsZero() {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_refresh_reads AS r (user_id,space_id,through,after_id) VALUES($1,$2,$3,$4)
		ON CONFLICT(user_id,space_id) DO UPDATE SET through=EXCLUDED.through,after_id=EXCLUDED.after_id
		WHERE (r.through,r.after_id)<(EXCLUDED.through,EXCLUDED.after_id)`, userID, spaceID, batch.Through, batch.AfterID)
	return err
}
