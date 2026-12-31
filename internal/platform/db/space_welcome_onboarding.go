package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (db *Database) SpaceWelcome(ctx context.Context, userID, spaceID string) (*SpaceWelcome, error) {
	out := &SpaceWelcome{Checklist: []WelcomeChecklistItem{}, CheckedIDs: []string{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var checklistRaw []byte
		var checked pq.StringArray
		var dismissed sql.NullTime
		if err := tx.QueryRowContext(ctx, `SELECT s.welcome_message,s.welcome_checklist_json,m.welcome_checked_ids,m.welcome_dismissed_at
			FROM spaces s JOIN space_members m ON m.space_id=s.id AND m.user_id=$2
			WHERE s.id=$1`, spaceID, userID).Scan(&out.WelcomeMessage, &checklistRaw, &checked, &dismissed); err != nil {
			return err
		}
		_ = json.Unmarshal(checklistRaw, &out.Checklist)
		if out.Checklist == nil {
			out.Checklist = []WelcomeChecklistItem{}
		}
		out.CheckedIDs = []string(checked)
		if out.CheckedIDs == nil {
			out.CheckedIDs = []string{}
		}
		out.Dismissed = dismissed.Valid
		return nil
	})
	return out, err
}

func (db *Database) SetSpaceWelcome(ctx context.Context, actorID, spaceID, message string, checklist []WelcomeChecklistItem) (*SpaceWelcome, error) {
	message = strings.TrimSpace(message)
	if utf8.RuneCountInString(message) > 1000 || len(checklist) > 10 {
		return nil, ErrSpaceInvalid
	}
	cleanList := make([]WelcomeChecklistItem, 0, len(checklist))
	for _, item := range checklist {
		title := strings.TrimSpace(item.Title)
		if title == "" || utf8.RuneCountInString(title) > 120 {
			return nil, ErrSpaceInvalid
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = "wchk_" + uuid.NewString()[:8]
		}
		cleanList = append(cleanList, WelcomeChecklistItem{
			ID:        id,
			Title:     title,
			ChannelID: strings.TrimSpace(item.ChannelID),
		})
	}
	raw, _ := json.Marshal(cleanList)
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionSpaceRename) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET welcome_message=$2,welcome_checklist_json=$3,updated_at=NOW() WHERE id=$1`, spaceID, message, raw); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "welcome.updated", spaceID, map[string]any{})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceWelcome(ctx, actorID, spaceID)
}

func (db *Database) UpdateMySpaceWelcomeProgress(ctx context.Context, userID, spaceID string, checkedIDs []string, dismissed *bool) (*SpaceWelcome, error) {
	checkedIDs = uniqueSpaceIDs(checkedIDs)
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if dismissed != nil {
			if *dismissed {
				_, err := tx.ExecContext(ctx, `UPDATE space_members SET welcome_checked_ids=$3,welcome_dismissed_at=NOW() WHERE space_id=$1 AND user_id=$2`, spaceID, userID, pq.Array(checkedIDs))
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE space_members SET welcome_checked_ids=$3,welcome_dismissed_at=NULL WHERE space_id=$1 AND user_id=$2`, spaceID, userID, pq.Array(checkedIDs))
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE space_members SET welcome_checked_ids=$3 WHERE space_id=$1 AND user_id=$2`, spaceID, userID, pq.Array(checkedIDs))
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceWelcome(ctx, userID, spaceID)
}

func loadOnboardingQuestionsTx(ctx context.Context, tx *sql.Tx, spaceID string) ([]OnboardingQuestion, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,prompt,multiple,required,position,options_json
		FROM space_onboarding_questions WHERE space_id=$1 ORDER BY position ASC,created_at ASC`, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OnboardingQuestion{}
	for rows.Next() {
		var q OnboardingQuestion
		var raw []byte
		if err := rows.Scan(&q.ID, &q.Question, &q.Multiple, &q.Required, &q.Position, &raw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &q.Options)
		if q.Options == nil {
			q.Options = []OnboardingOption{}
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (db *Database) SpaceOnboarding(ctx context.Context, userID, spaceID string) (*SpaceOnboardingState, error) {
	out := &SpaceOnboardingState{
		Questions:           []OnboardingQuestion{},
		SelfAssignableRoles: []SpaceRole{},
		MyRoleIDs:           []string{},
		MyJoinedChannelIDs:  []string{},
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		questions, err := loadOnboardingQuestionsTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		out.Questions = questions
		var completed sql.NullTime
		if err := tx.QueryRowContext(ctx, `SELECT onboarding_completed_at FROM space_members WHERE space_id=$1 AND user_id=$2`, spaceID, userID).Scan(&completed); err != nil {
			return err
		}
		out.Completed = completed.Valid

		allowedRoleIDs := map[string]bool{}
		for _, q := range questions {
			for _, opt := range q.Options {
				for _, rid := range opt.RoleIDs {
					allowedRoleIDs[rid] = true
				}
			}
		}
		if len(allowedRoleIDs) > 0 {
			roles, err := spaceRolesTx(ctx, tx, spaceID)
			if err != nil {
				return err
			}
			for _, r := range roles {
				if allowedRoleIDs[r.ID] && !r.IsDefault {
					out.SelfAssignableRoles = append(out.SelfAssignableRoles, r)
				}
			}
		}
		roleMap, err := spaceMemberRoleIDsTx(ctx, tx, spaceID)
		if err == nil && roleMap[userID] != nil {
			out.MyRoleIDs = roleMap[userID]
		}
		out.MyJoinedChannelIDs, _ = idsTx(ctx, tx, `SELECT cm.conversation_id FROM space_conversation_members cm
			JOIN space_conversations c ON c.id=cm.conversation_id
			WHERE c.space_id=$1 AND c.audience='space' AND cm.user_id=$2`, spaceID, userID)
		return nil
	})
	return out, err
}

func (db *Database) SetSpaceOnboarding(ctx context.Context, actorID, spaceID string, questions []OnboardingQuestion) (*SpaceOnboardingState, error) {
	if len(questions) > 12 {
		return nil, ErrSpaceInvalid
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) &&
			!access.base.Has(PermissionRolesManage) && !access.base.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		roles, err := spaceRolesTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		roleByID := map[string]SpaceRole{}
		for _, r := range roles {
			roleByID[r.ID] = r
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_onboarding_questions WHERE space_id=$1`, spaceID); err != nil {
			return err
		}
		for pos, q := range questions {
			prompt := strings.TrimSpace(q.Question)
			if prompt == "" || utf8.RuneCountInString(prompt) > 200 || len(q.Options) == 0 || len(q.Options) > 12 {
				return ErrSpaceInvalid
			}
			qid := strings.TrimSpace(q.ID)
			if qid == "" {
				qid = "onbq_" + uuid.NewString()[:8]
			}
			cleanOpts := make([]OnboardingOption, 0, len(q.Options))
			for _, opt := range q.Options {
				label := strings.TrimSpace(opt.Label)
				if label == "" || utf8.RuneCountInString(label) > 80 {
					return ErrSpaceInvalid
				}
				oid := strings.TrimSpace(opt.ID)
				if oid == "" {
					oid = "onbo_" + uuid.NewString()[:8]
				}
				cids := uniqueSpaceIDs(opt.ChannelIDs)
				for _, cid := range cids {
					var ok bool
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversations WHERE id=$1 AND space_id=$2 AND audience='space')`, cid, spaceID).Scan(&ok); err != nil || !ok {
						return ErrSpaceInvalid
					}
				}
				rids := uniqueSpaceIDs(opt.RoleIDs)
				for _, rid := range rids {
					role, ok := roleByID[rid]
					if !ok || role.IsDefault {
						return ErrSpaceInvalid
					}
					if !spaces.CanManageRole(access.owner, access.highest, role.Position) {
						return ErrSpaceForbidden
					}
					for _, perm := range role.Permissions {
						if isPrivilegedRolePermission(perm) {
							return ErrSpaceForbidden
						}
					}
				}
				cleanOpts = append(cleanOpts, OnboardingOption{
					ID:         oid,
					Label:      label,
					Emoji:      strings.TrimSpace(opt.Emoji),
					ChannelIDs: cids,
					RoleIDs:    rids,
				})
			}
			rawOpts, _ := json.Marshal(cleanOpts)
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_onboarding_questions(id,space_id,prompt,multiple,required,position,options_json)
				VALUES($1,$2,$3,$4,$5,$6,$7)`, qid, spaceID, prompt, q.Multiple, q.Required, pos, rawOpts); err != nil {
				return err
			}
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "onboarding.updated", spaceID, map[string]any{"questions": len(questions)})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceOnboarding(ctx, actorID, spaceID)
}

func (db *Database) SubmitMyOnboarding(ctx context.Context, userID, spaceID string, selectedOptionIDs, chosenRoleIDs, chosenChannelIDs []string) (*SpaceOnboardingState, error) {
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		questions, err := loadOnboardingQuestionsTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		allowedRoles := map[string]bool{}
		allowedChannels := map[string]bool{}
		selectedOpts := map[string]bool{}
		for _, id := range selectedOptionIDs {
			selectedOpts[strings.TrimSpace(id)] = true
		}
		wantRoles := map[string]bool{}
		wantChannels := map[string]bool{}
		for _, q := range questions {
			for _, opt := range q.Options {
				for _, rid := range opt.RoleIDs {
					allowedRoles[rid] = true
					if selectedOpts[opt.ID] {
						wantRoles[rid] = true
					}
				}
				for _, cid := range opt.ChannelIDs {
					allowedChannels[cid] = true
					if selectedOpts[opt.ID] {
						wantChannels[cid] = true
					}
				}
			}
		}
		for _, rid := range chosenRoleIDs {
			if allowedRoles[rid] {
				wantRoles[rid] = true
			}
		}
		for _, cid := range chosenChannelIDs {
			if allowedChannels[cid] {
				wantChannels[cid] = true
			}
		}

		roles, err := spaceRolesTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		safeRoles := map[string]bool{}
		for _, r := range roles {
			if !allowedRoles[r.ID] || r.IsDefault {
				continue
			}
			priv := false
			for _, p := range r.Permissions {
				if isPrivilegedRolePermission(p) {
					priv = true
					break
				}
			}
			if !priv {
				safeRoles[r.ID] = true
			}
		}

		for rid := range safeRoles {
			if wantRoles[rid] {
				if _, err := tx.ExecContext(ctx, `INSERT INTO space_member_roles(space_id,user_id,role_id)
					VALUES($1,$2,$3::uuid) ON CONFLICT DO NOTHING`, spaceID, userID, rid); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `DELETE FROM space_member_roles
					WHERE space_id=$1 AND user_id=$2 AND role_id=$3::uuid`, spaceID, userID, rid); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}

		access, err := spaceAccessTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		readers := access.readers()
		for cid := range wantChannels {
			if readers[cid] != nil && readers[cid][userID] {
				if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
					VALUES($1,$2) ON CONFLICT DO NOTHING`, cid, userID); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_members SET onboarding_completed_at=NOW() WHERE space_id=$1 AND user_id=$2`, spaceID, userID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "member.roles_updated", userID, map[string]any{"user_id": userID, "self_assigned": true})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceOnboarding(ctx, userID, spaceID)
}
