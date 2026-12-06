package projectrepo

import "encoding/binary"

const SnapshotMagic = "MSS1"

func SnapshotEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != SnapshotMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
