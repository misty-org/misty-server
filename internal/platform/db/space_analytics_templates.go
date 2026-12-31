package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

func (db *Database) GetSpaceAnalytics(ctx context.Context, userID, spaceID string) (*SpaceAnalytics, error) {
	out := &SpaceAnalytics{
		DailyMessages: []SpaceAnalyticsDaily{},
		BusyChannels:  []SpaceAnalyticsChannel{},
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionAnalyticsView); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)::int FROM space_members WHERE space_id=$1`, spaceID).Scan(&out.MemberCount); err != nil {
			return err
		}

		// Determine readable non-DM channels so private channels and DMs never leak into analytics.
		generalReadable := requireSpaceChannelReadTx(ctx, tx, userID, spaceID, "") == nil
		var generalName string
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(general_channel_name,''),'general') FROM spaces WHERE id=$1`, spaceID).Scan(&generalName)

		readableConvIDs := []string{}
		convTitles := map[string]string{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var id, title string
			if err := rows.Scan(&id, &title); err != nil {
				return err
			}
			convTitles[id] = title
			return nil
		}, `SELECT id, title FROM space_conversations WHERE space_id=$1 AND audience='space' AND archived_at IS NULL`, spaceID); err != nil {
			return err
		}
		for convID := range convTitles {
			if requireSpaceChannelReadTx(ctx, tx, userID, spaceID, convID) == nil {
				readableConvIDs = append(readableConvIDs, convID)
			}
		}

		if !generalReadable && len(readableConvIDs) == 0 {
			return nil
		}

		// Messages and active senders over 7d and 30d within readable space channels only.
		if err := tx.QueryRowContext(ctx,
			`SELECT
				COUNT(*) FILTER (WHERE created_at >= NOW() - interval '7 days')::int,
				COUNT(*)::int,
				COUNT(DISTINCT sender_user_id) FILTER (WHERE created_at >= NOW() - interval '7 days' AND sender_kind='person')::int,
				COUNT(DISTINCT sender_user_id) FILTER (WHERE sender_kind='person')::int
			 FROM space_messages
			 WHERE space_id=$1
			   AND created_at >= NOW() - interval '30 days'
			   AND (
			     ($2 AND conversation_id IS NULL)
			     OR conversation_id = ANY($3)
			   )`,
			spaceID, generalReadable, pq.Array(readableConvIDs),
		).Scan(&out.Messages7d, &out.Messages30d, &out.ActiveSenders7d, &out.ActiveSenders30); err != nil {
			return err
		}

		// Daily message counts for the last 14 days.
		dailyCounts := map[string]int{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var day string
			var count int
			if err := rows.Scan(&day, &count); err != nil {
				return err
			}
			dailyCounts[day] = count
			return nil
		}, `SELECT to_char(date_trunc('day', created_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD'), COUNT(*)::int
			FROM space_messages
			WHERE space_id=$1
			  AND created_at >= NOW() - interval '14 days'
			  AND (
			    ($2 AND conversation_id IS NULL)
			    OR conversation_id = ANY($3)
			  )
			GROUP BY 1 ORDER BY 1 ASC`, spaceID, generalReadable, pq.Array(readableConvIDs)); err != nil {
			return err
		}
		today := time.Now().UTC().Truncate(24 * time.Hour)
		for i := 13; i >= 0; i-- {
			d := today.AddDate(0, 0, -i).Format("2006-01-02")
			out.DailyMessages = append(out.DailyMessages, SpaceAnalyticsDaily{
				Date:  d,
				Count: dailyCounts[d],
			})
		}

		// Busiest readable channels over last 30 days.
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var convID string
			var msgCount, uniqueSenders int
			if err := rows.Scan(&convID, &msgCount, &uniqueSenders); err != nil {
				return err
			}
			title := generalName
			if convID != "" {
				title = convTitles[convID]
			}
			out.BusyChannels = append(out.BusyChannels, SpaceAnalyticsChannel{
				ConversationID: convID,
				Title:          title,
				MessageCount:   msgCount,
				UniqueSenders:  uniqueSenders,
			})
			return nil
		}, `SELECT COALESCE(conversation_id, ''), COUNT(*)::int, COUNT(DISTINCT sender_user_id)::int
			FROM space_messages
			WHERE space_id=$1
			  AND created_at >= NOW() - interval '30 days'
			  AND (
			    ($2 AND conversation_id IS NULL)
			    OR conversation_id = ANY($3)
			  )
			GROUP BY COALESCE(conversation_id, '')
			ORDER BY COUNT(*) DESC
			LIMIT 10`, spaceID, generalReadable, pq.Array(readableConvIDs)); err != nil {
			return err
		}

		return nil
	})
	return out, err
}

