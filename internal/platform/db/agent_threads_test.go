package db

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestAgentBodiesAreJSONWithinTheirLimit(t *testing.T) {
	for _, good := range []string{`{"text":"hello"}`, `"hello"`, `[1,2]`, `0`} {
		if body, err := cleanAgentBody(json.RawMessage(good), 64); err != nil || string(body) != good {
			t.Fatalf("cleanAgentBody(%s) = %s, %v", good, body, err)
		}
	}
	for name, bad := range map[string]string{
		"nothing":  ``,
		"null":     `null`,
		"not JSON": `hello, in the clear`,
		"cut":      `{"text":"hel`,
		"too big":  `"` + strings.Repeat("x", 100) + `"`,
	} {
		if _, err := cleanAgentBody(json.RawMessage(bad), 64); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("%s = %v, want ErrSpaceInvalid", name, err)
		}
	}
}

func TestAgentTitlesAreOneLineOfPlainText(t *testing.T) {
	if title, err := cleanAgentTitle(nil); err != nil || title != nil {
		t.Fatalf("no title = %v, %v", title, err)
	}
	for raw, want := range map[string]string{"  Pricing audit ": "Pricing audit", strings.Repeat("é", MaxAgentTitleRunes): strings.Repeat("é", MaxAgentTitleRunes)} {
		if title, err := cleanAgentTitle(&raw); err != nil || title == nil || *title != want {
			t.Fatalf("cleanAgentTitle(%q) = %v, %v", raw, title, err)
		}
	}
	blank := "   "
	if title, err := cleanAgentTitle(&blank); err != nil || title != nil {
		t.Fatalf("a blank title = %v, %v", title, err)
	}
	for _, bad := range []string{strings.Repeat("x", MaxAgentTitleRunes+1), "two\nlines", "bell\a", "\xff"} {
		if _, err := cleanAgentTitle(&bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("cleanAgentTitle(%q) = %v", bad, err)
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
