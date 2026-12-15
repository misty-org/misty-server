package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/misty-org/misty-server/internal/platform/config"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Only human messages may have previews. Tools, approvals and agent results
// carry routing metadata and must be opened using their authorized APIs.
type ActivityItem struct {
	AgentPortrait string    `json:"agent_portrait,omitempty"`
	ActorID       string    `json:"actor_id,omitempty"`
	AvatarVersion int64     `json:"avatar_version,omitempty"`
	AgentName     string    `json:"agent_name,omitempty"`
	Preview       string    `json:"preview,omitempty"`
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	SpaceID       string    `json:"space_id"`
	SpaceName     string    `json:"space_name"`
	ChannelID     string    `json:"conversation_id"`
	ChannelName   string    `json:"channel_name,omitempty"`
	ThreadID      string    `json:"thread_id,omitempty"`
	ThreadTitle   string    `json:"thread_title,omitempty"`
	MessageID     string    `json:"message_id,omitempty"`
	Seq           int64     `json:"seq,omitempty"`
	InvitationID  string    `json:"invitation_id,omitempty"`
	Actor         string    `json:"actor,omitempty"`
	At            time.Time `json:"at"`
	Unread        bool      `json:"unread"`
	NeedsYou      bool      `json:"needs_you"`
	Outcome       string    `json:"outcome,omitempty"`
}

func shortMessagePreview(text string) string {
	compact := strings.Join(strings.Fields(text), " ")
	if r := []rune(compact); len(r) > 120 {
		return string(r[:119]) + "…"
	}
	return compact
}

type ActivityPage struct {
	Items []ActivityItem `json:"items"`
	Next  string         `json:"next,omitempty"`
	// Thread badges come separately from the live index, including working state.
	UnreadMessages map[string]map[string]int `json:"unread_messages"`
	Invitations    int                       `json:"invitations"`
}

