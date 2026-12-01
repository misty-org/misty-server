package spaces_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/spaces"
)

func TestIntegrationTokensAreRecognizable(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		token, hash, err := spaces.NewIntegrationToken()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(token, "misty_int_") || len(token) != len("misty_int_")+43 || !spaces.ValidIntegrationToken(token) {
			t.Fatalf("token %q", token)
		}
		if hash != spaces.HashIntegrationToken(token) || len(hash) != 64 || strings.Contains(hash, token) {
			t.Fatalf("hash %q", hash)
		}
		seen[token] = true
	}
	if len(seen) != 100 {
		t.Fatal("tokens repeat")
	}
	if spaces.ValidIntegrationToken("misty_int_short") || spaces.ValidIntegrationToken("misty_int_"+strings.Repeat("-", 43)) {
		t.Fatal("a malformed token passed")
	}
	id, err := spaces.NewIntegrationID()
	if err != nil || !spaces.ValidIntegrationID(id) {
		t.Fatalf("NewIntegrationID() = %q, %v", id, err)
	}
}

func TestIntegrationInputRules(t *testing.T) {
	if access, err := spaces.NormalizeIntegrationAccess([]string{"rooms.write", "rooms.read", "rooms.write"}); err != nil ||
		len(access) != 2 || access[0] != "rooms.read" {
		t.Fatalf("NormalizeIntegrationAccess() = %v, %v", access, err)
	}
	for _, bad := range [][]string{nil, {}, {"administrator"}, {"rooms.read", "integrations.manage"}, {"roles.manage"}} {
		if _, err := spaces.NormalizeIntegrationAccess(bad); err == nil {
			t.Fatalf("access %v accepted", bad)
		}
	}
	if _, err := spaces.NormalizeIntegrationKeyPrefix(strings.Repeat("k", 257)); err == nil {
		t.Fatal("a 257 byte key prefix passed")
	}
	if _, err := spaces.NormalizeIntegrationKeyPrefix("app:\x01"); err == nil {
		t.Fatal("a key prefix with a control character passed")
	}
	if avatar, err := spaces.NormalizeIntegrationAvatar(nil); err != nil || string(avatar) != "{}" {
		t.Fatalf("empty avatar = %s, %v", avatar, err)
	}
	if _, err := spaces.NormalizeIntegrationAvatar(json.RawMessage(`{"nested":{"a":1}}`)); err == nil {
		t.Fatal("a nested avatar passed")
	}
	if _, err := spaces.NormalizeIntegrationName(" "); err == nil {
		t.Fatal("an empty name passed")
	}
}
