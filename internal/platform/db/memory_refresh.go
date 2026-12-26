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
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	memoryItemChars     = 1500
	memoryPageChars     = 3000
	memoryKnownFacts    = 80
	maxMemoryChanges    = 60
	memoryCharsPerToken = 3
	memoryRefreshItems  = 200
	maxMemoryOffers     = 3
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
	batch := MemoryBatch{Document: ownPermissionDocument()}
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
	docs, err := permissionDocumentsTx(ctx, tx, spaceID)
	if err != nil {
		return batch, err
	}
	texts := []string{}
	for _, doc := range docs {
		if doc.Shared != "" {
			texts = append(texts, doc.Text)
		}
	}
	batch.Document = strings.Join(texts, "\n\n")
	facts, err := memoryFactsTx(ctx, tx, userID, []string{spaceID}, `WHERE f.shared AND f.space_id=$3 ORDER BY f.confirmed_at DESC LIMIT $4`, spaceID, memoryKnownFacts)
	for _, fact := range facts {
		batch.Known = append(batch.Known, MemoryKnown{ID: fact.ID, Statement: fact.Statement})
	}
	return batch, err
}

func ownPermissionDocument() string {
	texts := []string{}
	for at := range memoryPages {
		if doc := permissionDocument("Misty", at, nil); doc.Own != "" {
			texts = append(texts, doc.Text)
		}
	}
	return strings.Join(texts, "\n\n")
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

// MemoryChange is one thing a refresh learned. Kind is learn, confirm or offer.
type MemoryChange struct {
	Kind       string          `json:"kind"`
	FactID     string          `json:"fact_id"`
	Statement  string          `json:"statement"`
	About      []MemorySubject `json:"about"`
	Sources    []MemorySource  `json:"sources"`
	ReplacesID string          `json:"replaces_id"`
	Title      string          `json:"title"`
	Content    string          `json:"content"`
	Reason     string          `json:"reason"`
}

type MemoryChanges struct {
	DeviceID string         `json:"device_id"`
	SpaceID  string         `json:"space_id"`
	Through  time.Time      `json:"through"`
	AfterID  string         `json:"after_id"`
	Changes  []MemoryChange `json:"changes"`
}

// SaveMemoryChanges checks every change against its sources again before it keeps it. A change that names a place the
// person may not learn from is left out, whatever the model said.
func (db *Database) SaveMemoryChanges(ctx context.Context, userID string, in MemoryChanges) (int, error) {
	if len(in.Changes) > maxMemoryChanges || in.Through.IsZero() || len(in.AfterID) > 200 {
		return 0, ErrMemoryInvalid
	}
	learned := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireRefreshDeviceTx(ctx, tx, userID, in.DeviceID); err != nil {
			return err
		}
		if in.SpaceID != "" {
			if _, err := requireSpaceMemberTx(ctx, tx, in.SpaceID, userID); err != nil {
				return err
			}
		}
		for _, change := range in.Changes {
			kept, err := saveMemoryChangeTx(ctx, tx, userID, in.SpaceID, change)
			if errors.Is(err, ErrMemoryInvalid) || errors.Is(err, ErrMemorySecretDetected) {
				continue
			}
			if err != nil {
				return err
			}
			if kept {
				learned++
			}
		}
		if err := saveMemoryReadTx(ctx, tx, userID, in.SpaceID, MemoryBatch{Through: in.Through, AfterID: in.AfterID}); err != nil {
			return err
		}
		if learned == 0 {
			return nil
		}
		return tellMemoryFactTx(ctx, tx, userID, in.SpaceID, in.SpaceID != "")
	})
	return learned, err
}

func requireRefreshDeviceTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	if err := requireConfirmedDeviceTx(ctx, tx, userID, deviceID); err != nil {
		return err
	}
	refresh, _, err := memoryRefreshTx(ctx, tx, userID)
	if err == nil && refresh.DeviceID != strings.TrimSpace(deviceID) {
		err = ErrSpaceForbidden
	}
	return err
}

func saveMemoryChangeTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, change MemoryChange) (bool, error) {
	sources, outside, err := checkedSourcesTx(ctx, tx, userID, spaceID, change.Sources)
	if err != nil {
		return false, err
	}
	switch change.Kind {
	case "learn":
		origin := "agent"
		if outside {
			origin = "website"
		}
		_, err = addMemoryFactTx(ctx, tx, userID, NewMemoryFact{SpaceID: spaceID, Shared: spaceID != "", Statement: change.Statement, Origin: origin,
			NeedsLook: outside, About: change.About, Sources: sources, ReplacesID: change.ReplacesID})
		return err == nil, err
	case "confirm":
		if outside {
			return false, ErrMemoryInvalid
		}
		_, err = tx.ExecContext(ctx, `UPDATE memory_facts SET confirmed_at=now() WHERE id=$1 AND owner_user_id=$2 AND shared=($3<>'') AND COALESCE(space_id,'')=$3`,
			change.FactID, userID, spaceID)
		return false, err
	case "offer":
		// A how-to never comes from the web, and never from a place where others can write.
		if outside || spaceID != "" {
			return false, ErrMemoryInvalid
		}
		return addMemoryOfferTx(ctx, tx, userID, change)
	}
	return false, ErrMemoryInvalid
}

// checkedSourcesTx keeps the sources that are really the person's and really open, and says whether any read the web.
func checkedSourcesTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, named []MemorySource) ([]MemorySource, bool, error) {
	if len(named) == 0 || len(named) > maxMemoryFactSource {
		return nil, false, ErrMemoryInvalid
	}
	out, outside := []MemorySource{}, false
	for _, source := range named {
		var err error
		if spaceID != "" {
			source.HappenedAt, err = sharedSourceTx(ctx, tx, userID, spaceID, source)
		} else {
			var web bool
			source.HappenedAt, web, err = ownSourceTx(ctx, tx, userID, source)
			outside = outside || web
		}
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrMemoryInvalid
		}
		if err != nil {
			return nil, false, err
		}
		out = append(out, source)
	}
	return out, outside, nil
}

func sharedSourceTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, source MemorySource) (at time.Time, err error) {
	open, err := countedTx(ctx, tx, `SELECT count(*) FROM misty_memory_places(ARRAY[$1]::text[]) WHERE remember AND kind=$2 AND place_id=$3`, spaceID, source.Kind, source.PlaceID)
	if err != nil {
		return at, err
	}
	if open == 0 {
		return at, ErrMemoryInvalid
	}
	switch source.Kind {
	case "channel":
		err = tx.QueryRowContext(ctx, `SELECT created_at FROM space_messages WHERE id=$1 AND conversation_id=$2 AND sender_user_id=$3`,
			source.ItemID, source.PlaceID, userID).Scan(&at)
	case "team":
		err = tx.QueryRowContext(ctx, `SELECT updated_at FROM space_tasks WHERE id=$1 AND team_id=$2 AND created_by_user_id=$3
			UNION ALL SELECT c.created_at FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id WHERE c.id=$1 AND t.team_id=$2 AND c.author_user_id=$3`,
			source.ItemID, source.PlaceID, userID).Scan(&at)
	default:
		err = tx.QueryRowContext(ctx, `SELECT updated_at FROM space_artifacts WHERE id=$1 AND created_by=$2 AND $3=''`,
			source.PlaceID, userID, source.ItemID).Scan(&at)
	}
	return at, err
}

func ownSourceTx(ctx context.Context, tx *sql.Tx, userID string, source MemorySource) (at time.Time, outside bool, err error) {
	var document, sources []byte
	switch source.Kind {
	case "chat":
		if err = tx.QueryRowContext(ctx, `SELECT document,COALESCE(taint_sources,'[]'::jsonb),taint_outside,state_at FROM owner_agent_turns
			WHERE id=$1 AND session_id=$2 AND owner_user_id=$3`, source.ItemID, source.PlaceID, userID).Scan(&document, &sources, &outside, &at); err == nil {
			outside = readSavedTurn(document, sources, outside).Outside
		}
	case "job":
		err = tx.QueryRowContext(ctx, `SELECT taint_outside,COALESCE(finished_at,updated_at) FROM owner_bot_jobs WHERE id=$1 AND owner_user_id=$2 AND $3=''`,
			source.PlaceID, userID, source.ItemID).Scan(&outside, &at)
	case "file":
		err = tx.QueryRowContext(ctx, `SELECT origin='website',updated_at FROM memory_files WHERE id=$1 AND owner_user_id=$2 AND $3=''`,
			source.PlaceID, userID, source.ItemID).Scan(&outside, &at)
	default:
		err = ErrMemoryInvalid
	}
	return at, outside, err
}

