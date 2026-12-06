package projectrepo

import "encoding/binary"

const LiveMagic = "MSL1"

func LiveEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != LiveMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
