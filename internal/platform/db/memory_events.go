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

	"github.com/google/uuid"
)

// MemoryEvent is one dated line for a finished chat or Bot job. Only its owner sees it.
type MemoryEvent struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	SourceID   string    `json:"source_id"`
	Title      string    `json:"title"`
	Line       string    `json:"line"`
	State      string    `json:"state"`
	HappenedAt time.Time `json:"happened_at"`
}

const memoryEventColumns = `e.id,e.kind,e.source_id,e.title,e.line,e.state,e.happened_at`

func scanMemoryEvent(rows interface{ Scan(...any) error }) (MemoryEvent, error) {
	var event MemoryEvent
	err := rows.Scan(&event.ID, &event.Kind, &event.SourceID, &event.Title, &event.Line, &event.State, &event.HappenedAt)
	return event, err
}

func memoryEventsTx(ctx context.Context, tx *sql.Tx, rest string, args ...any) ([]MemoryEvent, error) {
	events := []MemoryEvent{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		event, err := scanMemoryEvent(rows)
		events = append(events, event)
		return err
	}, `SELECT `+memoryEventColumns+` FROM memory_events e WHERE e.owner_user_id=$1 AND e.forgotten_at IS NULL `+rest, args...)
	return events, err
}

func clipText(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return strings.TrimSpace(string([]rune(text)[:limit-1])) + "…"
}

// firstSentence is how a reply starts, without the marks of its Markdown.
func firstSentence(text string) string {
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>-*0123456789. "))
		line = strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)
		if line == "" {
			continue
		}
		if end := strings.Index(line, ". "); end > 0 {
			line = line[:end+1]
		}
		return clipText(line, 280)
	}
	return ""
}

// savedTurn is what memory may use of a turn. Private means the agent opened something of a Space or a calendar on the
// way, so its answer could repeat a private page, and Outside that it read the web.
type savedTurn struct {
	Asked, Answered string
	// Said is the answer even when it is private, for the owner's own lists only.
	Said string

	Private, Outside bool
	// ByItself means that Misty started the turn, because an agent finished or an answer came. Its prompt is Misty's own
	// report, so nobody asked, said or decided what is in it, and Asked is empty.
	ByItself bool
}

// wakePrompt is how the background program starts a prompt nobody typed. A Bot's turns, and those from before turns said
// so themselves, are known by it.
const wakePrompt = "[WAKE EVENTS"

// spaceDomains are the tools whose answers may hold what someone marked private.
var spaceDomains = []string{"spaces", "teams", "library", "calendar", "pages", "docs", "sheets", "slides", "canvas", "notebook", "chats", "bots"}

func (turn *savedTurn) reached(tool string) {
	domain := strings.FieldsFunc(strings.TrimPrefix(tool, "mcp__misty__"), func(r rune) bool { return r == '.' || r == '_' })
	if len(domain) > 0 {
		turn.Private = turn.Private || slices.Contains(spaceDomains, domain[0])
		turn.Outside = turn.Outside || domain[0] == "browser"
	}
}

