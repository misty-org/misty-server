package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"
)

func matchesAutoModKeyword(text string, keywords []string) (string, bool) {
	lower := strings.ToLower(text)
	if lower == "" {
		return "", false
	}
	for _, kw := range keywords {
		pat := strings.ToLower(strings.TrimSpace(kw))
		if pat == "" {
			continue
		}
		if strings.HasPrefix(pat, "*") || strings.HasSuffix(pat, "*") {
			trimmed := strings.Trim(pat, "*")
			if trimmed != "" && strings.Contains(lower, trimmed) {
				return kw, true
			}
			continue
		}
		if containsWordBoundary(lower, pat) {
			return kw, true
		}
	}
	return "", false
}

func containsWordBoundary(text, term string) bool {
	start := 0
	for {
		idx := strings.Index(text[start:], term)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(term)
		leftOK := pos == 0 || !isWordRune(runeBefore(text, pos))
		rightOK := end == len(text) || !isWordRune(runeAt(text, end))
		if leftOK && rightOK {
			return true
		}
		start = pos + len(term)
		if start >= len(text) {
			return false
		}
	}
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func runeBefore(s string, byteIdx int) rune {
	for i := byteIdx - 1; i >= 0; i-- {
		if (s[i] & 0xC0) != 0x80 {
			for _, r := range s[i:byteIdx] {
				return r
			}
		}
	}
	return 0
}

func runeAt(s string, byteIdx int) rune {
	for _, r := range s[byteIdx:] {
		return r
	}
	return 0
}

type autoModHit struct {
	rule   SpaceAutoModRule
	detail string
}

func evaluateAutoModMessageTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID, userID string, content []MessageSpan) ([]autoModHit, error) {
	if conversationID != "" {
		var audience string
		if err := tx.QueryRowContext(ctx, `SELECT audience FROM space_conversations WHERE id=$1`, conversationID).Scan(&audience); err == nil && audience != ChannelAudienceSpace {
			return nil, nil
		}
	}
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return nil, nil
	}
	if access.owner || access.base.Has(PermissionAdministrator) {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,space_id,name,enabled,trigger_kind,keywords,
		mention_limit,spam_count,spam_window_seconds,check_profiles,
		action_block,action_alert_conversation_id,action_timeout_seconds,created_at,updated_at
		FROM space_automod_rules WHERE space_id=$1 AND enabled=true ORDER BY created_at ASC`, spaceID)
	if err != nil {
		return nil, err
	}
	rules := []SpaceAutoModRule{}
	for rows.Next() {
		r, err := scanAutoModRule(rows.Scan)
		if err != nil {
			rows.Close()
			return nil, err
		}
		rules = append(rules, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(rules) == 0 {
		return nil, nil
	}
	var sb strings.Builder
	mentionCount := 0
	for _, span := range content {
		if span.Type == "mention" {
			mentionCount++
			sb.WriteString(span.Label)
			sb.WriteByte(' ')
		} else {
			sb.WriteString(span.Text)
			sb.WriteByte(' ')
		}
	}
	plain := strings.TrimSpace(sb.String())
	hits := []autoModHit{}
	for _, rule := range rules {
		switch rule.TriggerKind {
		case "blocked_words":
			if kw, matched := matchesAutoModKeyword(plain, rule.Keywords); matched {
				hits = append(hits, autoModHit{rule: rule, detail: fmt.Sprintf("matched blocked word %q", kw)})
			}
		case "mention_limit":
			if mentionCount > rule.MentionLimit {
				hits = append(hits, autoModHit{rule: rule, detail: fmt.Sprintf("%d mentions (limit %d)", mentionCount, rule.MentionLimit)})
			}
		case "spam_burst":
			var recent int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_messages
				WHERE space_id=$1 AND sender_user_id=$2 AND created_at>=NOW()-make_interval(secs => $3)`,
				spaceID, userID, rule.SpamWindowSeconds).Scan(&recent); err == nil && recent >= rule.SpamCount {
				hits = append(hits, autoModHit{rule: rule, detail: fmt.Sprintf("%d messages in %ds", recent+1, rule.SpamWindowSeconds)})
			}
		}
	}
	return hits, nil
}

func applyAutoModConsequencesTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID, userID string, hits []autoModHit) error {
	if len(hits) == 0 {
		return nil
	}
	var senderName string
	_ = tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id=$1`, userID).Scan(&senderName)
	maxTimeout := 0
	for _, hit := range hits {
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "automod.triggered", hit.rule.ID, map[string]any{
			"rule_id":         hit.rule.ID,
			"rule_name":       hit.rule.Name,
			"trigger_kind":    hit.rule.TriggerKind,
			"conversation_id": conversationID,
			"user_id":         userID,
			"detail":          hit.detail,
		})
		if hit.rule.ActionAlertConversationID != "" {
			actionWord := "flagged"
			if hit.rule.ActionBlock {
				actionWord = "blocked"
			}
			msg := fmt.Sprintf("Rule %q %s a message from %s (%s)", hit.rule.Name, actionWord, senderName, hit.detail)
			_, _ = insertSystemMessageTx(ctx, tx, spaceID, hit.rule.ActionAlertConversationID, userID, "automod_alert", msg)
		}
		if hit.rule.ActionTimeoutSeconds > maxTimeout {
			maxTimeout = hit.rule.ActionTimeoutSeconds
		}
	}
	if maxTimeout > 0 {
		until := time.Now().UTC().Add(time.Duration(maxTimeout) * time.Second)
		if _, err := tx.ExecContext(ctx, `UPDATE space_members SET timed_out_until=GREATEST(COALESCE(timed_out_until,NOW()),$3)
			WHERE space_id=$1 AND user_id=$2 AND role<>'owner'`, spaceID, userID, until); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}
	}
	return nil
}

func (db *Database) recordBlockedAutoModHits(ctx context.Context, spaceID, conversationID, userID string, hits []autoModHit) {
	_ = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return applyAutoModConsequencesTx(ctx, tx, spaceID, conversationID, userID, hits)
	})
}

func checkAutoModProfileNameTx(ctx context.Context, tx *sql.Tx, spaceID, userID, candidate string) error {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return nil
	}
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return nil
	}
	if access.owner || access.base.Has(PermissionAdministrator) {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT keywords FROM space_automod_rules
		WHERE space_id=$1 AND enabled=true AND trigger_kind='blocked_words' AND check_profiles=true`, spaceID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var keywords pq.StringArray
		if err := rows.Scan(&keywords); err != nil {
			return err
		}
		if _, matched := matchesAutoModKeyword(candidate, []string(keywords)); matched {
			return ErrAutoModBlocked
		}
	}
	return rows.Err()
}