// Space template definitions for COMM-06.
type spaceTemplateChannel struct {
	Title          string
	Kind           string
	Topic          string
	IsAnnouncement bool
}

type spaceTemplateSpec struct {
	WelcomeMessage   string
	WelcomeChecklist []string
	Roles            []struct {
		Name  string
		Color string
	}
	TextChannels  []spaceTemplateChannel
	VoiceChannels []spaceTemplateChannel
}

func spaceTemplateByID(template string) (*spaceTemplateSpec, bool) {
	switch strings.TrimSpace(strings.ToLower(template)) {
	case "":
		return nil, true
	case "engineering":
		return &spaceTemplateSpec{
			WelcomeMessage: "Welcome to the engineering Space. Share updates in #announcements, design docs in #architecture, and file issues in #bugs.",
			WelcomeChecklist: []string{
				"Say hello in #general",
				"Check #announcements for current release milestones",
				"Browse channels and pick your focus areas",
			},
			Roles: []struct {
				Name  string
				Color string
			}{
				{Name: "Maintainer", Color: "#5b8def"},
				{Name: "Engineer", Color: "#34b37e"},
			},
			TextChannels: []spaceTemplateChannel{
				{Title: "announcements", Kind: "text", Topic: "Release notes and key engineering updates", IsAnnouncement: true},
				{Title: "architecture", Kind: "text", Topic: "Technical designs, RFCs and system tradeoffs"},
				{Title: "releases", Kind: "text", Topic: "Deploys, rollouts and post-mortems"},
				{Title: "bugs", Kind: "forum", Topic: "Triage and track bug reports"},
			},
			VoiceChannels: []spaceTemplateChannel{
				{Title: "standup", Kind: "voice", Topic: "Quick syncs and pairing"},
			},
		}, true
	case "product":
		return &spaceTemplateSpec{
			WelcomeMessage: "Welcome to the product Space. Follow launches in #announcements and discuss roadmap ideas in #roadmap.",
			WelcomeChecklist: []string{
				"Introduce yourself in #general",
				"Review upcoming priorities in #roadmap",
				"Share customer insights in #feedback",
			},
			Roles: []struct {
				Name  string
				Color string
			}{
				{Name: "Product lead", Color: "#8b6ce8"},
				{Name: "Contributor", Color: "#38a3a5"},
			},
			TextChannels: []spaceTemplateChannel{
				{Title: "announcements", Kind: "text", Topic: "Launches and key decisions", IsAnnouncement: true},
				{Title: "roadmap", Kind: "text", Topic: "Quarterly goals and priorities"},
				{Title: "feedback", Kind: "forum", Topic: "Customer feedback and feature ideas"},
				{Title: "launches", Kind: "text", Topic: "Go-to-market checklists and launch day coordination"},
			},
			VoiceChannels: []spaceTemplateChannel{
				{Title: "weekly-sync", Kind: "voice", Topic: "Product review and demos"},
			},
		}, true
	case "design":
		return &spaceTemplateSpec{
			WelcomeMessage: "Welcome to the design Space. Post work-in-progress in #critique and reference shared components in #design-system.",
			WelcomeChecklist: []string{
				"Say hello in #general",
				"Browse recent threads in #critique",
				"Bookmark key docs in #design-system",
			},
			Roles: []struct {
				Name  string
				Color string
			}{
				{Name: "Design lead", Color: "#d96b94"},
				{Name: "Designer", Color: "#e09f3e"},
			},
			TextChannels: []spaceTemplateChannel{
				{Title: "announcements", Kind: "text", Topic: "Studio updates and design milestones", IsAnnouncement: true},
				{Title: "critique", Kind: "forum", Topic: "Async design reviews and feedback threads"},
				{Title: "design-system", Kind: "text", Topic: "Components, tokens and visual standards"},
				{Title: "inspiration", Kind: "text", Topic: "References, motion and typography finds"},
			},
			VoiceChannels: []spaceTemplateChannel{
				{Title: "studio", Kind: "voice", Topic: "Co-working and live critiques"},
			},
		}, true
	case "small_team":
		return &spaceTemplateSpec{
			WelcomeMessage: "Welcome! Use #general for everyday conversation, #updates for weekly progress, and #random for everything else.",
			WelcomeChecklist: []string{
				"Say hi in #general",
				"Share your current focus in #updates",
				"Hop into #hangout whenever you want to talk live",
			},
			Roles: []struct {
				Name  string
				Color string
			}{
				{Name: "Lead", Color: "#5b8def"},
				{Name: "Member", Color: "#34b37e"},
			},
			TextChannels: []spaceTemplateChannel{
				{Title: "announcements", Kind: "text", Topic: "Important team news", IsAnnouncement: true},
				{Title: "updates", Kind: "text", Topic: "Daily and weekly check-ins"},
				{Title: "random", Kind: "text", Topic: "Watercooler and off-topic chat"},
			},
			VoiceChannels: []spaceTemplateChannel{
				{Title: "hangout", Kind: "voice", Topic: "Drop-in voice room"},
			},
		}, true
	default:
		return nil, false
	}
}