func readSavedTurn(document, sources []byte, outside bool) savedTurn {
	out := savedTurn{Outside: outside}
	var reached []string
	out.Private = len(sources) > 0 && json.Unmarshal(sources, &reached) != nil
	for _, tool := range reached {
		out.reached(tool)
	}
	var turn struct {
		Run    map[string]any `json:"run"`
		Events []struct {
			Kind    string `json:"kind"`
			Payload struct {
				Text  string `json:"text"`
				Delta string `json:"delta"`
				Item  struct {
					Type   string `json:"type"`
					Kind   string `json:"kind"`
					Name   string `json:"name"`
					Server string `json:"server"`
					// Command is a shell step's line, and Input what a tool was given.
					Command string          `json:"command"`
					Input   json.RawMessage `json:"input"`
				} `json:"item"`
			} `json:"payload"`
		} `json:"events"`
	}
	if json.Unmarshal(document, &turn) != nil {
		// What can't be read can't be vouched for.
		return savedTurn{Private: true, Outside: true}
	}
	for _, event := range turn.Events {
		if event.Kind == "message" || event.Kind == "text_delta" {
			if text := strings.TrimSpace(event.Payload.Delta + event.Payload.Text); text != "" {
				out.Answered = text
			}
		}
		item := event.Payload.Item
		switch {
		case item.Type == "search" && item.Kind == "web":
			out.Outside = true
		case item.Type == "command":
			out.used(areasInShell(item.Command))
		case item.Type != "tool":
		case item.Name == "mcp__misty__misty" || item.Server == "misty" && item.Name == "misty":
			var given struct {
				Run *string `json:"run"`
			}
			if json.Unmarshal(item.Input, &given) != nil || given.Run == nil {
				// Without its command nobody can say what it read.
				out.used([]string{unknownArea})
			} else {
				out.used(areasTyped(*given.Run))
			}
		case item.Server == "misty" || strings.HasPrefix(item.Name, "mcp__misty__"):
			out.reached(item.Name)
		default:
			out.Outside = out.Outside || item.Server != "" || strings.HasPrefix(item.Name, "mcp__") || strings.HasPrefix(item.Name, "Web")
		}
	}
	asked, _ := turn.Run["prompt"].(string)
	asked = strings.TrimSpace(asked)
	byItself, _ := turn.Run["by_itself"].(bool)
	if out.ByItself = byItself || strings.HasPrefix(asked, wakePrompt); !out.ByItself {
		out.Asked = asked
	} else {
		// A report says what the agent behind it had read, and the answer could repeat that.
		out.Private, out.Outside = out.Private || strings.Contains(asked, ` taint="private`), out.Outside || strings.Contains(asked, `outside">`)
	}
	out.Said = out.Answered
	if out.Private {
		out.Answered = ""
	}
	return out
}

