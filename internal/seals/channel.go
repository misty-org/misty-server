package seals

import "encoding/binary"

const ChannelMagic = "MSC1"

func ChannelEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != ChannelMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
