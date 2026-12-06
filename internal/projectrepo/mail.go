package projectrepo

import "encoding/binary"

const MailMagic = "MSM1"

func MailEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != MailMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
