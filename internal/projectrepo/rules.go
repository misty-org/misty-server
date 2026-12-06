package projectrepo

import (
	"bytes"
	"errors"
)

var (
	ErrBadSignature    = errors.New("signature does not verify")
	ErrDeviceRefused   = errors.New("device may not sign for this project")
	ErrNotMember       = errors.New("not a member of this project")
	ErrBranchForbidden = errors.New("branch belongs to someone else")
	ErrMainProtected   = errors.New("main needs a merge role")
	ErrApprovals       = errors.New("not enough approvals")
	ErrStale           = errors.New("branch moved since this update was made")
	ErrUnknownPack     = errors.New("update names a pack this project does not have")
	ErrSourceStale     = errors.New("merge source is not that branch's head")
)

type Rules struct {
	ApprovalsRequired int
}

type Signer struct {
	UserID    string
	Username  string
	PublicKey []byte
	Member    bool
	CanMerge  bool
	CanReview bool
	Usable    bool
}

type BranchState struct {
	Exists      bool
	OwnerUserID string
	HeadHash    []byte
	Seq         uint64
}

type Check struct {
	Update     Update
	Pusher     Signer
	Branch     BranchState
	Source     BranchState
	Rules      Rules
	Approvers  map[string]Signer
	KnownPacks func([]byte) bool
}

func (c Check) Decide() error {
	u := c.Update
	if err := u.WellFormed(); err != nil {
		return err
	}
	if !c.Pusher.Usable || c.Pusher.UserID != u.UserID {
		return ErrDeviceRefused
	}
	if !Verify(c.Pusher.PublicKey, u.SignedBytes(), u.Signature) {
		return ErrBadSignature
	}
	if !c.Pusher.Member {
		return ErrNotMember
	}
	if u.Branch == MainBranch {
		if err := c.decideMain(); err != nil {
			return err
		}
	} else {
		if c.Branch.Exists && c.Branch.OwnerUserID != u.UserID {
			return ErrBranchForbidden
		}
		if !c.Branch.Exists && BranchOwner(u.Branch) != c.Pusher.Username {
			return ErrBranchForbidden
		}
	}
	if c.Branch.Exists {
		if u.Seq != c.Branch.Seq+1 || !bytes.Equal(u.Prev, c.Branch.HeadHash) {
			return ErrStale
		}
	} else if u.Seq != 1 {
		return ErrStale
	}
	for _, pack := range u.Packs {
		if c.KnownPacks == nil || !c.KnownPacks(pack) {
			return ErrUnknownPack
		}
	}
	return nil
}

func (c Check) decideMain() error {
	u := c.Update
	if !c.Pusher.CanMerge {
		return ErrMainProtected
	}
	if c.Rules.ApprovalsRequired == 0 && u.SourceBranch == "" {
		return nil
	}
	if u.SourceBranch == "" || !c.Source.Exists || !bytes.Equal(c.Source.HeadHash, u.SourceHash) {
		return ErrSourceStale
	}
	counted := map[string]bool{}
	for _, approval := range u.Approvals {
		approver, ok := c.Approvers[SignerKey(approval.UserID, approval.DeviceID)]
		if !ok || !approver.Usable || !approver.Member || !approver.CanReview ||
			approver.UserID != approval.UserID || approval.UserID == u.UserID || approval.UserID == c.Source.OwnerUserID {
			continue
		}
		if !Verify(approver.PublicKey, approval.SignedBytes(), approval.Signature) {
			return ErrBadSignature
		}
		counted[approval.UserID] = true
	}
	if len(counted) < c.Rules.ApprovalsRequired {
		return ErrApprovals
	}
	return nil
}

func SignerKey(userID, deviceID string) string { return userID + "/" + deviceID }