func applySpaceTemplateTx(ctx context.Context, tx *sql.Tx, spaceID, ownerUserID string, spec *spaceTemplateSpec) error {
	if spec == nil {
		return nil
	}
	defaultCatID, err := defaultChannelCategoryTx(ctx, tx, spaceID)
	if err != nil {
		return err
	}
	pos := 1
	for _, ch := range spec.TextChannels {
		convID := "conv_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_conversations(id, space_id, kind, audience, title, topic, is_announcement, created_by_user_id, category_id, position)
			 VALUES($1, $2, $3, 'space', $4, $5, $6, $7, $8, $9)`,
			convID, spaceID, ch.Kind, ch.Title, ch.Topic, ch.IsAnnouncement, ownerUserID, defaultCatID, pos,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_conversation_members(conversation_id, user_id) VALUES($1, $2) ON CONFLICT DO NOTHING`,
			convID, ownerUserID,
		); err != nil {
			return err
		}
		pos++
	}
	if len(spec.VoiceChannels) > 0 {
		voiceCatID := "cat_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_channel_categories(id, space_id, name, is_default, position) VALUES($1, $2, 'Voice', false, 1)`,
			voiceCatID, spaceID,
		); err != nil {
			return err
		}
		for idx, ch := range spec.VoiceChannels {
			convID := "conv_" + uuid.NewString()
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO space_conversations(id, space_id, kind, audience, title, topic, created_by_user_id, category_id, position)
				 VALUES($1, $2, 'voice', 'space', $3, $4, $5, $6, $7)`,
				convID, spaceID, ch.Title, ch.Topic, ownerUserID, voiceCatID, idx,
			); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO space_conversation_members(conversation_id, user_id) VALUES($1, $2) ON CONFLICT DO NOTHING`,
				convID, ownerUserID,
			); err != nil {
				return err
			}
		}
	}
	for idx, r := range spec.Roles {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_roles(id, space_id, name, color, position, hoist, mentionable, permissions, is_default)
			 VALUES($1, $2, $3, $4, $5, false, true, '{}'::text[], false)`,
			uuid.NewString(), spaceID, r.Name, r.Color, len(spec.Roles)-idx,
		); err != nil {
			return err
		}
	}
	items := make([]WelcomeChecklistItem, 0, len(spec.WelcomeChecklist))
	for idx, title := range spec.WelcomeChecklist {
		items = append(items, WelcomeChecklistItem{
			ID:    "tpl_" + string(rune('a'+idx)),
			Title: title,
		})
	}
	checklistJSON, _ := json.Marshal(items)
	if _, err := tx.ExecContext(ctx,
		`UPDATE spaces SET welcome_message=$1, welcome_checklist_json=$2 WHERE id=$3`,
		spec.WelcomeMessage, checklistJSON, spaceID,
	); err != nil {
		return err
	}
	return nil
}
