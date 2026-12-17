package api

import (
	"strings"
	"testing"
)

func TestMCPReviewRedirects(t *testing.T) {
	for _, raw := range []string{"https://app.test/finish?original=ok", "http://localhost:8112/finish", "http://127.0.0.1:1234/finish", "http://[::1]:1234/finish"} {
		if mcpRedirectOrigin(raw) == "" {
			t.Errorf("rejected %s", raw)
		}
	}
	for _, raw := range []string{"", "//app.test", "javascript:alert(1)", "https:/finish", "misty://settings", "http://app.test", "http://localhost.invalid", "https://user:pwd@app.test", "http://localhost@remote.test", "https://app.test/#extra", "https://app.test?a=1&code=first", "https://app.test?st%61te=override", "https://app.test\\@other.test", "http://127.0.0.1.invalid/", "https://app.test/?error=denied"} {
		if mcpReturnURL(raw, "state", "code") != "" {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestMCPReviewScopesAndPKCE(t *testing.T) {
	const base = "https://api.test"
	if space, ok := mcpRequestSpace(base, base+"/spaces/space_123/mcp", ""); !ok || space != "space_123" {
		t.Error("missing space binding")
	}
	for _, raw := range []string{base + ".other/mcp", base + "/spaces/s2/mcp", base + "/spaces/../mcp", base + "/mcp?space=s1"} {
		if _, ok := mcpRequestSpace(base, raw, "s1"); ok {
			t.Errorf("accepted resource %s", raw)
		}
	}
	if hasMCPScope("", "mcp:read") || mcpScopes("mcp:write mcp:unknown") != "" || mcpScopes("mcp:read") != "mcp:read" || mcpScopes("mcp:write") != defaultMCPScopes {
		t.Error("scope validation")
	}
	if !validMCPChallenge(strings.Repeat("A", 43)) || validMCPChallenge(strings.Repeat("A", 42)) || validMCPChallenge(strings.Repeat("A", 42)+"?") {
		t.Error("S256 validation")
	}
}
