package projectrepo

import "encoding/binary"

const CommentMagic = "MSC1"

func CommentEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != CommentMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
