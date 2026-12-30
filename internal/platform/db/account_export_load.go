package db

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"
)

func loadExportAccountProfile(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	if err := tx.QueryRowContext(ctx, `
			SELECT id,username,email,avatar_version,avatar_decoration,banner_version,COALESCE(buddy_name,''),created_at
			FROM users WHERE id=$1 AND lifecycle_state='active'`, userID,
	).Scan(
		&out.Account.ID,
		&out.Account.Username, &out.Account.Email,
		&out.Account.AvatarVersion, &out.Account.AvatarDecoration, &out.Account.BannerVersion, &out.Account.BuddyName, &out.Account.CreatedAt,
	); err != nil {
		return err
	}
	return nil
}

func loadExportSettings(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	if err := tx.QueryRowContext(ctx, `
			SELECT email_updates_enabled,analytics_enabled,error_reporting_enabled
			FROM users WHERE id=$1`, userID,
	).Scan(
		&out.Settings.EmailUpdatesEnabled,
		&out.Settings.AnalyticsEnabled,
		&out.Settings.ErrorReportingEnabled,
	); err != nil {
		return err
	}
	return nil
}

func loadExportSpaces(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT s.id,s.name,m.role,m.joined_at
			FROM space_members m JOIN spaces s ON s.id=m.space_id
			WHERE m.user_id=$1
			ORDER BY m.joined_at`, userID, func(rows *sql.Rows) error {
		var item AccountExportSpace
		if err := rows.Scan(&item.ID, &item.Name, &item.Role, &item.JoinedAt); err != nil {
			return err
		}
		out.Spaces = append(out.Spaces, item)
		return nil
	})
}

func loadExportAssets(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT 'message_attachment',a.id,COALESCE(a.message_id,a.space_id),
			       a.display_name,b.r2_object_key,
			       COALESCE(b.server_detected_mime_type,b.client_declared_mime_type),
			       b.byte_size,b.sha256,a.created_at
			FROM space_message_attachments a
			JOIN library_files f ON f.id=a.file_id
			JOIN library_blobs b ON b.id=f.blob_id
			WHERE a.uploader_user_id=$1 AND a.lifecycle_state='ready'
			  AND f.lifecycle_state='ready' AND b.lifecycle_state='ready'
			  AND EXISTS(
			      SELECT 1 FROM space_members m
			      WHERE m.space_id=a.space_id AND m.user_id=$1
			  )
			  AND (a.message_id IS NULL OR EXISTS(
			      SELECT 1 FROM space_messages message
			      WHERE message.id=a.message_id AND (message.conversation_id IS NULL OR EXISTS(
			          SELECT 1 FROM space_conversation_members cm
			          WHERE cm.conversation_id=message.conversation_id
			            AND cm.user_id=$1
			      ))
			  ))
			ORDER BY created_at`, userID, func(rows *sql.Rows) error {
		var item AccountExportAsset
		if err := rows.Scan(
			&item.Kind, &item.ID, &item.ParentID, &item.Filename,
			&item.ObjectKey, &item.MIMEType, &item.ByteSize,
			&item.SHA256, &item.CreatedAt,
		); err != nil {
			return err
		}
		out.Assets = append(out.Assets, item)
		return nil
	})
}

