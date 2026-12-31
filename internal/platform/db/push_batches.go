package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"

	"github.com/misty-org/misty-server/internal/accounts"
)

// A chat has one notice, and so do all of the owner's agents together, and their tasks (push_tasks.go). What a notice says is worked out as it
// is sent, so whatever arrives while it waits joins it, and whatever was read or answered by then leaves it.
const (
	PushCodeChat   = "chat"
	PushCodeAgents = "agents"

	aimedWait    = 5 * time.Second
	channelWait  = time.Minute
	channelRest  = 15 * time.Minute
	needsYouWait = 10 * time.Second
	finishedWait = 2 * time.Minute

	// A notice that comes this soon after the last one changes it without a sound.
	quietAfterAlert = 2 * time.Minute

	pushDigestAge = 24 * time.Hour

	MaxPushDigestMessages = 100
)

type ChatPush struct {
	SpaceID, ConversationID, SenderID, ThreadRootID, ReplyToSenderID string
	Silent                                                           bool
	Content                                                          []MessageSpan
}

func pushParts(message PushMessage) (body []byte, err error) {
	if body, err = message.MarshalJSON(); err != nil {
		return nil, err
	}
	if len(message.PushKinds()) == 0 || message.PushExpiry() <= 0 || message.PushCollapse() == "" || len(body) > 4096 {
		return nil, ErrPushTargetInvalid
	}
	return body, nil
}

// joinWaitingPush puts the rows of "due" (id, at) in the outbox, or brings forward the notice that already waits there.
// $1 is the collapse key, $2 the code, $3 the body and $4 how long it is worth sending, in seconds.
const joinWaitingPush = `, waiting AS (
		SELECT o.id,o.target_id,o.attempts,due.at FROM push_outbox o JOIN due ON due.id=o.target_id
		WHERE o.collapse=$1 AND o.lease_until IS NULL FOR UPDATE OF o
	), joined AS (
		UPDATE push_outbox o SET expires_at=now()+make_interval(secs => $4),
			send_after=CASE WHEN waiting.attempts=0 THEN LEAST(o.send_after,waiting.at) ELSE o.send_after END
		FROM waiting WHERE o.id=waiting.id
	)
	INSERT INTO push_outbox(target_id,code,collapse,body,send_after,expires_at)
	SELECT id,$2,$1,$3::jsonb,at,now()+make_interval(secs => $4) FROM due
	WHERE id NOT IN (SELECT target_id FROM waiting)`

