package db

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"

	"github.com/misty-org/misty-server/internal/projectrepo"
	"github.com/misty-org/misty-server/internal/spaces"
)

const (
	MaxProjectPackBytes  = int64(2 << 30)
	maxRepoLogPage       = 500
	projectPackKeyPrefix = "projects/"
)

var (
	ErrProjectNotFound = errors.New("project not found")
	ErrPackExists      = errors.New("pack already stored")
)

type ProjectPack struct {
	ID        string `json:"id"`
	Seq       int64  `json:"seq"`
	Size      int64  `json:"size"`
	ObjectKey string `json:"-"`
}

type ProjectBranchUpdate struct {
	LogSeq    int64  `json:"log_seq"`
	Branch    string `json:"branch"`
	BranchSeq int64  `json:"branch_seq"`
	Record    []byte `json:"record"`
	Signature []byte `json:"signature"`
}

type ProjectBranch struct {
	Name     string `json:"name"`
	OwnerID  string `json:"owner_id"`
	HeadHash []byte `json:"head_hash"`
	Seq      int64  `json:"seq"`
}

type projectMember struct {
	spaceID  string
	role     string
	username string
	access   *memberAccess
}

func ProjectPackObjectKey(projectID, packID string) string {
	return projectPackKeyPrefix + projectID + "/packs/" + packID
}

func projectMemberTx(ctx context.Context, tx *sql.Tx, projectID, userID string) (*projectMember, error) {
	member := &projectMember{}
	err := tx.QueryRowContext(ctx, `SELECT m.space_id,m.role,u.username FROM project_members m
		JOIN space_projects p ON p.id=m.project_id AND p.archived_at IS NULL
		JOIN users u ON u.id=m.user_id
		WHERE m.project_id=$1 AND m.user_id=$2`, projectID, userID).Scan(&member.spaceID, &member.role, &member.username)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	access, err := memberAccessTx(ctx, tx, member.spaceID, userID)
	if errors.Is(err, ErrSpaceForbidden) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	member.access = access
	return member, nil
}

func (m *projectMember) moderates() bool {
	return m.role == "admin" || m.access.owner || m.access.base.Has(spaces.PermissionAdministrator) ||
		m.access.base.Has(spaces.PermissionTasksManage)
}

func deviceKeyTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) ([]byte, bool, error) {
	var endpoint string
	var confirmed bool
	err := tx.QueryRowContext(ctx, `SELECT endpoint_id, confirmed_at IS NOT NULL FROM account_devices
		WHERE user_id=$1 AND device_id=$2`, userID, deviceID).Scan(&endpoint, &confirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	key, err := hex.DecodeString(endpoint)
	if err != nil {
		return nil, false, nil
	}
	return key, confirmed, nil
}

func (db *Database) signerTx(ctx context.Context, tx *sql.Tx, projectID, userID, deviceID string, rules projectrepo.Rules, membersMayMerge bool) (projectrepo.Signer, error) {
	signer := projectrepo.Signer{UserID: userID}
	key, confirmed, err := deviceKeyTx(ctx, tx, userID, deviceID)
	if err != nil {
		return signer, err
	}
	signer.PublicKey, signer.Usable = key, key != nil && confirmed
	member, err := projectMemberTx(ctx, tx, projectID, userID)
	if errors.Is(err, ErrProjectNotFound) {
		return signer, nil
	}
	if err != nil {
		return signer, err
	}
	signer.Member, signer.Username, signer.CanReview = true, member.username, true
	signer.CanMerge = member.moderates() || membersMayMerge
	return signer, nil
}

func branchStateTx(ctx context.Context, tx *sql.Tx, projectID, branch string, lock bool) (projectrepo.BranchState, error) {
	state := projectrepo.BranchState{}
	if branch == "" {
		return state, nil
	}
	query := `SELECT COALESCE(owner_user_id,''),head_hash,seq FROM project_branches WHERE project_id=$1 AND branch=$2`
	if lock {
		query += ` FOR UPDATE`
	}
	var seq int64
	err := tx.QueryRowContext(ctx, query, projectID, branch).Scan(&state.OwnerUserID, &state.HeadHash, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	state.Exists, state.Seq = true, uint64(seq)
	return state, nil
}

func (db *Database) AcceptProjectBranchUpdate(ctx context.Context, actorID string, update projectrepo.Update) (int64, error) {
	if update.UserID != actorID {
		return 0, projectrepo.ErrDeviceRefused
	}
	if err := update.WellFormed(); err != nil {
		return 0, err
	}
	var logSeq int64
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, actorID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "project-repo:"+update.ProjectID); err != nil {
			return err
		}
		var rules projectrepo.Rules
		var membersMayMerge bool
		err := tx.QueryRowContext(ctx, `SELECT approvals_required,members_may_merge FROM project_rules WHERE project_id=$1`,
			update.ProjectID).Scan(&rules.ApprovalsRequired, &membersMayMerge)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProjectNotFound
		}
		if err != nil {
			return err
		}
		pusher, err := db.signerTx(ctx, tx, update.ProjectID, actorID, update.DeviceID, rules, membersMayMerge)
		if err != nil {
			return err
		}
		if !pusher.Member {
			return ErrProjectNotFound
		}
		branch, err := branchStateTx(ctx, tx, update.ProjectID, update.Branch, true)
		if err != nil {
			return err
		}
		source, err := branchStateTx(ctx, tx, update.ProjectID, update.SourceBranch, false)
		if err != nil {
			return err
		}
		approvers := map[string]projectrepo.Signer{}
		for _, approval := range update.Approvals {
			signer, err := db.signerTx(ctx, tx, update.ProjectID, approval.UserID, approval.DeviceID, rules, membersMayMerge)
			if err != nil {
				return err
			}
			approvers[projectrepo.SignerKey(approval.UserID, approval.DeviceID)] = signer
		}
		known := map[string]bool{}
		for _, pack := range update.Packs {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_repo_packs WHERE project_id=$1 AND pack_id=$2)`,
				update.ProjectID, hex.EncodeToString(pack)).Scan(&exists); err != nil {
				return err
			}
			known[string(pack)] = exists
		}
		epoch, _ := projectrepo.TargetEpoch(update.Target)
		if err := requireWritableEpochTx(ctx, tx, update.ProjectID, epoch); err != nil {
			return err
		}
		check := projectrepo.Check{Update: update, Pusher: pusher, Branch: branch, Source: source, Rules: rules,
			Approvers: approvers, KnownPacks: func(id []byte) bool { return known[string(id)] }}
		if err := check.Decide(); err != nil {
			return err
		}
		hash := update.Hash()
		owner := sql.NullString{String: actorID, Valid: update.Branch != projectrepo.MainBranch}
		if branch.Exists {
			if _, err := tx.ExecContext(ctx, `UPDATE project_branches SET head_hash=$3,seq=$4,updated_at=now()
				WHERE project_id=$1 AND branch=$2`, update.ProjectID, update.Branch, hash, int64(update.Seq)); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO project_branches(project_id,branch,owner_user_id,head_hash,seq)
			VALUES($1,$2,$3,$4,$5)`, update.ProjectID, update.Branch, owner, hash, int64(update.Seq)); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO project_repo_state(project_id) VALUES($1)
			ON CONFLICT(project_id) DO UPDATE SET next_update_seq=project_repo_state.next_update_seq+1
			RETURNING next_update_seq`, update.ProjectID).Scan(&logSeq); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO project_branch_updates(project_id,log_seq,branch,branch_seq,update_hash,record,signature,user_id,device_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, update.ProjectID, logSeq, update.Branch, int64(update.Seq), hash,
			update.SignedBytes(), update.Signature, actorID, update.DeviceID)
		return err
	})
	return logSeq, err
}

func (db *Database) RegisterProjectPack(ctx context.Context, actorID, deviceID, projectID, packID string, size int64, epoch uint64) (ProjectPack, error) {
	pack := ProjectPack{ID: packID, Size: size, ObjectKey: ProjectPackObjectKey(projectID, packID)}
	if size <= 0 || size > MaxProjectPackBytes {
		return pack, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, actorID); err != nil {
			return err
		}
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		key, confirmed, err := deviceKeyTx(ctx, tx, actorID, deviceID)
		if err != nil {
			return err
		}
		if key == nil || !confirmed {
			return projectrepo.ErrDeviceRefused
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "project-repo:"+projectID); err != nil {
			return err
		}
		if err := requireWritableEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_repo_packs WHERE project_id=$1 AND pack_id=$2)`,
			projectID, packID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrPackExists
		}
		if err := RequireStorageRoomTx(ctx, tx, actorID, member.spaceID, size); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_storage_usage(space_id,used_bytes) VALUES($1,$2)
			ON CONFLICT(space_id) DO UPDATE SET used_bytes=space_storage_usage.used_bytes+$2`, member.spaceID, size); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO project_repo_state(project_id,next_pack_seq,next_update_seq,byte_size)
			VALUES($1,2,0,$2)
			ON CONFLICT(project_id) DO UPDATE SET next_pack_seq=project_repo_state.next_pack_seq+1,
			byte_size=project_repo_state.byte_size+$2
			RETURNING next_pack_seq-1`, projectID, size).Scan(&pack.Seq); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO project_repo_packs(project_id,pack_id,seq,byte_size,object_key,uploaded_by_user_id,device_id)
			VALUES($1,$2,$3,$4,$5,$6,$7)`, projectID, packID, pack.Seq, size, pack.ObjectKey, actorID, deviceID)
		return err
	})
	return pack, err
}

func (db *Database) ProjectRepoLog(ctx context.Context, actorID, projectID string, sinceUpdate, sincePack int64) ([]ProjectBranchUpdate, []ProjectPack, []ProjectBranch, error) {
	updates, packs, branches := []ProjectBranchUpdate{}, []ProjectPack{}, []ProjectBranch{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT log_seq,branch,branch_seq,record,signature FROM project_branch_updates
			WHERE project_id=$1 AND log_seq>$2 ORDER BY log_seq LIMIT $3`, projectID, sinceUpdate, maxRepoLogPage)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item ProjectBranchUpdate
			if err := rows.Scan(&item.LogSeq, &item.Branch, &item.BranchSeq, &item.Record, &item.Signature); err != nil {
				rows.Close()
				return err
			}
			updates = append(updates, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT pack_id,seq,byte_size,object_key FROM project_repo_packs
			WHERE project_id=$1 AND seq>$2 ORDER BY seq LIMIT $3`, projectID, sincePack, maxRepoLogPage)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item ProjectPack
			if err := rows.Scan(&item.ID, &item.Seq, &item.Size, &item.ObjectKey); err != nil {
				rows.Close()
				return err
			}
			packs = append(packs, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT branch,COALESCE(owner_user_id,''),head_hash,seq FROM project_branches
			WHERE project_id=$1 ORDER BY branch`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item ProjectBranch
			if err := rows.Scan(&item.Name, &item.OwnerID, &item.HeadHash, &item.Seq); err != nil {
				return err
			}
			branches = append(branches, item)
		}
		return rows.Err()
	})
	return updates, packs, branches, err
}

func (db *Database) ProjectPackForMember(ctx context.Context, actorID, projectID, packID string) (ProjectPack, error) {
	pack := ProjectPack{ID: packID}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT seq,byte_size,object_key FROM project_repo_packs WHERE project_id=$1 AND pack_id=$2`,
			projectID, packID).Scan(&pack.Seq, &pack.Size, &pack.ObjectKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProjectNotFound
		}
		return err
	})
	return pack, err
}
