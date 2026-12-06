package projectrepo

import "encoding/binary"

const RoomMagic = "MSY1"

func RoomEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != RoomMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
