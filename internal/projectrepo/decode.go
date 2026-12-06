package projectrepo

import "encoding/binary"

const MaxRecordBytes = 65536

type reader struct {
	buf []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || len(r.buf) < n {
		r.bad = true
		return nil
	}
	out := r.buf[:n]
	r.buf = r.buf[n:]
	return out
}

func (r *reader) u32() int {
	raw := r.take(4)
	if raw == nil {
		return -1
	}
	return int(binary.BigEndian.Uint32(raw))
}

func (r *reader) bytes() []byte {
	n := r.u32()
	if n > MaxRecordBytes {
		r.bad = true
		return nil
	}
	return append([]byte(nil), r.take(n)...)
}

func (r *reader) str() string { return string(r.bytes()) }

func (r *reader) u64() uint64 {
	raw := r.take(8)
	if raw == nil {
		return 0
	}
	return binary.BigEndian.Uint64(raw)
}

func (r *reader) count(limit int) int {
	n := r.u32()
	if n > limit {
		r.bad = true
		return 0
	}
	return n
}

func DecodeApproval(raw, signature []byte) (Approval, bool) {
	return decodeApproval(raw, signature)
}

func decodeApproval(raw, signature []byte) (Approval, bool) {
	r := reader{buf: raw}
	if r.str() != ApprovalDomain {
		return Approval{}, false
	}
	a := Approval{ProjectID: r.str(), TargetBranch: r.str(), SourceBranch: r.str(), SourceHash: r.bytes(),
		UserID: r.str(), DeviceID: r.str(), CreatedMS: r.u64(), Signature: signature}
	return a, !r.bad && len(r.buf) == 0
}

func DecodeUpdate(record, signature []byte) (Update, error) {
	if len(record) > MaxRecordBytes {
		return Update{}, ErrMalformed
	}
	r := reader{buf: record}
	if r.str() != UpdateDomain {
		return Update{}, ErrMalformed
	}
	u := Update{ProjectID: r.str(), Branch: r.str(), Seq: r.u64(), Prev: r.bytes(), Target: r.bytes()}
	for i, n := 0, r.count(MaxPacksPerUpdate); i < n; i++ {
		u.Packs = append(u.Packs, r.bytes())
	}
	u.SourceBranch, u.SourceHash, u.UserID, u.DeviceID, u.CreatedMS = r.str(), r.bytes(), r.str(), r.str(), r.u64()
	for i, n := 0, r.count(MaxApprovals); i < n; i++ {
		approval, ok := decodeApproval(r.bytes(), r.bytes())
		if !ok {
			return Update{}, ErrMalformed
		}
		u.Approvals = append(u.Approvals, approval)
	}
	if r.bad || len(r.buf) != 0 {
		return Update{}, ErrMalformed
	}
	if len(u.Prev) == 0 {
		u.Prev = nil
	}
	if len(u.SourceHash) == 0 {
		u.SourceHash = nil
	}
	u.Signature = append([]byte(nil), signature...)
	if string(u.SignedBytes()) != string(record) {
		return Update{}, ErrMalformed
	}
	return u, u.WellFormed()
}