// FinishMemoryRefresh records what a refresh did, once.
func (db *Database) FinishMemoryRefresh(ctx context.Context, userID, deviceID string, failed bool, learned, tokens int) (*MemoryRefresh, error) {
	var out MemoryRefresh
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireRefreshDeviceTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		state := "nothing_new"
		if learned > 0 {
			state = "learned"
		}
		if failed {
			state = "failed"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memory_refresh SET last_at=now(),last_state=$2,last_learned=$3,last_tokens=$4 WHERE user_id=$1`,
			userID, state, max(learned, 0), max(tokens, 0)); err != nil {
			return err
		}
		var err error
		if out, _, err = memoryRefreshTx(ctx, tx, userID); err != nil {
			return err
		}
		return tellMemoryTx(ctx, tx, userID)
	})
	return &out, err
}

// MemoryOffer is a how-to that Misty asks to keep.
type MemoryOffer struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

func addMemoryOfferTx(ctx context.Context, tx *sql.Tx, userID string, change MemoryChange) (bool, error) {
	title, content, reason := clipText(change.Title, 120), strings.TrimSpace(change.Content), clipText(change.Reason, 240)
	if title == "" || content == "" || utf8.RuneCountInString(content) > 4000 {
		return false, ErrMemoryInvalid
	}
	if ContainsMemorySecret(title) || ContainsMemorySecret(content) || ContainsMemorySecret(reason) {
		return false, ErrMemorySecretDetected
	}
	// An answered offer keeps its row, so the same how-to is never offered twice.
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_offers(id,owner_user_id,title,content,reason)
		SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM memory_offers WHERE owner_user_id=$2 AND answered_at IS NULL)<$6 ON CONFLICT DO NOTHING`,
		"offer_"+uuid.NewString(), userID, title, content, reason, maxMemoryOffers)
	return false, err
}

// OfferHowTo asks the person whether to keep a how-to an agent wrote. Nothing is kept until they say so.
func (db *Database) OfferHowTo(ctx context.Context, userID, title, content, reason string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := addMemoryOfferTx(ctx, tx, userID, MemoryChange{Title: title, Content: content, Reason: reason}); err != nil {
			return err
		}
		return tellMemoryTx(ctx, tx, userID)
	})
}

func memoryOffersTx(ctx context.Context, tx *sql.Tx, userID string) ([]MemoryOffer, error) {
	offers := []MemoryOffer{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var offer MemoryOffer
		err := rows.Scan(&offer.ID, &offer.Title, &offer.Content, &offer.Reason, &offer.CreatedAt)
		offers = append(offers, offer)
		return err
	}, `SELECT id,title,content,reason,created_at FROM memory_offers WHERE owner_user_id=$1 AND answered_at IS NULL ORDER BY created_at`, userID)
	return offers, err
}

// AnswerMemoryOffer keeps an offered how-to in the person's own folder of a Space, or lets it go.
func (db *Database) AnswerMemoryOffer(ctx context.Context, userID, offerID, spaceID string, keep bool) (*MemoryFile, error) {
	var offer MemoryOffer
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT id,title,content FROM memory_offers WHERE id=$1 AND owner_user_id=$2 AND answered_at IS NULL`,
			offerID, userID).Scan(&offer.ID, &offer.Title, &offer.Content)
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrMemoryNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var file *MemoryFile
	if keep {
		file, _, err = db.WriteMemoryFile(ctx, userID, WriteMemoryFileInput{SpaceID: spaceID, Path: howToPath(offer.Title), Content: offer.Content, Origin: "agent"})
		if err != nil {
			return file, err
		}
	}
	return file, db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE memory_offers SET answered_at=now() WHERE id=$1 AND owner_user_id=$2`, offerID, userID)
		return cmp.Or(err, tellMemoryTx(ctx, tx, userID))
	})
}

func howToPath(title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	name := strings.Join(words, "-")
	if len(name) > 60 {
		name = strings.TrimRight(name[:60], "-")
	}
	return memoryHowToFolder + cmp.Or(name, "how-to") + ".md"
}