// QueueChatPush tells the phones of everyone a new message concerns. Direct messages, groups, mentions and replies in a
// thread someone follows go soon. The rest of a channel goes only to people who asked for all of it, and rests in between.
func (db *Database) QueueChatPush(ctx context.Context, chat ChatPush, message PushMessage) error {
	if chat.Silent {
		return nil
	}
	body, err := pushParts(message)
	if err != nil {
		return err
	}
	users, roles := []string{}, []string{}
	hasBroadcast := false
	for _, span := range chat.Content {
		if span.UserID != "" {
			users = append(users, span.UserID)
		}
		if span.RoleID != "" {
			roles = append(roles, span.RoleID)
		}
		if span.Type == "mention" && span.UserID == "" && span.RoleID == "" && isBroadcastMentionLabel(span.Label) {
			hasBroadcast = true
		}
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var categoryID string
		if chat.ConversationID != "" {
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(category_id,'') FROM space_conversations WHERE id=$1`, chat.ConversationID).Scan(&categoryID)
		}
		channelKey := "channel:" + chat.SpaceID + "/" + chat.ConversationID
		if chat.ConversationID == "" {
			channelKey = "channel:" + chat.SpaceID + "/everyone"
		}
		spaceKey := "space:" + chat.SpaceID
		categoryKey := ""
		if categoryID != "" {
			categoryKey = "category:" + chat.SpaceID + "/" + categoryID
		}
		// Find users suppressed by account-level quiet hours right now.
		quietUsers := []string{}
		if qRows, qErr := tx.QueryContext(ctx, `SELECT user_id,quiet_hours_start,quiet_hours_end,quiet_hours_tz
			FROM user_notification_prefs WHERE quiet_hours_enabled`); qErr == nil {
			now := time.Now().UTC()
			for qRows.Next() {
				var uid, qs, qe, qtz string
				if qRows.Scan(&uid, &qs, &qe, &qtz) == nil && isQuietHoursNow(true, qs, qe, qtz, now) {
					quietUsers = append(quietUsers, uid)
				}
			}
			qRows.Close()
		}
		_, err := tx.ExecContext(ctx, `WITH targets AS (
				SELECT t.id,
					COALESCE(
						NULLIF(up.overrides_json->$17->>'level',''),
						CASE WHEN $18<>'' THEN NULLIF(up.overrides_json->$18->>'level','') END,
						NULLIF(up.overrides_json->$19->>'level',''),
						NULLIF(up.default_level,''),
						f.spaces,
						'mentions'
					) AS spaces,
					shown.alerted_at,
					COALESCE((SELECT audience<>'space' FROM space_conversations WHERE id=$7),false)
						OR $21
						OR t.user_id=ANY($10)
						OR ($16<>'' AND t.user_id=$16)
						OR EXISTS (SELECT 1 FROM space_member_roles r WHERE r.space_id=$6 AND r.user_id=t.user_id AND r.role_id::text=ANY($11))
						OR ($9<>'' AND EXISTS (SELECT 1 FROM read_positions r WHERE r.place_id=$9 AND r.user_id=t.user_id)) AS aimed
				FROM session_push_targets t
				JOIN sessions s ON s.token_hash=t.session_hash AND s.user_id=t.user_id
				JOIN space_members m ON m.space_id=$6 AND m.user_id=t.user_id
				LEFT JOIN notification_settings f ON f.session_hash=t.session_hash
				LEFT JOIN user_notification_prefs up ON up.user_id=t.user_id
				LEFT JOIN push_shown shown ON shown.target_id=t.id AND shown.collapse=$1
				WHERE t.user_id<>$8 AND t.kind=ANY($5)
					AND NOT (t.user_id=ANY($20))
					AND ($7='' OR EXISTS (SELECT 1 FROM space_conversation_members cm WHERE cm.conversation_id=$7 AND cm.user_id=t.user_id))
					AND ($9='' OR NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=$9 AND st.is_private)
						OR EXISTS (SELECT 1 FROM space_thread_members tm WHERE tm.root_message_id=$9 AND tm.user_id=t.user_id))
					AND ($9='' OR NOT EXISTS (SELECT 1 FROM space_thread_members tm WHERE tm.root_message_id=$9 AND tm.user_id=t.user_id AND tm.muted))
					AND s.expires_at>now() AND s.last_used_at>now()-make_interval(secs => $12)
					AND NOT (
						COALESCE((up.overrides_json->$17->>'muted_forever')::boolean,false)
						OR (up.overrides_json->$17->>'muted_until' IS NOT NULL AND (up.overrides_json->$17->>'muted_until')::timestamptz > now())
						OR ($18<>'' AND (COALESCE((up.overrides_json->$18->>'muted_forever')::boolean,false)
							OR (up.overrides_json->$18->>'muted_until' IS NOT NULL AND (up.overrides_json->$18->>'muted_until')::timestamptz > now())))
						OR COALESCE((up.overrides_json->$19->>'muted_forever')::boolean,false)
						OR (up.overrides_json->$19->>'muted_until' IS NOT NULL AND (up.overrides_json->$19->>'muted_until')::timestamptz > now())
					)
					AND NOT ($6=ANY(COALESCE(f.muted,'{}')) OR ($6||'/'||COALESCE(NULLIF($7,''),'everyone'))=ANY(COALESCE(f.muted,'{}')))
			), due AS (
				SELECT id,CASE WHEN aimed THEN now()+make_interval(secs => $13)
					ELSE GREATEST(now()+make_interval(secs => $14),alerted_at+make_interval(secs => $15)) END AS at
				FROM targets WHERE spaces<>'off' AND (aimed OR (spaces='all' AND $9=''))
			)`+joinWaitingPush,
			message.PushCollapse(), message.PushCode(), string(body), message.PushExpiry().Seconds(), pq.Array(message.PushKinds()),
			chat.SpaceID, chat.ConversationID, chat.SenderID, chat.ThreadRootID, pq.Array(users), pq.Array(roles),
			accounts.SessionIdleTTL.Seconds(), aimedWait.Seconds(), channelWait.Seconds(), channelRest.Seconds(), chat.ReplyToSenderID,
			channelKey, categoryKey, spaceKey, pq.Array(quietUsers), hasBroadcast)
		return err
	})
}

// ClearChatPush takes a chat's notice off the owner's other phones once they have read it. exceptSessionHash is the
// phone it was read on, which clears its own.
func (db *Database) ClearChatPush(ctx context.Context, userID, exceptSessionHash, chatCollapse string, message PushMessage) error {
	body, err := pushParts(message)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH gone AS (
				DELETE FROM push_shown p USING session_push_targets t
				WHERE t.id=p.target_id AND t.user_id=$6 AND p.collapse=$8 RETURNING t.id,t.session_hash,t.kind
			), due AS (
				SELECT id,now() AS at FROM gone WHERE session_hash<>$7 AND kind=ANY($5)
			)`+joinWaitingPush,
			message.PushCollapse(), message.PushCode(), string(body), message.PushExpiry().Seconds(), pq.Array(message.PushKinds()),
			userID, exceptSessionHash, chatCollapse)
		return err
	})
}