func loadExportMessages(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT id,space_id,content,created_at,COALESCE(edited_at,created_at)
			FROM space_messages
			WHERE sender_user_id=$1
			  AND (conversation_id IS NULL OR EXISTS(
			      SELECT 1 FROM space_conversation_members cm
			      WHERE cm.conversation_id=space_messages.conversation_id
			        AND cm.user_id=$1
			  ))
			ORDER BY created_at`, userID, func(rows *sql.Rows) error {
		var item AccountExportMessage
		if err := rows.Scan(
			&item.ID, &item.SpaceID, &item.Content,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return err
		}
		out.Messages = append(out.Messages, item)
		return nil
	})
}

func loadExportConversations(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT s.id,s.workspace_id,s.title,s.engine_id,s.created_at,t.document
			FROM owner_agent_sessions s LEFT JOIN owner_agent_turns t ON t.session_id=s.id
			WHERE s.owner_user_id=$1
			ORDER BY s.created_at,s.id,t.started_at,t.id`, userID, func(rows *sql.Rows) error {
		var item AccountExportConversation
		var turn []byte
		if err := rows.Scan(&item.ID, &item.WorkspaceID, &item.Title, &item.EngineID, &item.CreatedAt, &turn); err != nil {
			return err
		}
		if last := len(out.Conversations) - 1; last < 0 || out.Conversations[last].ID != item.ID {
			item.Turns = []json.RawMessage{}
			out.Conversations = append(out.Conversations, item)
		}
		if turn != nil {
			last := &out.Conversations[len(out.Conversations)-1]
			last.Turns = append(last.Turns, json.RawMessage(turn))
		}
		return nil
	})
}

func loadExportMemoryFiles(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT id,space_id,path,content,is_public,origin,source_detail,version,trashed_at,departed_at,created_at,updated_at
			FROM memory_files
			WHERE owner_user_id=$1
			ORDER BY space_id NULLS LAST,path,id`, userID, func(rows *sql.Rows) error {
		var item AccountExportMemoryFile
		var spaceID sql.NullString
		var trashedAt, departedAt sql.NullTime
		if err := rows.Scan(
			&item.ID, &spaceID, &item.Path, &item.Content, &item.IsPublic,
			&item.Origin, &item.SourceDetail, &item.Version, &trashedAt, &departedAt,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return err
		}
		if spaceID.Valid {
			s := spaceID.String
			item.SpaceID = &s
		}
		if trashedAt.Valid {
			t := trashedAt.Time.UTC()
			item.TrashedAt = &t
		}
		if departedAt.Valid {
			t := departedAt.Time.UTC()
			item.DepartedAt = &t
		}
		out.MemoryFiles = append(out.MemoryFiles, item)
		return nil
	})
}

func loadExportFacts(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT f.id,COALESCE(f.space_id,''),f.shared,f.statement,f.learned_at,f.replaced_by IS NOT NULL,
				ARRAY(SELECT s.name FROM memory_fact_subjects s WHERE s.fact_id=f.id ORDER BY s.position)
			FROM memory_facts f
			WHERE f.owner_user_id=$1 AND f.forgotten_at IS NULL
			ORDER BY f.learned_at,f.id`, userID, func(rows *sql.Rows) error {
		var item AccountExportFact
		if err := rows.Scan(&item.ID, &item.SpaceID, &item.Shared, &item.Statement, &item.LearnedAt, &item.Replaced, pq.Array(&item.About)); err != nil {
			return err
		}
		out.Facts = append(out.Facts, item)
		return nil
	})
}

func loadExportPast(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) (err error) {
	out.Past, err = memoryEventsTx(ctx, tx, `ORDER BY e.happened_at`, userID)
	return err
}

