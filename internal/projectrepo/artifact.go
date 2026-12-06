package projectrepo

import "encoding/binary"

const (
	ArtifactMagic      = "MSA1"
	ArtifactMetaMagic  = "MSD1"
	ArtifactHeaderSize = 12
)

func ArtifactEpoch(header []byte) (uint64, bool) {
	if len(header) < ArtifactHeaderSize || string(header[:4]) != ArtifactMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(header[4:12]), true
}

func ArtifactMetaEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < ArtifactHeaderSize || string(sealed[:4]) != ArtifactMetaMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
