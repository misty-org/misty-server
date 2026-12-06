package projectrepo

import "encoding/binary"

const (
	PackMagic      = "MSTYPK1\x00"
	RefMagic       = "MSR1"
	PackHeaderSize = 16
)

func PackEpoch(header []byte) (uint64, bool) {
	if len(header) < PackHeaderSize || string(header[:8]) != PackMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(header[8:16]), true
}

func TargetEpoch(target []byte) (uint64, bool) {
	if len(target) < 12 || string(target[:4]) != RefMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(target[4:12]), true
}