// SeePush records that the owner opened Misty on this phone, so what happened to their agents and tasks until now is not
// news there.
func (db *Database) SeePush(ctx context.Context, userID, sessionHash string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockPhoneSessionTx(ctx, tx, userID, sessionHash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_shown p USING session_push_targets t
			WHERE t.id=p.target_id AND t.session_hash=$1 AND p.collapse=ANY($2)`, sessionHash, pq.Array([]string{PushCodeAgents, PushCodeTasks})); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE session_push_targets SET agents_seen_at=now(),tasks_seen_at=now() WHERE session_hash=$1`, sessionHash)
		return err
	})
}

// ChatPushDigest is what a chat's notice says now. Messages is 0 when nothing is left to tell.
type ChatPushDigest struct {
	Space, Chat, Audience string
	Messages, Mentions    int
	From                  []string
	Quiet                 bool
}

func (db *Database) ChatPushDigest(ctx context.Context, targetID, collapse, spaceID, conversationID string) (ChatPushDigest, error) {
	out := ChatPushDigest{From: []string{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var userID, spaces string
		err := tx.QueryRowContext(ctx, `SELECT t.user_id,COALESCE(f.spaces,'mentions'),
				EXISTS (SELECT 1 FROM push_shown p WHERE p.target_id=t.id AND p.collapse=$2 AND p.alerted_at>now()-make_interval(secs => $5)),
				sp.name,COALESCE(c.title,NULLIF(sp.general_channel_name,''),'general'),COALESCE(c.audience,'space')
			FROM session_push_targets t JOIN spaces sp ON sp.id=$3
			LEFT JOIN notification_settings f ON f.session_hash=t.session_hash
			LEFT JOIN space_conversations c ON c.id=NULLIF($4,'') AND c.space_id=sp.id
			WHERE t.id=$1 AND ($4='' OR c.id IS NOT NULL)`,
			targetID, collapse, spaceID, conversationID, quietAfterAlert.Seconds()).
			Scan(&userID, &spaces, &out.Quiet, &out.Space, &out.Chat, &out.Audience)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH unread AS (
				SELECT m.seq,m.sender_user_id,m.thread_root_id,
					(EXISTS (SELECT 1 FROM jsonb_array_elements(m.content) span WHERE span->>'user_id'=$1
						OR EXISTS (SELECT 1 FROM space_member_roles r WHERE r.space_id=$2 AND r.user_id=$1 AND r.role_id::text=span->>'role_id'))
						OR (m.reply_notify AND EXISTS (SELECT 1 FROM space_messages orig WHERE orig.id=m.reply_to_message_id AND orig.sender_user_id=$1))) AS mention,
					followed.user_id IS NOT NULL AS followed
				FROM space_messages m
				JOIN space_members me ON me.space_id=m.space_id AND me.user_id=$1
				LEFT JOIN read_positions reads ON reads.place_id=m.conversation_id AND reads.user_id=$1
				LEFT JOIN read_positions followed ON followed.place_id=m.thread_root_id AND followed.user_id=$1
				WHERE m.space_id=$2 AND COALESCE(m.conversation_id,'')=$3 AND m.sender_user_id<>$1 AND NOT m.silent
					AND m.created_at>GREATEST(me.joined_at,now()-make_interval(secs => $5))
					AND m.seq>CASE WHEN m.thread_root_id IS NOT NULL THEN COALESCE(followed.read_message_seq,0)
						WHEN $3='' THEN me.read_message_seq ELSE COALESCE(reads.read_message_seq,0) END
			)
			SELECT COALESCE(u.username,''),unread.mention FROM unread LEFT JOIN users u ON u.id=unread.sender_user_id
			WHERE unread.mention OR CASE WHEN unread.thread_root_id IS NOT NULL THEN unread.followed ELSE $4 END
			ORDER BY unread.seq DESC LIMIT $6`,
			userID, spaceID, conversationID, out.Audience != "space" || spaces == "all", pushDigestAge.Seconds(), MaxPushDigestMessages)
		if err != nil {
			return err
		}
		defer rows.Close()
		seen := map[string]bool{}
		for rows.Next() {
			var name string
			var mention bool
			if err := rows.Scan(&name, &mention); err != nil {
				return err
			}
			out.Messages++
			if mention {
				out.Mentions++
			}
			if name != "" && !seen[name] {
				seen[name] = true
				out.From = append(out.From, name)
			}
		}
		return rows.Err()
	})
	return out, err
}

// AgentsPushDigest counts the conversations that wait for the owner and the ones that finished since they last looked.
type AgentsPushDigest struct {
	NeedsYou, Finished int
	// Conversation is set when the notice is about one conversation only.
	Conversation string
	// Turn, Request and Ask are set when the notice can be answered on the phone itself.
	Turn, Request, Ask string
	Quiet              bool
}

func (db *Database) AgentsPushDigest(ctx context.Context, targetID string) (AgentsPushDigest, error) {
	var out AgentsPushDigest
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var news bool
		var drafts int
		var one sql.NullString
		err := tx.QueryRowContext(ctx, `WITH target AS (
				SELECT t.user_id,t.agents_seen_at AS seen,COALESCE(f.agents,'all') AS agents,
					(SELECT alerted_at FROM push_shown p WHERE p.target_id=t.id AND p.collapse=$2) AS alerted
				FROM session_push_targets t LEFT JOIN notification_settings f ON f.session_hash=t.session_hash WHERE t.id=$1
			), latest AS (
				SELECT DISTINCT ON (turn.session_id) turn.session_id,turn.state,turn.state_at
				FROM owner_agent_turns turn JOIN target ON target.user_id=turn.owner_user_id
				WHERE turn.session_id IN (SELECT recent.session_id FROM owner_agent_turns recent
					WHERE recent.owner_user_id=target.user_id AND recent.state_at>now()-make_interval(secs => $3))
				ORDER BY turn.session_id,turn.started_at DESC,turn.id DESC
			), told AS (
				SELECT latest.session_id,latest.state='needs_you' AS needs,latest.state_at AS at FROM latest,target
				WHERE latest.state='needs_you' AND target.agents<>'off'
					OR latest.state='failed' AND target.agents<>'off' AND latest.state_at>target.seen
					OR latest.state='completed' AND target.agents='all' AND latest.state_at>target.seen
			), drafts AS (
				SELECT m.updated_at AS at FROM owner_bot_mentions m,target
				WHERE m.owner_user_id=target.user_id AND m.status='draft_ready' AND target.agents<>'off'
					AND m.updated_at>now()-make_interval(secs => $3)
			)
			SELECT (SELECT count(*) FROM told WHERE needs),(SELECT count(*) FROM told WHERE NOT needs),(SELECT min(session_id) FROM told),
				(SELECT count(*) FROM drafts),
				EXISTS (SELECT 1 FROM (SELECT at FROM told UNION ALL SELECT at FROM drafts) item
					WHERE item.at>GREATEST(target.seen,COALESCE(target.alerted,target.seen))),
				COALESCE(target.alerted>now()-make_interval(secs => $4),false)
			FROM target`, targetID, PushCodeAgents, pushDigestAge.Seconds(), quietAfterAlert.Seconds()).
			Scan(&out.NeedsYou, &out.Finished, &one, &drafts, &news, &out.Quiet)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !news {
			out = AgentsPushDigest{}
			return nil
		}
		if drafts == 0 && out.NeedsYou+out.Finished == 1 {
			out.Conversation = one.String
			if out.Turn, out.Request, out.Ask, err = openAskTx(ctx, tx, targetID, one.String); err != nil {
				return err
			}
		}
		out.NeedsYou += drafts
		return nil
	})
	return out, err
}

// PushShown records a notice that reached a phone's lock screen.
func (db *Database) PushShown(ctx context.Context, targetID, collapse string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO push_shown(target_id,collapse) SELECT id,$2 FROM session_push_targets WHERE id=$1
			ON CONFLICT(target_id,collapse) DO UPDATE SET alerted_at=now()`, targetID, collapse)
		return err
	})
}

// PushBadge counts the notices on a phone, and the one about to join them.
func (db *Database) PushBadge(ctx context.Context, targetID, joining string) (int, error) {
	count := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE collapse<>$2) FROM push_shown WHERE target_id=$1`, targetID, joining).Scan(&count)
	})
	if err == nil && joining != "" {
		count++
	}
	return count, err
}
