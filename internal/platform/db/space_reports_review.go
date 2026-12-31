package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"
)

type ReportPerson struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

type ReportFile struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	MIMEType    string `json:"mime_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

// SpaceReport is what a Space's admins see. It never says who made the report.
type SpaceReport struct {
	Seq             int64            `json:"seq"`
	ID              string           `json:"id"`
	SpaceID         string           `json:"space_id"`
	ConversationID  string           `json:"conversation_id,omitempty"`
	MessageID       string           `json:"message_id,omitempty"`
	Message         *ReportedMessage `json:"message,omitempty"`
	Files           []ReportFile     `json:"files"`
	Reported        ReportPerson     `json:"reported"`
	Reason          string           `json:"reason"`
	Note            string           `json:"note"`
	Status          string           `json:"status"`
	SettledBy       string           `json:"settled_by,omitempty"`
	SettledByUserID string           `json:"settled_by_user_id,omitempty"`
	SettledAt       *time.Time       `json:"settled_at,omitempty"`
	CreatedAt       time.Time        `json:"created_at"`
}

// OperatorReport is what the server operator sees. Reporter is empty once that account is deleted.
type OperatorReport struct {
	SpaceReport
	SpaceName string        `json:"space_name"`
	Private   bool          `json:"private"`
	Reporter  *ReportPerson `json:"reporter"`
}

type ReportQuery struct {
	Status  string
	SpaceID string
	Before  int64
	Limit   int
}

func (q ReportQuery) normalized() (ReportQuery, error) {
	if q.Limit < 1 || q.Limit > 100 {
		q.Limit = 50
	}
	switch q.Status {
	case "":
		q.Status = "open"
	case "open", "settled", "all":
	default:
		return q, ErrSpaceInvalid
	}
	return q, nil
}

const spaceReportSelect = `SELECT r.seq,r.id,r.space_id,COALESCE(r.conversation_id,''),COALESCE(r.message_id,''),r.message,
	r.reported_user_id,reported.username,r.reason,r.note,r.status,COALESCE(r.settled_by,''),COALESCE(r.settled_by_user_id,''),
	r.settled_at,r.created_at,s.name,r.private,COALESCE(r.reporter_user_id,''),COALESCE(reporter.username,'')
	FROM space_reports r JOIN spaces s ON s.id=r.space_id JOIN users reported ON reported.id=r.reported_user_id
	LEFT JOIN users reporter ON reporter.id=r.reporter_user_id`

// Admins never see a report from a direct or group chat, one about themselves, or a message from a
// channel they cannot read. $2 is the admin, $3 whether they are an administrator, $4 whether they
// can read the Space's general channel.
const reportSeenByAdmin = `NOT r.private AND r.reported_user_id<>$2 AND (r.message_id IS NULL OR $3
	OR (r.conversation_id IS NULL AND $4) OR public.misty_can_read_space_conversation(r.conversation_id,$2))`

func reportAdminArgsTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) ([]any, error) {
	if err := requireSpaceModeratorTx(ctx, tx, spaceID, userID); err != nil {
		return nil, err
	}
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return nil, err
	}
	return []any{spaceID, userID, access.owner || access.base.Has(PermissionAdministrator), access.base.Has(PermissionMessagesRead)}, nil
}

func (db *Database) SpaceReports(ctx context.Context, userID, spaceID string, query ReportQuery) ([]SpaceReport, error) {
	query, err := query.normalized()
	if err != nil {
		return nil, err
	}
	out := []SpaceReport{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		args, err := reportAdminArgsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		items, err := reportsTx(ctx, tx, `r.space_id=$1 AND `+reportSeenByAdmin+`
			AND ($5='all' OR (r.status='open')=($5='open')) AND ($6::bigint=0 OR r.seq<$6::bigint) ORDER BY r.seq DESC LIMIT $7`,
			append(args, query.Status, query.Before, query.Limit)...)
		for _, item := range items {
			out = append(out, item.SpaceReport)
		}
		return err
	})
	return out, err
}

func (db *Database) SettleSpaceReport(ctx context.Context, userID, spaceID, reportID, status string) (*SpaceReport, error) {
	var out *OperatorReport
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		args, err := reportAdminArgsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		out, err = settleReportTx(ctx, tx, status, "space", userID, `r.space_id=$1 AND `+reportSeenByAdmin+` AND r.id=$5`,
			append(args, reportID)...)
		if err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "report.settled", reportID, map[string]any{
			"status":           status,
			"reported_user_id": out.Reported.UserID,
			"reason":           out.Reason,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out.SpaceReport, nil
}

func (db *Database) SpaceReportFile(ctx context.Context, userID, spaceID, reportID, fileID string) (*LibraryDownload, error) {
	var out *LibraryDownload
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		args, err := reportAdminArgsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		out, err = reportFileTx(ctx, tx, `r.space_id=$1 AND `+reportSeenByAdmin+` AND r.id=$5 AND f.id=$6`,
			append(args, reportID, fileID)...)
		return err
	})
	return out, err
}

func (db *Database) OperatorReports(ctx context.Context, query ReportQuery) ([]OperatorReport, error) {
	query, err := query.normalized()
	if err != nil {
		return nil, err
	}
	var out []OperatorReport
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		out, err = reportsTx(ctx, tx, `($1='all' OR (r.status='open')=($1='open')) AND ($2='' OR r.space_id=$2)
			AND ($3::bigint=0 OR r.seq<$3::bigint) ORDER BY r.seq DESC LIMIT $4`, query.Status, query.SpaceID, query.Before, query.Limit)
		return err
	})
	return out, err
}

func (db *Database) SettleOperatorReport(ctx context.Context, reportID, status string) (*OperatorReport, error) {
	var out *OperatorReport
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = settleReportTx(ctx, tx, status, "operator", "", `r.id=$1`, reportID)
		return err
	})
	return out, err
}

func (db *Database) OperatorReportFile(ctx context.Context, reportID, fileID string) (*LibraryDownload, error) {
	var out *LibraryDownload
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = reportFileTx(ctx, tx, `r.id=$1 AND f.id=$2`, reportID, fileID)
		return err
	})
	return out, err
}

func reportsTx(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]OperatorReport, error) {
	rows, err := tx.QueryContext(ctx, spaceReportSelect+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, ids, index := []OperatorReport{}, []string{}, map[string]int{}
	for rows.Next() {
		item := OperatorReport{SpaceReport: SpaceReport{Files: []ReportFile{}}}
		var message []byte
		var reporter ReportPerson
		if err := rows.Scan(&item.Seq, &item.ID, &item.SpaceID, &item.ConversationID, &item.MessageID, &message,
			&item.Reported.UserID, &item.Reported.Username, &item.Reason, &item.Note, &item.Status, &item.SettledBy,
			&item.SettledByUserID, &item.SettledAt, &item.CreatedAt, &item.SpaceName, &item.Private,
			&reporter.UserID, &reporter.Username); err != nil {
			return nil, err
		}
		if message != nil {
			item.Message = &ReportedMessage{}
			if err := json.Unmarshal(message, item.Message); err != nil {
				return nil, err
			}
		}
		if reporter.UserID != "" {
			item.Reporter = &reporter
		}
		index[item.ID] = len(out)
		ids = append(ids, item.ID)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, fillReportFilesTx(ctx, tx, out, ids, index)
}

func fillReportFilesTx(ctx context.Context, tx *sql.Tx, reports []OperatorReport, ids []string, index map[string]int) error {
	rows, err := tx.QueryContext(ctx, `SELECT f.report_id,f.id,f.display_name,b.server_detected_mime_type,b.byte_size
		FROM space_report_files f JOIN library_blobs b ON b.id=f.blob_id WHERE f.report_id=ANY($1) ORDER BY f.report_id,f.id`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var reportID string
		var file ReportFile
		if err := rows.Scan(&reportID, &file.ID, &file.DisplayName, &file.MIMEType, &file.SizeBytes); err != nil {
			return err
		}
		report := &reports[index[reportID]]
		report.Files = append(report.Files, file)
	}
	return rows.Err()
}

func settleReportTx(ctx context.Context, tx *sql.Tx, status, settledBy, userID, where string, args ...any) (*OperatorReport, error) {
	if status != "actioned" && status != "dismissed" {
		return nil, ErrSpaceInvalid
	}
	var id, current string
	err := tx.QueryRowContext(ctx, `SELECT r.id,r.status FROM space_reports r WHERE `+where+` FOR UPDATE`, args...).Scan(&id, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if current != "open" {
		return nil, ErrSpaceConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_reports SET status=$2,settled_by=$3,settled_by_user_id=NULLIF($4,''),settled_at=now()
		WHERE id=$1`, id, status, settledBy, userID); err != nil {
		return nil, err
	}
	reports, err := reportsTx(ctx, tx, `r.id=$1`, id)
	if err != nil {
		return nil, err
	}
	return &reports[0], nil
}

func reportFileTx(ctx context.Context, tx *sql.Tx, where string, args ...any) (*LibraryDownload, error) {
	out := &LibraryDownload{}
	err := tx.QueryRowContext(ctx, `SELECT b.r2_object_key,f.display_name,b.server_detected_mime_type,b.byte_size,b.sha256
		FROM space_reports r JOIN space_report_files f ON f.report_id=r.id
		JOIN library_blobs b ON b.id=f.blob_id AND b.lifecycle_state='ready' WHERE `+where, args...).
		Scan(&out.ObjectKey, &out.Filename, &out.MIMEType, &out.ByteSize, &out.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return out, err
}
