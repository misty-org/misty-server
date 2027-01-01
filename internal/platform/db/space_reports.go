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

const maxReportNoteRunes = 1000

const (
	ReportSeenByOperator = "operator"
	ReportSeenByAdmins   = "space_admins"
)

var reportReasons = []string{"spam", "harassment", "hate", "sexual", "violence", "self_harm", "illegal", "other"}

// NewSpaceReport names either a message or a person. ConversationID says which chat a person is
// reported from; for a message the server works it out.
type NewSpaceReport struct {
	MessageID      string
	UserID         string
	ConversationID string
	Reason         string
	Note           string
}

// FiledReport is what the person who made a report gets back.
type FiledReport struct {
	ID             string    `json:"id"`
	SpaceID        string    `json:"space_id"`
	MessageID      string    `json:"message_id,omitempty"`
	ReportedUserID string    `json:"reported_user_id"`
	Reason         string    `json:"reason"`
	Note           string    `json:"note"`
	SeenBy         string    `json:"seen_by"`
	CreatedAt      time.Time `json:"created_at"`
}

// ReportedMessage is the copy of a message taken when it was reported.
type ReportedMessage struct {
	Content   []MessageSpan     `json:"content"`
	Artifacts []MessageArtifact `json:"artifacts"`
	CreatedAt time.Time         `json:"created_at"`
	EditedAt  *time.Time        `json:"edited_at,omitempty"`
}

func (in NewSpaceReport) normalized() (NewSpaceReport, error) {
	in.MessageID, in.UserID = strings.TrimSpace(in.MessageID), strings.TrimSpace(in.UserID)
	in.ConversationID, in.Note = strings.TrimSpace(in.ConversationID), strings.TrimSpace(in.Note)
	if (in.MessageID == "") == (in.UserID == "") || !slices.Contains(reportReasons, in.Reason) {
		return in, ErrSpaceInvalid
	}
	if utf8.RuneCountInString(in.Note) > maxReportNoteRunes {
		return in, ErrSpaceInvalid
	}
	for _, value := range []string{in.MessageID, in.UserID, in.ConversationID, in.Note} {
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return in, ErrSpaceInvalid
		}
	}
	return in, nil
}

type reportSubject struct {
	conversationID string
	reportedUserID string
	message        *ReportedMessage
	threadRootID   string
}

// CreateSpaceReport files a report. While a report is open, reporting the same thing again returns
// it unchanged.
func (db *Database) CreateSpaceReport(ctx context.Context, userID, spaceID string, in NewSpaceReport) (*FiledReport, bool, error) {
	in, err := in.normalized()
	if err != nil {
		return nil, false, err
	}
	out, created := &FiledReport{}, false
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		subject, err := reportSubjectTx(ctx, tx, userID, spaceID, in)
		if err != nil {
			return err
		}
		if subject.reportedUserID == userID {
			return ErrSpaceInvalid
		}
		private, err := subject.privateTx(ctx, tx)
		if err != nil {
			return err
		}
		var snapshot any
		if subject.message != nil {
			raw, err := json.Marshal(subject.message)
			if err != nil {
				return err
			}
			snapshot = raw
		}
		var id string
		err = tx.QueryRowContext(ctx, `INSERT INTO space_reports(id,space_id,conversation_id,private,message_id,message,reporter_user_id,reported_user_id,reason,note)
			VALUES($1,$2,NULLIF($3,''),$4,NULLIF($5,''),$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING RETURNING id`,
			"report_"+uuid.NewString(), spaceID, subject.conversationID, private, in.MessageID, snapshot, userID,
			subject.reportedUserID, in.Reason, in.Note).Scan(&id)
		created = err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if created && in.MessageID != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_report_files(report_id,id,blob_id,display_name)
				SELECT $1,a.id,b.id,a.display_name FROM space_message_attachments a
				JOIN library_blobs b ON b.id=a.blob_id
				WHERE a.message_id=$2 AND a.lifecycle_state='ready' AND b.lifecycle_state='ready'`,
				id, in.MessageID); err != nil {
				return err
			}
		}
		return openReportTx(ctx, tx, userID, spaceID, in.MessageID, subject.reportedUserID, private, out)
	})
	if err != nil {
		return nil, false, err
	}
	return out, created, nil
}

func reportSubjectTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, in NewSpaceReport) (*reportSubject, error) {
	if in.MessageID == "" {
		return reportedPersonTx(ctx, tx, userID, spaceID, in)
	}
	var message SpaceMessage
	err := scanSpaceMessage(tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
		LEFT JOIN users u ON u.id=m.sender_user_id WHERE m.id=$1 AND m.space_id=$2 FOR SHARE OF m`, in.MessageID, spaceID), &message)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, message.ConversationID, PermissionMessagesRead); err != nil {
		return nil, err
	}
	rootCheck := message.ThreadRootID
	if rootCheck == "" {
		rootCheck = message.ID
	}
	if err := canViewThreadTx(ctx, tx, userID, spaceID, message.ConversationID, rootCheck); err != nil {
		return nil, err
	}
	if in.ConversationID != "" && in.ConversationID != message.ConversationID {
		return nil, ErrSpaceNotFound
	}
	artifacts, err := messageArtifactsTx(ctx, tx, spaceID, message.ArtifactIDs)
	if err != nil {
		return nil, err
	}
	return &reportSubject{
		conversationID: message.ConversationID,
		reportedUserID: message.SenderUserID,
		threadRootID:   rootCheck,
		message: &ReportedMessage{
			Content: message.Content, Artifacts: artifacts, CreatedAt: message.CreatedAt, EditedAt: message.EditedAt,
		},
	}, nil
}

func reportedPersonTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, in NewSpaceReport) (*reportSubject, error) {
	var member bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`,
		spaceID, in.UserID).Scan(&member); err != nil {
		return nil, err
	}
	if !member {
		return nil, ErrSpaceNotFound
	}
	if in.ConversationID != "" {
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, in.ConversationID, PermissionMessagesRead); err != nil {
			return nil, err
		}
	}
	return &reportSubject{conversationID: in.ConversationID, reportedUserID: in.UserID}, nil
}

// privateTx holds for what was said in a direct message, a group or a private thread. Only Misty sees those reports.
func (s *reportSubject) privateTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	if s.conversationID != "" {
		audience, err := conversationAudienceTx(ctx, tx, s.conversationID)
		if err != nil || !rolesApply(audience) {
			return err == nil, err
		}
	}
	return threadIsPrivateTx(ctx, tx, s.threadRootID)
}

func openReportTx(ctx context.Context, tx *sql.Tx, userID, spaceID, messageID, reportedUserID string, private bool, out *FiledReport) error {
	err := tx.QueryRowContext(ctx, `SELECT id,space_id,COALESCE(message_id,''),reported_user_id,reason,note,created_at
		FROM space_reports WHERE status='open' AND reporter_user_id=$1 AND space_id=$2 AND COALESCE(message_id,'')=$3
		  AND reported_user_id=$4 AND private=$5`, userID, spaceID, messageID, reportedUserID, private).
		Scan(&out.ID, &out.SpaceID, &out.MessageID, &out.ReportedUserID, &out.Reason, &out.Note, &out.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSpaceConflict
	}
	out.SeenBy = ReportSeenByAdmins
	if private {
		out.SeenBy = ReportSeenByOperator
	}
	return err
}
