package app

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestMCPDesktopConsent(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	other := s.Person("sel")
	desktop := signInWithKey(t, s, ana)
	space := ana.Space("Review")
	separate := ana.Space("Private")
	browser := s.Anonymous()
	browser.Key = nil
	const redirect = "http://127.0.0.1:5162/callback?nonce=original"
	verifier := strings.Repeat("x", 50)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	scopedResource := "https://api.misty.test/spaces/" + space + "/mcp"
	challengeHeader := browser.Do("POST", "/spaces/"+space+"/mcp", map[string]any{}).Want(401).Header().Get("WWW-Authenticate")
	if !strings.Contains(challengeHeader, "/.well-known/oauth-protected-resource/spaces/"+space+"/mcp") {
		t.Fatal("discovery lost Space")
	}
	metadata := browser.Do("GET", "/.well-known/oauth-protected-resource/spaces/"+space+"/mcp", nil).Want(200).Map()
	if metadata["resource"] != scopedResource {
		t.Fatal("incorrect protected resource")
	}
	const review = "/v1/me/mcp/review"
	const connections = "/v1/me/mcp/connections"
	const revoke = "/v1/me/mcp/revoke"
	const both = "mcp:read mcp:write"
	register := func(scope string) string {
		app := browser.Do("POST", "/oauth/register", map[string]any{"client_name": "Test <agent>", "redirect_uris": []string{redirect}, "scope": scope}).Want(201).Map()
		return app["client_id"].(string)
	}
	client := register(both)
	query := url.Values{"client_id": {client}, "response_type": {"code"}, "redirect_uri": {redirect}, "state": {"opaque + & state"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {both}}
	bridge := func() (string, string) {
		page := browser.Do("GET", "/oauth/authorize?"+query.Encode(), nil).Want(200)
		html := page.Body.String()
		code := regexp.MustCompile(`<code>([A-Z2-7-]+)</code>`).FindStringSubmatch(html)
		secret := regexp.MustCompile(`finish:\s*"([A-Za-z0-9_-]+)"`).FindStringSubmatch(html)
		if len(code) != 2 || len(secret) != 2 || !strings.Contains(html, `href="misty://connect-agent"`) || strings.Contains(html, "Test <agent>") || strings.Contains(html, challenge) || page.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("invalid bridge")
		}
		return strings.ReplaceAll(code[1], "-", ""), secret[1]
	}
	finish := func(secret string, status int) string {
		res := browser.Do("POST", "/oauth/finish", map[string]string{"finish": secret}).Want(status)
		if status != 200 {
			return ""
		}
		u, err := url.Parse(res.Map()["redirect_uri"].(string))
		if err != nil || u.Host != "127.0.0.1:5162" || u.Query().Get("state") != query.Get("state") || u.Query().Get("nonce") != "original" {
			t.Fatal("callback changed")
		}
		if u.Query().Get("error") == "access_denied" {
			return "denied"
		}
		return u.Query().Get("code")
	}
	lookup := func(code string) string {
		body := map[string]string{"decision": "lookup", "code": code}
		browser.Do("POST", review, body).Want(401)
		res := desktop.Do("POST", review, body).Want(200).Map()
		if res["origin"] != "http://127.0.0.1:5162" || res["scope"] != query.Get("scope") || res["redirect_uri"] != nil || res["code"] != nil {
			t.Fatal("invalid review details")
		}
		return res["id"].(string)
	}
	code, secret := bridge()
	finish(secret, 409)
	id := lookup(code)
	decision := map[string]string{"id": id, "code": code, "scope": "mcp:read", "space_id": space}
	desktop.Do("POST", review, decision).Want(400)
	decision["decision"] = "approve"
	other.Do("POST", review, decision).Want(403)
	desktop.Do("POST", review, decision).Want(200)
	desktop.Do("POST", review, decision).Want(403)
	authCode := finish(secret, 200)
	finish(secret, 400)
	body := map[string]string{"grant_type": "authorization_code", "client_id": client, "code": authCode, "redirect_uri": redirect, "code_verifier": strings.Repeat("z", 50)}
	browser.Do("POST", "/oauth/token", body).Want(400)
	body["code_verifier"] = verifier
	body["resource"] = scopedResource
	browser.Do("POST", "/oauth/token", body).Want(400)
	body["resource"] = "https://api.misty.test/mcp"
	token := browser.Do("POST", "/oauth/token", body).Want(200).Map()
	browser.Do("POST", "/oauth/token", body).Want(400)
	if token["scope"] != "mcp:read" {
		t.Fatal("scope escalation")
	}
	auth := apitest.Header{"Authorization": "Bearer " + token["access_token"].(string)}
	list := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}
	tools := browser.Do("POST", "/mcp", list, auth).Want(200).Body.String()
	if strings.Contains(tools, "post_message") || strings.Contains(tools, "create_task") || !strings.Contains(tools, "read_note") {
		t.Fatal("read-only tools")
	}
	browser.Do("POST", "/spaces/"+separate+"/mcp", list, auth).Want(403)
	for _, test := range []struct {
		name, space string
		fail        bool
	}{{"list_channels", space, false}, {"list_channels", separate, true}, {"create_task", space, true}} {
		res := browser.Do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": test.name, "arguments": map[string]string{"space_id": test.space}}}, auth).Want(200)
		if strings.Contains(res.Body.String(), `"isError":true`) != test.fail {
			t.Fatalf("unexpected tool result for %s", test.name)
		}
	}
	for _, test := range []struct {
		space string
		fail  bool
	}{{space, false}, {separate, true}} {
		note, err := s.Database.CreateSpaceNote(t.Context(), ana.ID, test.space, "Scope check")
		if err != nil {
			t.Fatal(err)
		}
		res := browser.Do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "read_note", "arguments": map[string]string{"note_id": note.ID}}}, auth).Want(200)
		if strings.Contains(res.Body.String(), `"isError":true`) != test.fail || strings.Contains(res.Body.String(), "Scope check") == test.fail {
			t.Fatal("note grant mismatch")
		}
	}
	var grants []map[string]any
	desktop.Do("GET", connections, nil).Want(200).Decode(&grants)
	if len(grants) != 1 || grants[0]["id"] != id || grants[0]["space_id"] != space {
		t.Fatal("missing connection")
	}
	other.Do("POST", revoke, map[string]string{"id": id}).Want(200)
	browser.Do("POST", "/mcp", list, auth).Want(200)
	refresh := map[string]string{"grant_type": "refresh_token", "client_id": client, "refresh_token": token["refresh_token"].(string)}
	rotated := browser.Do("POST", "/oauth/token", refresh).Want(200).Map()
	browser.Do("POST", "/oauth/token", refresh).Want(400)
	refresh["refresh_token"] = rotated["refresh_token"].(string)
	desktop.Do("POST", revoke, map[string]string{"id": id}).Want(200)
	browser.Do("POST", "/mcp", list, auth).Want(401)
	browser.Do("POST", "/mcp", list, apitest.Header{"Authorization": "Bearer " + rotated["access_token"].(string)}).Want(401)
	browser.Do("POST", "/oauth/token", refresh).Want(400)

	query.Set("client_id", register("mcp:read"))
	browser.Do("GET", "/oauth/authorize?"+query.Encode(), nil).Want(400)
	query.Set("scope", "mcp:read")
	query.Set("resource", scopedResource)
	code, secret = bridge()
	id = lookup(code)
	decision["id"], decision["code"], decision["scope"] = id, code, both
	desktop.Do("POST", review, decision).Want(403)
	decision["scope"], decision["space_id"] = "mcp:read", separate
	desktop.Do("POST", review, decision).Want(403)
	decision["decision"] = "deny"
	desktop.Do("POST", review, decision).Want(200)
	if finish(secret, 200) != "denied" {
		t.Fatal("denial not returned")
	}
	finish(secret, 400)
	// The explicit read-only client can complete a scoped grant. The same
	// bearer must not turn into a root grant or a grant on a second Space.
	code, secret = bridge()
	id = lookup(code)
	decision["id"], decision["code"], decision["space_id"], decision["decision"] = id, code, space, "approve"
	desktop.Do("POST", review, decision).Want(200)
	body["client_id"], body["code"], body["resource"] = query.Get("client_id"), finish(secret, 200), scopedResource
	scoped := browser.Do("POST", "/oauth/token", body).Want(200).Map()
	scopedAuth := apitest.Header{"Authorization": "Bearer " + scoped["access_token"].(string)}
	browser.Do("POST", "/mcp", list, scopedAuth).Want(401)
	browser.Do("POST", "/spaces/"+separate+"/mcp", list, scopedAuth).Want(401)
	browser.Do("POST", "/spaces/"+space+"/mcp", list, scopedAuth).Want(200)
	refresh["client_id"], refresh["refresh_token"], refresh["resource"] = query.Get("client_id"), scoped["refresh_token"].(string), "https://api.misty.test/mcp"
	browser.Do("POST", "/oauth/token", refresh).Want(400)
	refresh["resource"] = scopedResource
	browser.Do("POST", "/oauth/token", refresh).Want(200)
	desktop.Do("POST", revoke, map[string]string{"id": id}).Want(200)
	desktop.Do("POST", "/oauth/authorize", query.Encode(), apitest.Header{"Content-Type": "application/x-www-form-urlencoded"}).Want(400)
}
