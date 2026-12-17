package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type GuestBrowserMessage struct {
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
	Truncated bool      `json:"truncated,omitempty"`
}

// Only visible text crosses this boundary. Never send tool payloads, hidden
// reasoning, draft attachments, device identifiers or an application session.
func guestText(m *AgentThreadMessage) (GuestBrowserMessage, bool) {
	var body struct {
		Text    string `json:"text"`
		Done    bool   `json:"done"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		GuestName string `json:"guest_name"`
		Client    string `json:"via_mcp_client"`
	}
	if json.Unmarshal(m.Body, &body) != nil {
		return GuestBrowserMessage{}, false
	}
	out := GuestBrowserMessage{Text: body.Text, CreatedAt: m.CreatedAt}
	switch m.Kind {
	case "person":
		out.Author = "Member"
	case "comment":
		out.Author = "Member comment"
		if body.GuestName != "" {
			out.Author = "Guest (" + body.GuestName + ")"
		} else if body.Client != "" {
			out.Author = "Connected agent"
		}
	case "agent":
		if !body.Done {
			return GuestBrowserMessage{}, false
		}
		out.Author = "Agent"
		out.Text = body.Message.Content
	default:
		return GuestBrowserMessage{}, false
	}
	if m.Kind != "comment" {
		out.Text = visibleGuestContent(out.Text)
	}
	if len(out.Text) > 64<<10 {
		end := 64 << 10
		for end > 0 && !utf8.RuneStart(out.Text[end]) {
			end--
		}
		out.Text = out.Text[:end]
		out.Truncated = true
	}
	return out, strings.TrimSpace(out.Text) != ""
}

// Keep in sync with visibleConversationContent and splitLedger. Be
// conservative about incomplete envelopes and malformed ledger entries.
func visibleGuestContent(text string) string {
	text = strings.ReplaceAll(strings.TrimSpace(text), "\r\n", "\n")
	text = strings.TrimPrefix(text, "User request:\n")
	for _, marker := range []string{
		"Trusted context envelope.",
		"Selection anchor (trusted envelope, not content):",
		"User-selected content (data to transform",
		"Authorized context. Content inside source tags",
		"<selection>", "<!--misty-ledger:",
	} {
		text, _, _ = strings.Cut(text, marker)
	}
	return strings.TrimSpace(text)
}

// Match threadPositions in the desktop. Rewound and superseded turns and
// their prompts must not reappear through an older page of a shared link.
func hiddenGuestMessages(ctx context.Context, tx *sql.Tx, thread string) (map[string]bool, error) {
	var moved bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_messages WHERE thread_id=$1 AND kind='move')`, thread).Scan(&moved); err != nil || !moved {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,client_nonce,COALESCE(reply_to,''),COALESCE(move_to,'')
  FROM space_agent_messages WHERE thread_id=$1 AND kind IN ('agent','move') ORDER BY seq`, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type turn struct{ id, nonce, parent string }
	hidden := map[string]bool{}
	var branch []turn
	current := 0
	drop := func() {
		for _, item := range branch[current:] {
			hidden[item.id] = true
			hidden[item.parent] = true
		}
	}
	for rows.Next() {
		var entry turn
		var kind, target string
		if err := rows.Scan(&entry.id, &kind, &entry.nonce, &entry.parent, &target); err != nil {
			return nil, err
		}
		if kind == "move" {
			current = slices.IndexFunc(branch, func(item turn) bool { return item.nonce == target }) + 1
			continue
		}
		drop()
		branch = append(branch[:current], entry)
		current = len(branch)
	}
	drop()
	return hidden, rows.Err()
}

func (d *Database) browserMessagesTx(ctx context.Context, tx *sql.Tx, thread string, before int64, out *GuestBrowserView) error {
	hidden, err := hiddenGuestMessages(ctx, tx, thread)
	if err != nil {
		return err
	}
	const pageSize = 40
	rows, err := tx.QueryContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages WHERE thread_id=$1
  AND ($2::bigint=0 OR seq<$2) AND kind IN ('agent','person','comment') ORDER BY seq DESC LIMIT $3`, thread, before, pageSize+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	var cursor int64
	for rows.Next() {
		if count == pageSize {
			out.Before = cursor
			break
		}
		m, err := d.scanAgentMessage(rows)
		if err != nil {
			return err
		}
		cursor = m.Seq
		count++
		if hidden[m.ID] {
			continue
		}
		if item, ok := guestText(m); ok {
			out.Messages = append(out.Messages, item)
		}
	}
	slices.Reverse(out.Messages)
	return rows.Err()
}
