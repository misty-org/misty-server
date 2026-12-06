package db

import (
	"bytes"
	"context"
	"database/sql"

	"github.com/misty-org/misty-server/internal/projectrepo"
)

type ProjectApproval struct {
	UserID    string `json:"user_id"`
	DeviceID  string `json:"device_id"`
	Record    []byte `json:"record"`
	Signature []byte `json:"signature"`
}

func (db *Database) AddProjectApproval(ctx context.Context, actorID, projectID string, record, signature []byte) error {
	approval, ok := projectrepo.DecodeApproval(record, signature)
	if !ok || approval.ProjectID != projectID || approval.UserID != actorID || approval.TargetBranch != projectrepo.MainBranch ||
		approval.SourceBranch == projectrepo.MainBranch || !projectrepo.ValidBranchName(approval.SourceBranch) || len(approval.SourceHash) != 32 {
		return projectrepo.ErrMalformed
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, actorID); err != nil {
			return err
		}
		signer, err := db.signerTx(ctx, tx, projectID, actorID, approval.DeviceID, projectrepo.Rules{}, false)
		if err != nil {
			return err
		}
		if !signer.Member {
			return ErrProjectNotFound
		}
		if !signer.Usable || !signer.CanReview {
			return projectrepo.ErrDeviceRefused
		}
		if !projectrepo.Verify(signer.PublicKey, approval.SignedBytes(), signature) {
			return projectrepo.ErrBadSignature
		}
		source, err := branchStateTx(ctx, tx, projectID, approval.SourceBranch, false)
		if err != nil {
			return err
		}
		if !source.Exists || !bytes.Equal(source.HeadHash, approval.SourceHash) {
			return projectrepo.ErrSourceStale
		}
		if source.OwnerUserID == actorID {
			return projectrepo.ErrBranchForbidden
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO project_branch_approvals(project_id,source_branch,source_hash,user_id,device_id,record,signature)
			VALUES($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (project_id,source_branch,source_hash,user_id) DO UPDATE SET device_id=excluded.device_id,record=excluded.record,signature=excluded.signature,created_at=now()`,
			projectID, approval.SourceBranch, approval.SourceHash, actorID, approval.DeviceID, record, signature)
		return err
	})
}

func (db *Database) ProjectApprovals(ctx context.Context, actorID, projectID, branch string) ([]ProjectApproval, error) {
	approvals := []ProjectApproval{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		source, err := branchStateTx(ctx, tx, projectID, branch, false)
		if err != nil || !source.Exists {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.user_id,a.device_id,a.record,a.signature FROM project_branch_approvals a
			JOIN project_members m ON m.project_id=a.project_id AND m.user_id=a.user_id
			WHERE a.project_id=$1 AND a.source_branch=$2 AND a.source_hash=$3 ORDER BY a.created_at LIMIT 100`,
			projectID, branch, source.HeadHash)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var approval ProjectApproval
			if err := rows.Scan(&approval.UserID, &approval.DeviceID, &approval.Record, &approval.Signature); err != nil {
				return err
			}
			approvals = append(approvals, approval)
		}
		return rows.Err()
	})
	return approvals, err
}
