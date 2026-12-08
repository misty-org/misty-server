package db

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
)

func sealedForChannel(epoch uint64, body string) []byte {
	out := append([]byte("MSC1"), make([]byte, 8)...)
	binary.BigEndian.PutUint64(out[4:12], epoch)
	return append(out, body...)
}

func TestChannelSealedEpochChecksTheMagicTheEpochAndTheSize(t *testing.T) {
	if epoch, err := ChannelSealedEpoch(4, sealedForChannel(4, "hello"), 64); err != nil || epoch != 4 {
		t.Fatalf("a sealed body = %d, %v", epoch, err)
	}
	for name, attempt := range map[string]struct {
		epoch  int64
		sealed []byte
		limit  int
	}{
		"plain text":           {0, []byte("hello, in the clear"), 64},
		"another label":        {0, append([]byte("MSM1"), make([]byte, 8)...), 64},
		"a different epoch":    {3, sealedForChannel(4, "hello"), 64},
		"a negative epoch":     {-1, sealedForChannel(0, "hello"), 64},
		"too big":              {0, sealedForChannel(0, strings.Repeat("x", 100)), 64},
		"no bytes":             {0, nil, 64},
		"a header cut in half": {0, []byte("MSC1\x00\x00\x00"), 64},
	} {
		if _, err := ChannelSealedEpoch(attempt.epoch, attempt.sealed, attempt.limit); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("%s = %v, want ErrSpaceInvalid", name, err)
		}
	}
}

func TestAgentNoncesAreRequiredAndExact(t *testing.T) {
	if nonce, err := cleanAgentNonce("nonce-1"); err != nil || nonce != "nonce-1" {
		t.Fatalf("a nonce = %q, %v", nonce, err)
	}
	for _, bad := range []string{"", " padded", "padded ", strings.Repeat("n", 129)} {
		if _, err := cleanAgentNonce(bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("cleanAgentNonce(%q) = %v", bad, err)
		}
	}
}

func TestAConnectionNamesTheServerThatHoldsIt(t *testing.T) {
	if got := AgentConnectionInstance("abc123.def456"); got != "abc123" {
		t.Fatalf("instance = %q", got)
	}
	if got := AgentConnectionInstance("no-instance"); got != "" {
		t.Fatalf("a connection without an instance = %q", got)
	}
	if got := AgentRealtimeInstanceLock("abc123"); got != "misty-realtime:abc123" {
		t.Fatalf("lock = %q", got)
	}
}

func TestRemovedReadersAreTheOnesWhoLostTheThread(t *testing.T) {
	got := removedReaders([]string{"ana", "bo", "cy"}, []string{"bo"})
	if !slices.Equal(got, []string{"ana", "cy"}) {
		t.Fatalf("removed = %v", got)
	}
	if got := removedReaders([]string{"ana"}, []string{"ana", "bo"}); len(got) != 0 {
		t.Fatalf("nobody lost it, got %v", got)
	}
}

func TestThreadMembersStartWithTheMaker(t *testing.T) {
	members, err := cleanThreadMembers("maker", []string{"ana", "maker", "ana", "bo"})
	if err != nil || !slices.Equal(members, []string{"maker", "ana", "bo"}) {
		t.Fatalf("members = %v, %v", members, err)
	}
	if _, err := cleanThreadMembers("maker", []string{" "}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a blank member = %v", err)
	}
	many := make([]string, MaxAgentThreadMembers)
	for index := range many {
		many[index] = strings.Repeat("u", index+1)
	}
	if _, err := cleanThreadMembers("maker", many); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("too many members = %v", err)
	}
}