func saveMemoryEventTx(ctx context.Context, tx *sql.Tx, userID string, event MemoryEvent) error {
	if event.Title = clipText(event.Title, 160); event.Title == "" || ContainsMemorySecret(event.Title) {
		return nil
	}
	if ContainsMemorySecret(event.Line) {
		event.Line = ""
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_events(id,owner_user_id,kind,source_id,title,line,state,happened_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(owner_user_id,kind,source_id) DO UPDATE
		SET title=EXCLUDED.title,line=EXCLUDED.line,state=EXCLUDED.state,happened_at=EXCLUDED.happened_at`,
		"evt_"+uuid.NewString(), userID, event.Kind, event.SourceID, event.Title, clipText(event.Line, 280), event.State, event.HappenedAt)
	return err
}

// rememberChatTx writes the line of a chat whose turn just ended, in place of its last one. It costs no model anything.
func rememberChatTx(ctx context.Context, tx *sql.Tx, userID, sessionID string, turn PutOwnerAgentTurnInput) error {
	if turn.State != "completed" || strings.TrimSpace(turn.JobID) != "" {
		return nil
	}
	var title string
	if err := tx.QueryRowContext(ctx, `SELECT title FROM owner_agent_sessions WHERE id=$1`, sessionID).Scan(&title); err != nil {
		return err
	}
	saved := readSavedTurn(turn.Document, turn.TaintSources, turn.TaintOutside)
	if strings.TrimSpace(title) == "" {
		title = firstSentence(saved.Asked)
	}
	if title == "" && saved.ByItself {
		// The chat goes on being about what the person asked before.
		err := tx.QueryRowContext(ctx, `SELECT title FROM memory_events WHERE owner_user_id=$1 AND kind='chat' AND source_id=$2`, userID, sessionID).Scan(&title)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return saveMemoryEventTx(ctx, tx, userID, MemoryEvent{Kind: "chat", SourceID: sessionID, Title: title,
		Line: firstSentence(saved.Answered), State: turn.State, HappenedAt: time.Now().UTC()})
}

func rememberJobTx(ctx context.Context, tx *sql.Tx, userID string, job *OwnerBotJob) error {
	var report struct {
		Done string `json:"done"`
	}
	reached := readSavedTurn([]byte(`{}`), job.TaintSources, job.TaintOutside)
	if !reached.Private {
		_ = json.Unmarshal(job.ReportJSON, &report)
	}
	return saveMemoryEventTx(ctx, tx, userID, MemoryEvent{Kind: "job", SourceID: job.ID, Title: job.Title,
		Line: firstSentence(report.Done), State: job.State, HappenedAt: time.Now().UTC()})
}

// MemoryEventTurn is what was asked in one turn of a past chat, and the answer when nothing of a Space was read for it.
// Nobody asked for a turn that went on by itself.
type MemoryEventTurn struct {
	Asked      string    `json:"asked"`
	ByItself   bool      `json:"by_itself,omitempty"`
	Answered   string    `json:"answered,omitempty"`
	HappenedAt time.Time `json:"happened_at"`
}

type MemoryEventDetail struct {
	MemoryEvent
	Turns []MemoryEventTurn `json:"turns"`
	// Outside is set when the chat read the web, so what it says may not be the person's or the agent's own.
	Outside bool `json:"outside,omitempty"`
}

const memoryEventTurns = 6

// eventInSpacesSQL keeps a run that works in some Spaces from what was talked about while another Space was read. $2 are
// its Spaces, or NULL for all of them.
const eventInSpacesSQL = ` AND ($2::text[] IS NULL OR NOT EXISTS (SELECT 1 FROM owner_runs r JOIN owner_run_sources s ON s.root_run_id=r.root_run_id
	WHERE r.owner_user_id=$1 AND CASE e.kind WHEN 'job' THEN r.job_id=e.source_id ELSE r.session_id=e.source_id AND r.job_id='' END
		AND s.space_id<>'' AND NOT s.space_id=ANY($2)))`

// runSpaceIDs are the Spaces of the run behind a request. Nil is all of them, as it is for a person.
func runSpaceIDs(ctx context.Context) []string {
	if access := runAccessFrom(ctx); access != nil {
		return access.run.SpaceIDs
	}
	return nil
}

func (db *Database) MemoryEvent(ctx context.Context, userID, eventID string) (*MemoryEventDetail, error) {
	out := &MemoryEventDetail{Turns: []MemoryEventTurn{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		found, err := memoryEventsTx(ctx, tx, `AND e.id=$3`+eventInSpacesSQL, userID, textArray(runSpaceIDs(ctx)), eventID)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return ErrMemoryNotFound
		}
		out.MemoryEvent = found[0]
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var document, sources []byte
			var outside bool
			var turn MemoryEventTurn
			if err := rows.Scan(&document, &sources, &outside, &turn.HappenedAt); err != nil {
				return err
			}
			saved := readSavedTurn(document, sources, outside)
			turn.Asked, turn.Answered, turn.ByItself = clipText(saved.Asked, 600), clipText(saved.Answered, 1200), saved.ByItself
			out.Turns, out.Outside = append(out.Turns, turn), out.Outside || saved.Outside
			return nil
		}, `SELECT document,COALESCE(taint_sources,'[]'::jsonb),taint_outside,started_at FROM owner_agent_turns
			WHERE owner_user_id=$1 AND state<>'running' AND CASE $2 WHEN 'job' THEN job_id=$3 ELSE session_id=$3 AND job_id='' END
			ORDER BY started_at DESC LIMIT $4`, userID, out.Kind, out.SourceID, memoryEventTurns); err != nil {
			return err
		}
		slices.Reverse(out.Turns)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ForgetMemoryEvent takes a line out of the past, or puts it back.
func (db *Database) ForgetMemoryEvent(ctx context.Context, userID, eventID string, forget bool) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE memory_events SET forgotten_at=CASE WHEN $3 THEN now() END
			WHERE id=$1 AND owner_user_id=$2`, eventID, userID, forget)
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 {
			return errorOr(err, ErrMemoryNotFound)
		}
		return tellMemoryTx(ctx, tx, userID)
	})
}

func errorOr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

// forgetChatTx takes a deleted chat out of the past. What was learned in it stays, because it is the person's own.
func forgetChatTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_events WHERE owner_user_id=$1 AND kind='chat' AND source_id=$2`, userID, sessionID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM memory_uses WHERE owner_user_id=$1 AND session_id=$2`, userID, sessionID)
	return err
}