// Compute access before counting or paging. A mention that also replies to the
// reader appears once. A live turn has its own durable message and cannot be
// treated as a completed result just because a later comment was posted.
const activitySQL = `WITH readable AS MATERIALIZED (
 SELECT c.id,c.title,c.space_id,s.name, GREATEST(sm.joined_at,cm.joined_at) AS joined
 FROM space_members sm JOIN spaces s ON s.id=sm.space_id
 JOIN space_conversations c ON c.space_id=s.id
 LEFT JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=sm.user_id
 WHERE sm.user_id=$1 AND cm.hidden_at IS NULL AND misty_can_read_space_conversation(c.id,$1)
 UNION ALL
 SELECT '',s.general_channel_name,sm.space_id,s.name,sm.joined_at
 FROM space_members sm JOIN spaces s ON s.id=sm.space_id AND s.lifecycle_state='active'
 WHERE sm.user_id=$1 AND (` + readsGeneralSQL + `)
), blocked AS (
 SELECT blocked_id AS id FROM user_blocks WHERE blocker_id=$1
 UNION SELECT blocker_id FROM user_blocks WHERE blocked_id=$1
), agent_places AS (
 SELECT * FROM readable
 UNION ALL
 SELECT a.id,a.name,a.domain_id,'Personal',a.created_at FROM personal_agent_identities a
 JOIN security_domains d ON d.id=a.domain_id AND d.owner_user_id=$1 AND d.kind='personal' AND d.lifecycle_state='active'
 WHERE a.owner_id=$1 AND $9::boolean
), global_visible AS (
 SELECT c.id,gm.read_seq,COALESCE(NULLIF(c.title,''),CASE WHEN c.pair_key IS NOT NULL THEN
     (SELECT u.username FROM global_chat_members m JOIN users u ON u.id=m.user_id AND u.lifecycle_state='active'
       WHERE m.chat_id=c.id AND m.user_id<>$1) END,'Group') AS name
 FROM global_chat_members gm JOIN global_chats c ON c.id=gm.chat_id
 WHERE gm.user_id=$1 AND $8::boolean
 AND NOT EXISTS(SELECT FROM global_chat_members m JOIN blocked b ON b.id=m.user_id WHERE m.chat_id=c.id)
 AND (c.pair_key IS NULL OR EXISTS(SELECT FROM global_chat_members m JOIN users u ON u.id=m.user_id AND u.lifecycle_state='active'
       WHERE m.chat_id=c.id AND m.user_id<>$1))
), messages AS (
 SELECT m.*, c.name, c.title, m.content @> jsonb_build_array(jsonb_build_object('type','mention','user_id',$1::text)) AS mentioned,
        CASE WHEN m.thread_root_id IS NOT NULL THEN tr.read_message_seq WHEN c.id='' THEN general.read_message_seq ELSE cr.read_message_seq END AS read_seq,
        tr.user_id IS NOT NULL OR parent.sender_user_id=$1 AS replied
 FROM readable c JOIN space_messages m ON COALESCE(m.conversation_id,'')=c.id AND m.space_id=c.space_id
 LEFT JOIN space_members general ON c.id='' AND general.space_id=c.space_id AND general.user_id=$1
 LEFT JOIN space_messages parent ON parent.id=COALESCE(m.reply_to_message_id,m.thread_root_id) AND parent.space_id=c.space_id AND COALESCE(parent.conversation_id,'')=c.id
 LEFT JOIN space_thread_reads tr ON tr.thread_root_id=m.thread_root_id AND tr.user_id=$1
 LEFT JOIN space_conversation_reads cr ON cr.conversation_id=c.id AND cr.user_id=$1
 WHERE m.sender_user_id<>$1 AND m.created_at>=c.joined
 AND (m.expires_at IS NULL OR m.expires_at>now())
 AND NOT EXISTS(SELECT 1 FROM blocked WHERE id=m.sender_user_id)
), entries AS (
 SELECT 'message:'||m.id AS id, CASE WHEN mentioned THEN 'mention' ELSE 'reply' END AS kind,
        m.space_id,m.name,COALESCE(m.conversation_id,'') AS conversation_id,m.title,COALESCE(m.thread_root_id,'') AS thread_id,
        '' AS thread_title,m.id AS message_id,'' AS invitation_id,m.sender_user_id AS actor_id,m.created_at AS at,
        m.seq>COALESCE(m.read_seq,0) AS unread,false AS needs_you,'' AS outcome,m.seq AS seq
 FROM messages m WHERE mentioned OR replied
 UNION ALL
 SELECT 'invite:'||i.id,'invitation',s.id,s.name,'','','','','',i.id,i.invited_by_user_id,i.created_at,true,true,'',0
 FROM space_invitations i JOIN spaces s ON s.id=i.space_id AND s.lifecycle_state='active'
 JOIN users u ON u.id=$1
 WHERE (i.invited_user_id=$1 OR (i.invited_user_id IS NULL AND lower(i.invited_email)=lower(u.email)
       AND (NOT $6::boolean OR u.email_verified_at IS NOT NULL)))
 AND i.revoked_at IS NULL AND i.consumed_at IS NULL AND i.expires_at>now()
 AND NOT EXISTS(SELECT 1 FROM blocked WHERE id=i.invited_by_user_id)
 UNION ALL
 SELECT 'waiting:'||r.id, CASE WHEN r.request_kind='input_request' THEN 'input' ELSE 'approval' END,
        c.space_id,c.name,c.id,c.title,t.id,COALESCE(t.title,''),l.turn_id,'',r.actor_id,r.created_at,false,true,'',a.seq
 FROM agent_places c JOIN space_agent_threads t ON t.channel_id=c.id
 JOIN space_agent_leases l ON l.thread_id=t.id
 JOIN space_agent_messages a ON a.id=l.turn_id AND a.thread_id=t.id
 JOIN space_agent_requests r ON r.turn_id=l.turn_id AND r.message_id=l.message_id AND r.connection_id=l.connection_id
 WHERE r.actor_id=$1 AND r.state='pending' AND r.expires_at>clock_timestamp() AND l.user_id=$1 AND l.stopped_by IS NULL AND r.id=ANY($7::text[])
 UNION ALL
 SELECT 'result:'||a.id,'result',c.space_id,c.name,c.id,c.title,t.id,COALESCE(t.title,''),a.id,'',
        t.last_outcome_by,t.last_outcome_at,a.seq>COALESCE(rd.read_seq,0),false,t.last_outcome,a.seq
 FROM agent_places c JOIN space_agent_threads t ON t.channel_id=c.id
 LEFT JOIN space_agent_thread_reads rd ON rd.thread_id=t.id AND rd.user_id=$1
 JOIN LATERAL (SELECT am.id,am.seq FROM space_agent_messages am
     WHERE am.thread_id=t.id AND am.kind='agent' AND am.created_at<=t.last_outcome_at
       AND NOT EXISTS(SELECT 1 FROM space_agent_leases l WHERE l.thread_id=t.id AND l.turn_id=am.id)
     ORDER BY am.seq DESC LIMIT 1) a ON true
 WHERE NOT starts_with(t.id,'agent_mention_') AND t.last_outcome_at IS NOT NULL AND t.last_outcome_at>=c.joined
 UNION ALL
 SELECT 'direct:'||m.id,'direct','global','Messages',m.chat_id,g.name,'','',m.id,'',
    m.sender_user_id,m.created_at,m.seq>g.read_seq,false,'',m.seq
 FROM global_visible g JOIN global_messages m ON m.chat_id=g.id AND m.sender_user_id<>$1
 WHERE NOT EXISTS(SELECT FROM blocked WHERE id=m.sender_user_id)
), page AS (
 SELECT * FROM entries WHERE ($2::timestamptz IS NULL OR (at,id)<($2,$3::text))
 AND ($5='all' OR ($5='needs_you' AND needs_you) OR ($5='mentions' AND kind='mention'))
 ORDER BY at DESC,id DESC LIMIT $4
), totals AS (
 SELECT space_id,conversation_id,count(*) AS n FROM entries WHERE unread AND kind IN ('mention','reply') GROUP BY space_id,conversation_id
), by_space AS (
 SELECT space_id,jsonb_object_agg(conversation_id,n) AS channels FROM totals GROUP BY space_id
)
SELECT COALESCE((SELECT jsonb_object_agg(space_id,channels) FROM by_space),'{}'::jsonb),
       (SELECT count(*) FROM entries WHERE kind='invitation'),
       COALESCE((SELECT jsonb_agg(jsonb_build_object('id',p.id,'kind',p.kind,'space_id',p.space_id,
          'space_name',p.name,'conversation_id',p.conversation_id,'channel_name',p.title,'thread_id',p.thread_id,
          'thread_title',p.thread_title,'message_id',p.message_id,'invitation_id',p.invitation_id,
           'actor',u.username,'actor_id',u.id,'avatar_version',u.avatar_version,
          'agent_portrait',CASE WHEN p.kind IN ('result','input','approval') AND COALESCE(pa.portrait,sa.avatar->>'portrait') IN ('scout','pip') THEN COALESCE(pa.portrait,sa.avatar->>'portrait') END,
          'agent_name',CASE WHEN p.kind IN ('result','input','approval') THEN COALESCE(pa.name,sa.agent_name) END,
          'preview',CASE WHEN m.agent_author IS NULL THEN (
              SELECT left(string_agg(CASE WHEN s->>'type'='text' THEN s->>'text'
                       WHEN s->>'type'='mention' THEN '@'||(s->>'label') END,'' ORDER BY pos),256)
              FROM jsonb_array_elements(m.content) WITH ORDINALITY AS spans(s,pos)) END,
          'direct_ciphertext',encode(g.body,'base64'),'at',p.at,'seq',p.seq,'unread',p.unread,'needs_you',p.needs_you,'outcome',p.outcome)
          ORDER BY p.at DESC,p.id DESC) FROM page p LEFT JOIN users u ON u.id=p.actor_id
            LEFT JOIN space_messages m ON p.kind IN ('mention','reply') AND m.id=p.message_id AND m.space_id=p.space_id AND COALESCE(m.conversation_id,'')=p.conversation_id
            LEFT JOIN global_messages g ON p.kind='direct' AND g.id=p.message_id AND g.chat_id=p.conversation_id
            LEFT JOIN personal_agent_identities pa ON pa.id=p.conversation_id AND pa.domain_id=p.space_id AND pa.owner_id=$1
            LEFT JOIN space_conversations sc ON sc.id=p.conversation_id AND sc.space_id=p.space_id
            LEFT JOIN space_agent_mentions am ON am.thread_id=p.thread_id
            LEFT JOIN space_agents sa ON sa.space_id=p.space_id AND sa.agent_id=COALESCE(am.agent_id,sc.agent_id)
              AND (sa.visibility='public' OR sa.private_viewer_id=$1)),'[]'::jsonb)`

