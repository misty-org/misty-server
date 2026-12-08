package seals

import (
	"encoding/binary"
	"testing"
)

func channelSealed(epoch uint64, body string) []byte {
	out := append([]byte(ChannelMagic), make([]byte, 8)...)
	binary.BigEndian.PutUint64(out[4:12], epoch)
	return append(out, body...)
}

func TestChannelEpochReadsTheHeader(t *testing.T) {
	for _, epoch := range []uint64{0, 1, 7, 1 << 40} {
		got, ok := ChannelEpoch(channelSealed(epoch, "sealed bytes"))
		if !ok || got != epoch {
			t.Fatalf("ChannelEpoch(epoch %d) = %d, %v", epoch, got, ok)
		}
	}
	if got, ok := ChannelEpoch(channelSealed(3, "")); !ok || got != 3 {
		t.Fatalf("a bare header = %d, %v", got, ok)
	}
}

func TestChannelEpochRefusesOtherBytes(t *testing.T) {
	for name, sealed := range map[string][]byte{
		"nothing":        nil,
		"a short header": []byte("MSC1\x00\x00"),
		"plain text":     []byte("hello, this is not sealed"),
		"the mailbox":    append([]byte(MailMagic), make([]byte, 8)...),
		"an artifact":    append([]byte(ArtifactMagic), make([]byte, 8)...),
		"a room update":  append([]byte(RoomMagic), make([]byte, 8)...),
		"lower case":     append([]byte("msc1"), make([]byte, 8)...),
	} {
		if _, ok := ChannelEpoch(sealed); ok {
			t.Errorf("ChannelEpoch(%s) accepted it", name)
		}
	}
}
