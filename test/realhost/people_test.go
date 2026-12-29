package realhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// bot is one of the person's Bots, and the chat it was made in.
type bot struct {
	id, chat, name string
	card           map[string]any
	version        int64
	revision       int64
}

func (w *world) newBot(name string, change map[string]any) *bot {
	w.Helper()
	b := &bot{id: fresh("bot"), chat: fresh("chat"), name: name, card: map[string]any{
		"job": name, "provider": "claude", "allowed_spaces": []string{w.space}, "allowed_projects": []string{}, "sites": []any{},
		"open_web_enabled": false, "command_line_enabled": false, "allowed_network_hosts": []string{}, "approved_actions": []string{},
		"permission_mode": "ask", "daily_minutes_limit": 120, "daily_usd_limit_cents": 500,
	}}
	w.saveBot(b, change)
	return b
}

// saveBot saves the Bot's card, signed on the computer by its owner.
func (w *world) saveBot(b *bot, change map[string]any) {
	w.Helper()
	for name, value := range change {
		b.card[name] = value
	}
	raw, err := json.Marshal(b.card)
	if err != nil {
		w.Fatal(err)
	}
	b.version++
	payload, err := db.CanonicalBotCardPayload(b.id, raw, b.version)
	if err != nil {
		w.Fatal(err)
	}
	var saved struct {
		Revision int64 `json:"revision"`
	}
	w.ask(w.mac, http.MethodPut, "/me/bots", map[string]any{
		"id": b.id, "default_device_id": w.mac.id, "name": b.name, "thread_id": b.chat, "provider": "claude",
		"usual_space_id": w.space, "permission_mode": b.card["permission_mode"], "daily_minutes_limit": b.card["daily_minutes_limit"],
		"daily_usd_limit_cents": b.card["daily_usd_limit_cents"], "card_json": json.RawMessage(raw), "card_version": b.version,
		"card_signature": w.mac.sign(w.T, security.DomainBotCard, payload, b.version), "signed_by_device_id": w.mac.id,
		"expected_revision": b.revision, "requires_reconfirm": false,
	}, &saved)
	b.revision = saved.Revision
}

// tell sends a Bot a message from one of the person's devices, and answers the message's ID.
func (w *world) tell(from *device, b *bot, text string) string {
	w.Helper()
	return w.tellIn(from, b, b.chat, text, nil)
}

func (w *world) tellIn(from *device, b *bot, chat, text string, more map[string]any) string {
	w.Helper()
	args := map[string]any{"session": chat, "bot_id": b.id, "text": text}
	for name, value := range more {
		args[name] = value
	}
	id, status, answer := w.queue(from, "bot.message", args)
	if status >= 300 {
		w.Fatalf("a message to %s = %d %s", b.name, status, answer)
	}
	return id
}

// newChat opens another conversation with a Bot.
func (w *world) newChat(b *bot) string {
	w.Helper()
	id := fresh("bconv")
	w.ask(w.mac, http.MethodPost, "/me/bot-conversations", map[string]any{"id": id, "bot_id": b.id, "title": "More"}, nil)
	return id
}

func (w *world) queue(from *device, op string, args map[string]any) (string, int, []byte) {
	w.Helper()
	return w.queueAs(from, from.Key.HostProof, fresh("msg"), op, args)
}

func (w *world) queueAs(from *device, sign func(security.HostRequest) string, id, op string, args map[string]any) (string, int, []byte) {
	w.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		w.Fatal(err)
	}
	status, answer := w.send(from, http.MethodPost, "/me/queued-messages", map[string]any{
		"id": id, "target_device_id": w.mac.id, "op": op, "args": string(raw), "attachments": []string{},
		"proof": sign(security.HostRequest{RequestID: id, Target: w.mac.id, Op: op, Args: raw}),
	})
	return id, status, answer
}

// twoFactor turns on the second factor, which other devices need to reach this computer.
func (w *world) twoFactor() {
	w.Helper()
	if err := w.server.Database.StartSecondFactor(w.Context(), w.person.ID, []byte("sealed")); err != nil {
		w.Fatal(err)
	}
	if err := w.server.Database.UseSecondFactorStep(w.Context(), w.person.ID, 1, true, nil); err != nil {
		w.Fatal(err)
	}
}

// rows reads the database as the server's owner, and gives every row as text.
func (w *world) rows(query string, args ...any) [][]string {
	w.Helper()
	var out [][]string
	err := w.server.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		found, err := tx.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = found.Close() }()
		columns, err := found.Columns()
		if err != nil {
			return err
		}
		for found.Next() {
			values, into := make([]sql.NullString, len(columns)), make([]any, len(columns))
			for n := range values {
				into[n] = &values[n]
			}
			if err := found.Scan(into...); err != nil {
				return err
			}
			row := make([]string, len(columns))
			for n, value := range values {
				row[n] = value.String
			}
			out = append(out, row)
		}
		return found.Err()
	})
	if err != nil {
		w.Fatalf("%s: %v", query, err)
	}
	return out
}

func (w *world) one(query string, args ...any) string {
	w.Helper()
	rows := w.rows(query, args...)
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows[0], "|")
}

func (w *world) count(query string, args ...any) int {
	w.Helper()
	var n int
	if _, err := fmt.Sscan(w.one(query, args...), &n); err != nil {
		w.Fatalf("%s: %v", query, err)
	}
	return n
}

// jobState is how a Bot's job for one message stands on the server.
func (w *world) jobState(message string) string {
	return w.one(`SELECT state FROM owner_bot_jobs WHERE owner_user_id=$1 AND id=$2`, w.person.ID, "queued_"+message)
}

// seed makes something as the person themself.
func (w *world) seed(path string, body map[string]any) string {
	w.Helper()
	var made map[string]any
	w.ask(w.mac, http.MethodPost, path, body, &made)
	if id, _ := made["id"].(string); id != "" {
		return id
	}
	// Some answers name the thing, such as {"event":{"id":…}}.
	for _, value := range made {
		if thing, ok := value.(map[string]any); ok {
			if id, _ := thing["id"].(string); id != "" {
				return id
			}
		}
	}
	w.Fatalf("%s answered no id: %v", path, made)
	return ""
}