// Recheck write and project permissions with the same helper used by the
// thread index. A permission downgrade must remove actions before pagination.
func actionableActivityIDs(ctx context.Context, tx *sql.Tx, user string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,t.space_id,t.channel_id,t.id
 FROM space_agent_requests r JOIN space_agent_threads t ON t.id=r.thread_id
 WHERE r.actor_id=$1 AND r.state='pending' AND r.expires_at>clock_timestamp()`, user)
	if err != nil {
		return nil, err
	}
	type candidate struct{ id, space, channel, thread string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.space, &c.channel, &c.thread); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var ids []string
	for _, c := range candidates {
		allowed, err := actionableAgentRunTx(ctx, tx, user, c.space, c.channel, c.thread)
		if err != nil {
			return nil, err
		}
		if allowed {
			ids = append(ids, c.id)
		}
	}
	return ids, nil
}
func (db *Database) Activity(ctx context.Context, userID, filter, before string, limit int) (ActivityPage, error) {
	var page ActivityPage
	if filter == "" {
		filter = "all"
	}
	if (filter != "all" && filter != "mentions" && filter != "needs_you") || limit < 0 {
		return page, ErrSpaceInvalid
	}
	if limit == 0 {
		limit = 40
	}
	if limit > 100 {
		limit = 100
	}
	cursor, err := parseSpaceAgentThreadCursor(before)
	if err != nil {
		return page, err
	}
	var at *time.Time
	var id string
	if cursor != nil {
		at = &cursor.at
		id = cursor.id
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		eligible, err := actionableActivityIDs(ctx, tx, userID)
		if err != nil {
			return err
		}
		var counts, items []byte
		if err := tx.QueryRowContext(ctx, activitySQL, userID, at, id, limit+1, filter, InviteEmailMustBeConfirmed, pq.Array(eligible), config.Getenv("MISTY_SOCIAL") == "1", personalExecutionEnabled()).Scan(&counts, &page.Invitations, &items); err != nil {
			return err
		}
		if err := json.Unmarshal(counts, &page.UnreadMessages); err != nil {
			return err
		}
		var rows []struct {
			ActivityItem
			Sealed []byte `json:"direct_ciphertext"`
		}
		if err := json.Unmarshal(items, &rows); err != nil {
			return err
		}
		page.Items = make([]ActivityItem, 0, len(rows))
		for _, row := range rows {
			if row.Kind == "direct" {
				plain, err := db.openAtRest("global_messages", "body", row.MessageID, row.Sealed)
				if err != nil {
					return err
				}
				row.Preview = string(plain)
			}
			row.Preview = shortMessagePreview(row.Preview)
			page.Items = append(page.Items, row.ActivityItem)
		}
		return nil
	})
	if err != nil {
		return ActivityPage{}, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[limit-1]
		page.Next = EncodeSpaceAgentThreadCursor(last.At, last.ID)
	}
	return page, nil
}
