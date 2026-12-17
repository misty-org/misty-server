package api

import (
	_ "embed"
	"encoding/base64"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

var mcpSpace = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var mcpReviewCode = regexp.MustCompile(`^[A-Z2-7]{12}$`)

// Use the same destination rules as T3 ConnectAgentSurface. The origin
// displayed for consent and the eventual registered callback must agree.
func mcpRedirectOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || strings.ContainsAny(raw, "#\\\r\n\t ") || strings.Contains(u.Host, "%") {
		return ""
	}
	for _, c := range u.Host {
		if c > 127 {
			return ""
		}
	}
	h := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1")) {
		return ""
	}
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil || values.Has("code") || values.Has("state") || values.Has("error") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func mcpScopes(raw string) string {
	write := false
	if len(strings.Fields(raw)) == 0 {
		return ""
	}
	for _, s := range strings.Fields(raw) {
		switch s {
		case "mcp:read":
		case "mcp:write":
			write = true
		default:
			return ""
		}
	}
	if write {
		return defaultMCPScopes
	}
	return "mcp:read"
}

func mcpRequestSpace(base, resource, space string) (string, bool) {
	if resource != "" && resource != base+"/mcp" {
		id, ok := strings.CutPrefix(resource, base+"/spaces/")
		if !ok {
			return "", false
		}
		id, ok = strings.CutSuffix(id, "/mcp")
		if !ok || !mcpSpace.MatchString(id) || (space != "" && space != id) {
			return "", false
		}
		space = id
	}
	return space, space == "" || mcpSpace.MatchString(space)
}

func validMCPChallenge(raw string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	return len(raw) == 43 && err == nil && len(b) == 32
}

func mcpProblem(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// No desktop tokens or OAuth parameters cross the custom scheme. The
// browser retains its own separate, single-use finish secret in memory.
//
//go:generate cp ../../../../misty-ui/src/patterns/ConnectAgentBrowser.gohtml mcp_review.gohtml
//go:embed mcp_review.gohtml
var mcpBridgeHTML string

var mcpBridge = template.Must(template.New("connect").Parse(mcpBridgeHTML))

func (s *MCPOAuthService) startReview(w http.ResponseWriter, r *http.Request, req db.OAuthAuthCode, state, name string) {
	nonce, err := security.GenerateSecureToken()
	if err != nil {
		mcpProblem(w, 500, "server_error")
		return
	}
	code, finish, err := s.database.BeginMCPReview(r.Context(), req, state)
	if err != nil {
		mcpProblem(w, 500, "server_error")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	_ = mcpBridge.Execute(w, map[string]string{"Nonce": nonce, "Name": name, "Origin": mcpRedirectOrigin(req.RedirectURI), "Code": code[:4] + "-" + code[4:8] + "-" + code[8:], "Finish": finish})
}

func mcpReturnURL(uri, state, code string) string {
	if mcpRedirectOrigin(uri) == "" {
		return ""
	}
	u, _ := url.Parse(uri)
	q := u.Query()
	if state != "" {
		q.Set("state", state)
	}
	if code == "" {
		q.Set("error", "access_denied")
	} else {
		q.Set("code", code)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *MCPOAuthService) FinishReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Finish string `json:"finish"`
	}
	if decodeJSONUpTo(w, r, &body, 1024) != nil {
		return
	}
	if len(body.Finish) < 32 {
		mcpProblem(w, 400, "invalid_request")
		return
	}
	result, err := s.database.FinishMCPReview(r.Context(), body.Finish)
	if errors.Is(err, db.ErrMCPAwaitingReview) {
		mcpProblem(w, 409, "authorization_pending")
		return
	}
	target := mcpReturnURL(result.RedirectURI, result.State, result.Code)
	if err != nil || target == "" {
		mcpProblem(w, 400, "invalid_grant")
		return
	}
	writeJSON(w, 200, map[string]string{"redirect_uri": target})
}

func (s *MCPOAuthService) Review(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, ok := authenticatedUser(w, r, s.database)
	if !ok {
		return
	}
	var body struct {
		Code     string `json:"code"`
		ID       string `json:"id"`
		Decision string `json:"decision"`
		SpaceID  string `json:"space_id"`
		Scope    string `json:"scope"`
	}
	if decodeJSONUpTo(w, r, &body, 2048) != nil {
		return
	}
	if !mcpReviewCode.MatchString(body.Code) {
		mcpProblem(w, 400, "invalid_request")
		return
	}
	switch body.Decision {
	case "lookup":
		item, err := s.database.LookupMCPReview(r.Context(), body.Code)
		item.Origin = mcpRedirectOrigin(item.RedirectURI)
		if err != nil || item.Origin == "" {
			mcpProblem(w, 404, "invalid_request")
			return
		}
		writeJSON(w, 200, item)
	case "approve", "deny":
		if err := s.database.DecideMCPReview(r.Context(), user, body.ID, body.Code, body.SpaceID, body.Scope, body.Decision == "approve"); err != nil {
			mcpProblem(w, 403, "access_denied")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		mcpProblem(w, 400, "invalid_request")
	}
}

func (s *MCPOAuthService) Connections(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, ok := authenticatedUser(w, r, s.database)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		var body struct {
			ID string `json:"id"`
		}
		if decodeJSONUpTo(w, r, &body, 512) != nil {
			return
		}
		if err := s.database.RevokeMCPConnection(r.Context(), user, body.ID); err != nil {
			mcpProblem(w, 500, "server_error")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	items, err := s.database.MCPConnections(r.Context(), user)
	if err != nil {
		mcpProblem(w, 500, "server_error")
		return
	}
	for i := range items {
		items[i].Origin = mcpRedirectOrigin(items[i].RedirectURI)
	}
	writeJSON(w, 200, items)
}
