package projectrepo

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	UpdateDomain   = "misty.project.branch-update.v1"
	ApprovalDomain = "misty.project.approval.v1"

	HashSize          = sha256.Size
	MaxTargetBytes    = 256
	MaxPacksPerUpdate = 64
	MaxApprovals      = 32
	MaxIDBytes        = 128
)

var ErrMalformed = errors.New("malformed record")

type Approval struct {
	ProjectID    string
	TargetBranch string
	SourceBranch string
	SourceHash   []byte
	UserID       string
	DeviceID     string
	CreatedMS    uint64
	Signature    []byte
}

type Update struct {
	ProjectID    string
	Branch       string
	Seq          uint64
	Prev         []byte
	Target       []byte
	Packs        [][]byte
	SourceBranch string
	SourceHash   []byte
	UserID       string
	DeviceID     string
	CreatedMS    uint64
	Approvals    []Approval
	Signature    []byte
}

type writer struct{ buf []byte }

func (w *writer) bytes(value []byte) {
	w.buf = binary.BigEndian.AppendUint32(w.buf, uint32(len(value)))
	w.buf = append(w.buf, value...)
}

func (w *writer) str(value string) { w.bytes([]byte(value)) }

func (w *writer) u64(value uint64) { w.buf = binary.BigEndian.AppendUint64(w.buf, value) }

func (w *writer) count(n int) { w.buf = binary.BigEndian.AppendUint32(w.buf, uint32(n)) }

func (a Approval) SignedBytes() []byte {
	w := writer{}
	w.str(ApprovalDomain)
	w.str(a.ProjectID)
	w.str(a.TargetBranch)
	w.str(a.SourceBranch)
	w.bytes(a.SourceHash)
	w.str(a.UserID)
	w.str(a.DeviceID)
	w.u64(a.CreatedMS)
	return w.buf
}

func (u Update) SignedBytes() []byte {
	w := writer{}
	w.str(UpdateDomain)
	w.str(u.ProjectID)
	w.str(u.Branch)
	w.u64(u.Seq)
	w.bytes(u.Prev)
	w.bytes(u.Target)
	w.count(len(u.Packs))
	for _, pack := range u.Packs {
		w.bytes(pack)
	}
	w.str(u.SourceBranch)
	w.bytes(u.SourceHash)
	w.str(u.UserID)
	w.str(u.DeviceID)
	w.u64(u.CreatedMS)
	w.count(len(u.Approvals))
	for _, approval := range u.Approvals {
		w.bytes(approval.SignedBytes())
		w.bytes(approval.Signature)
	}
	return w.buf
}

func (u Update) Hash() []byte {
	sum := sha256.Sum256(u.SignedBytes())
	return sum[:]
}

func (u Update) WellFormed() error {
	switch {
	case !validID(u.ProjectID), !validID(u.UserID), !validID(u.DeviceID):
		return fmt.Errorf("%w: ids", ErrMalformed)
	case u.Seq == 0:
		return fmt.Errorf("%w: sequence", ErrMalformed)
	case u.Seq == 1 && len(u.Prev) != 0, u.Seq > 1 && len(u.Prev) != HashSize:
		return fmt.Errorf("%w: previous update", ErrMalformed)
	case len(u.Target) == 0 || len(u.Target) > MaxTargetBytes:
		return fmt.Errorf("%w: target", ErrMalformed)
	case !validTarget(u.Target):
		return fmt.Errorf("%w: target", ErrMalformed)
	case len(u.Packs) > MaxPacksPerUpdate, len(u.Approvals) > MaxApprovals:
		return fmt.Errorf("%w: too many entries", ErrMalformed)
	case len(u.Signature) != ed25519.SignatureSize:
		return fmt.Errorf("%w: signature", ErrMalformed)
	case !ValidBranchName(u.Branch):
		return fmt.Errorf("%w: branch", ErrMalformed)
	case (u.SourceBranch == "") != (len(u.SourceHash) == 0):
		return fmt.Errorf("%w: source", ErrMalformed)
	case u.SourceBranch != "" && (!ValidBranchName(u.SourceBranch) || len(u.SourceHash) != HashSize || u.SourceBranch == u.Branch):
		return fmt.Errorf("%w: source", ErrMalformed)
	}
	seen := map[string]bool{}
	for _, pack := range u.Packs {
		if len(pack) != HashSize || seen[string(pack)] {
			return fmt.Errorf("%w: pack", ErrMalformed)
		}
		seen[string(pack)] = true
	}
	for _, approval := range u.Approvals {
		if approval.ProjectID != u.ProjectID || approval.TargetBranch != u.Branch ||
			approval.SourceBranch != u.SourceBranch || string(approval.SourceHash) != string(u.SourceHash) ||
			!validID(approval.UserID) || !validID(approval.DeviceID) || len(approval.Signature) != ed25519.SignatureSize {
			return fmt.Errorf("%w: approval", ErrMalformed)
		}
	}
	return nil
}

func Verify(publicKey, message, signature []byte) bool {
	return len(publicKey) == ed25519.PublicKeySize && len(signature) == ed25519.SignatureSize &&
		ed25519.Verify(ed25519.PublicKey(publicKey), message, signature)
}

func validID(value string) bool {
	if value == "" || len(value) > MaxIDBytes {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func validTarget(target []byte) bool {
	_, ok := TargetEpoch(target)
	return ok
}
