package seals

import "encoding/binary"

const BlobMagic = "MSL1"

func BlobEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != BlobMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
