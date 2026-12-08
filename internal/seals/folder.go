package seals

import "encoding/binary"

const (
	FolderChunkMagic    = "MSF1"
	FolderManifestMagic = "MSN1"
)

func FolderChunkEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != FolderChunkMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}

func FolderManifestEpoch(sealed []byte) (uint64, bool) {
	if len(sealed) < 12 || string(sealed[:4]) != FolderManifestMagic {
		return 0, false
	}
	return binary.BigEndian.Uint64(sealed[4:12]), true
}