func loadExportBots(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT id,name,avatar,provider,model,instructions,default_device_id,usual_space_id,
			       permission_mode,daily_minutes_limit,daily_usd_limit_cents,card_version,card_json,
			       archived_at,created_at,updated_at
			FROM owner_bots
			WHERE owner_user_id=$1
			ORDER BY created_at,id`, userID, func(rows *sql.Rows) error {
		var item AccountExportBot
		var defaultDev, usualSpace sql.NullString
		var archivedAt sql.NullTime
		var cardJSON []byte
		if err := rows.Scan(
			&item.ID, &item.Name, &item.Avatar, &item.Provider, &item.Model, &item.Instructions,
			&defaultDev, &usualSpace, &item.PermissionMode, &item.DailyMinutesLimit,
			&item.DailyUSDLimitCents, &item.CardVersion, &cardJSON, &archivedAt,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return err
		}
		if defaultDev.Valid {
			s := defaultDev.String
			item.DefaultDeviceID = &s
		}
		if usualSpace.Valid {
			s := usualSpace.String
			item.UsualSpaceID = &s
		}
		if archivedAt.Valid {
			t := archivedAt.Time.UTC()
			item.ArchivedAt = &t
		}
		item.CardJSON = json.RawMessage(cardJSON)
		out.Bots = append(out.Bots, item)
		return nil
	})
}

func loadExportCalendarEvents(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT id,kind,title,start_at,end_at,due_at,all_day,recurrence_json,link,note,done_at,trashed_at,created_at,updated_at
			FROM owner_calendar_events
			WHERE owner_user_id=$1
			ORDER BY created_at,id`, userID, func(rows *sql.Rows) error {
		var item AccountExportCalendarEvent
		var startAt, endAt, dueAt, doneAt, trashedAt sql.NullTime
		var recurrence []byte
		if err := rows.Scan(
			&item.ID, &item.Kind, &item.Title, &startAt, &endAt, &dueAt, &item.AllDay,
			&recurrence, &item.Link, &item.Note, &doneAt, &trashedAt, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return err
		}
		if startAt.Valid {
			t := startAt.Time.UTC()
			item.StartAt = &t
		}
		if endAt.Valid {
			t := endAt.Time.UTC()
			item.EndAt = &t
		}
		if dueAt.Valid {
			t := dueAt.Time.UTC()
			item.DueAt = &t
		}
		if doneAt.Valid {
			t := doneAt.Time.UTC()
			item.DoneAt = &t
		}
		if trashedAt.Valid {
			t := trashedAt.Time.UTC()
			item.TrashedAt = &t
		}
		item.RecurrenceJSON = json.RawMessage(recurrence)
		out.CalendarEvents = append(out.CalendarEvents, item)
		return nil
	})
}

func loadExportPages(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT id,bot_id,title,body,sources_json,not_checked_json,origin,source_detail,trashed_at,created_at,updated_at
			FROM owner_pages
			WHERE owner_user_id=$1
			ORDER BY created_at,id`, userID, func(rows *sql.Rows) error {
		var item AccountExportPage
		var sources, notChecked []byte
		var trashedAt sql.NullTime
		if err := rows.Scan(
			&item.ID, &item.BotID, &item.Title, &item.Body, &sources, &notChecked,
			&item.Origin, &item.SourceDetail, &trashedAt, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return err
		}
		if trashedAt.Valid {
			t := trashedAt.Time.UTC()
			item.TrashedAt = &t
		}
		item.SourcesJSON = json.RawMessage(sources)
		item.NotCheckedJSON = json.RawMessage(notChecked)
		out.Pages = append(out.Pages, item)
		return nil
	})
}

func loadExportAgentRules(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
			SELECT page,rules,updated_at FROM owner_permission_documents
			WHERE owner_user_id=$1 ORDER BY page`, userID, func(rows *sql.Rows) error {
		var item AccountExportRules
		var rules []byte
		if err := rows.Scan(&item.Page, &rules, &item.UpdatedAt); err != nil {
			return err
		}
		item.Rules = json.RawMessage(rules)
		out.AgentRules = append(out.AgentRules, item)
		return nil
	})
}

func loadExportSharedActions(
	ctx context.Context, tx *sql.Tx, userID string, out *AccountPortableExport,
) error {
	return scanExportQuery(ctx, tx, `
		SELECT id, session_id, kind, body, state, created_at
		FROM shared_build_chat_actions WHERE user_id = $1 ORDER BY created_at, id
	`, userID, func(rows *sql.Rows) error {
		var action AccountExportSharedAction
		var body []byte
		if err := rows.Scan(&action.ID, &action.ChatID, &action.Kind, &body, &action.State, &action.CreatedAt); err != nil {
			return err
		}
		action.Body = body
		out.SharedActions = append(out.SharedActions, action)
		return nil
	})
}
