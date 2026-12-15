package api

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const defaultMCPScopes = "mcp:read mcp:write"

type MCPOAuthService struct {
	database *db.Database
	realtime *RealtimeService
}

func NewMCPOAuthService(database *db.Database, realtime *RealtimeService) *MCPOAuthService {
	return &MCPOAuthService{database: database, realtime: realtime}
}

func requestBaseURL(r *http.Request) string {
	scheme := "https"
	if r.TLS == nil {
		if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
			scheme = proto
		} else if strings.HasPrefix(r.Host, "localhost") || strings.HasPrefix(r.Host, "127.0.0.1") {
			scheme = "http"
		}
	}
	host := r.Host
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host
}

func (s *MCPOAuthService) ProtectedResourceMetadata() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base := requestBaseURL(r)
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 base + "/mcp",
			"authorization_servers":    []string{base},
			"scopes_supported":         []string{"mcp:read", "mcp:write"},
			"bearer_methods_supported": []string{"header"},
		})
	}
}

func (s *MCPOAuthService) AuthorizationServerMetadata() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base := requestBaseURL(r)
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                base,
			"authorization_endpoint":                base + "/oauth/authorize",
			"token_endpoint":                        base + "/oauth/token",
			"registration_endpoint":                 base + "/oauth/register",
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
			"scopes_supported":                      []string{"mcp:read", "mcp:write"},
		})
	}
}

func (s *MCPOAuthService) RegisterClient() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ClientName              string   `json:"client_name"`
			RedirectURIs            []string `json:"redirect_uris"`
			GrantTypes              []string `json:"grant_types"`
			ResponseTypes           []string `json:"response_types"`
			TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
			Scope                   string   `json:"scope"`
		}
		if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
			return
		}
		client, rawSecret, err := s.database.CreateOAuthClient(r.Context(), db.OAuthClientCreateInput{
			ClientName:              body.ClientName,
			RedirectURIs:            body.RedirectURIs,
			GrantTypes:              body.GrantTypes,
			ResponseTypes:           body.ResponseTypes,
			TokenEndpointAuthMethod: body.TokenEndpointAuthMethod,
			Scope:                   body.Scope,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
			return
		}
		resp := map[string]any{
			"client_id":                  client.ClientID,
			"client_name":                client.ClientName,
			"redirect_uris":              client.RedirectURIs,
			"grant_types":                client.GrantTypes,
			"response_types":             client.ResponseTypes,
			"token_endpoint_auth_method": client.TokenEndpointAuthMethod,
			"scope":                      client.Scope,
			"client_id_issued_at":        client.CreatedAt.Unix(),
		}
		if rawSecret != "" {
			resp["client_secret"] = rawSecret
			resp["client_secret_expires_at"] = 0
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, resp)
	}
}

var oauthConsentTemplate = template.Must(template.New("consent").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><title>Authorize {{.ClientName}}</title></head>
<body style="font-family:system-ui,sans-serif;max-width:480px;margin:48px auto;padding:24px;">
<h2>Authorize {{.ClientName}}</h2>
<p>This external agent is requesting access to your Misty Spaces ({{.Scope}}).</p>
<form method="POST" action="/oauth/authorize">
<input type="hidden" name="client_id" value="{{.ClientID}}">
<input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
<input type="hidden" name="response_type" value="code">
<input type="hidden" name="scope" value="{{.Scope}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
<input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
<input type="hidden" name="resource" value="{{.Resource}}">
<input type="hidden" name="space_id" value="{{.SpaceID}}">
<button type="submit" name="decision" value="approve">Approve</button>
<button type="submit" name="decision" value="deny">Deny</button>
</form></body></html>`))

func (s *MCPOAuthService) Authorize() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
				return
			}
		}
		param := func(name string) string {
			if r.Method == http.MethodPost {
				if v := r.FormValue(name); v != "" {
					return strings.TrimSpace(v)
				}
			}
			return strings.TrimSpace(r.URL.Query().Get(name))
		}

		clientID := param("client_id")
		redirectURI := param("redirect_uri")
		responseType := param("response_type")
		scope := param("scope")
		if scope == "" {
			scope = defaultMCPScopes
		}
		state := param("state")
		codeChallenge := param("code_challenge")
		codeChallengeMethod := param("code_challenge_method")
		if codeChallengeMethod == "" {
			codeChallengeMethod = "S256"
		}
		resource := param("resource")
		spaceID := param("space_id")

		client, err := s.database.OAuthClientByID(r.Context(), clientID)
		if err != nil || !client.HasRedirectURI(redirectURI) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client"})
			return
		}
		if responseType != "code" || codeChallenge == "" || codeChallengeMethod != "S256" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		if spaceID != "" {
			if _, err := s.database.SpaceByID(r.Context(), userID, spaceID); err != nil {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "access_denied"})
				return
			}
		}

		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_ = oauthConsentTemplate.Execute(w, map[string]string{
				"ClientName":          client.ClientName,
				"ClientID":            clientID,
				"RedirectURI":         redirectURI,
				"Scope":               scope,
				"State":               state,
				"CodeChallenge":       codeChallenge,
				"CodeChallengeMethod": codeChallengeMethod,
				"Resource":            resource,
				"SpaceID":             spaceID,
			})
			return
		}

		decision := param("decision")
		target, err := url.Parse(redirectURI)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		q := target.Query()
		if state != "" {
			q.Set("state", state)
		}
		if decision == "deny" {
			q.Set("error", "access_denied")
			target.RawQuery = q.Encode()
			http.Redirect(w, r, target.String(), http.StatusFound)
			return
		}

		code, err := s.database.CreateOAuthAuthCode(r.Context(), db.OAuthAuthCode{
			ClientID:            clientID,
			UserID:              userID,
			SpaceID:             spaceID,
			RedirectURI:         redirectURI,
			Scope:               scope,
			CodeChallenge:       codeChallenge,
			CodeChallengeMethod: codeChallengeMethod,
			Resource:            resource,
			ExpiresAt:           time.Now().Add(5 * time.Minute),
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		q.Set("code", code)
		target.RawQuery = q.Encode()
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]string{"code": code, "state": state, "redirect_uri": target.String()})
			return
		}
		http.Redirect(w, r, target.String(), http.StatusFound)
	}
}

func (s *MCPOAuthService) Token() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var (
			grantType    string
			code         string
			redirectURI  string
			codeVerifier string
			refreshToken string
			clientID     string
			clientSecret string
		)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				GrantType    string `json:"grant_type"`
				Code         string `json:"code"`
				RedirectURI  string `json:"redirect_uri"`
				CodeVerifier string `json:"code_verifier"`
				RefreshToken string `json:"refresh_token"`
				ClientID     string `json:"client_id"`
				ClientSecret string `json:"client_secret"`
			}
			if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
				return
			}
			grantType = body.GrantType
			code = body.Code
			redirectURI = body.RedirectURI
			codeVerifier = body.CodeVerifier
			refreshToken = body.RefreshToken
			clientID = body.ClientID
			clientSecret = body.ClientSecret
		} else {
			if err := r.ParseForm(); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
				return
			}
			grantType = r.FormValue("grant_type")
			code = r.FormValue("code")
			redirectURI = r.FormValue("redirect_uri")
			codeVerifier = r.FormValue("code_verifier")
			refreshToken = r.FormValue("refresh_token")
			clientID = r.FormValue("client_id")
			clientSecret = r.FormValue("client_secret")
		}
		if basicID, basicSecret, ok := r.BasicAuth(); ok {
			if clientID == "" {
				clientID = basicID
			}
			if clientSecret == "" {
				clientSecret = basicSecret
			}
		}

		client, err := s.database.OAuthClientByID(r.Context(), clientID)
		if err != nil || !client.MatchesClientSecret(clientSecret) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}
		signer, err := security.SessionSignerFromEnv()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}

		var userID, spaceID, scope, resource, nextRefresh string
		switch grantType {
		case "authorization_code":
			consumed, err := s.database.ConsumeOAuthAuthCode(r.Context(), code, client.ClientID, redirectURI, codeVerifier)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
				return
			}
			userID, spaceID, scope, resource = consumed.UserID, consumed.SpaceID, consumed.Scope, consumed.Resource
			nextRefresh, err = s.database.CreateOAuthRefreshToken(r.Context(), db.OAuthRefreshToken{
				ClientID: client.ClientID,
				UserID:   userID,
				SpaceID:  spaceID,
				Scope:    scope,
				Resource: resource,
			})
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
				return
			}
		case "refresh_token":
			rotated, nextTok, err := s.database.RotateOAuthRefreshToken(r.Context(), refreshToken, client.ClientID)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
				return
			}
			userID, spaceID, scope, resource, nextRefresh = rotated.UserID, rotated.SpaceID, rotated.Scope, rotated.Resource, nextTok
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
			return
		}

		expiresAt := time.Now().Add(security.OAuthAccessTokenTTL)
		accessToken, err := signer.MintOAuthAccess(userID, client.ClientID, scope, spaceID, resource, expiresAt)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  accessToken,
			"token_type":    "Bearer",
			"expires_in":    int(security.OAuthAccessTokenTTL.Seconds()),
			"refresh_token": nextRefresh,
			"scope":         scope,
		})
	}
}

func (s *MCPOAuthService) authenticateMCPBearer(w http.ResponseWriter, r *http.Request) (*security.OAuthAccessClaims, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		base := requestBaseURL(r)
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, base))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return nil, false
	}
	raw := strings.TrimSpace(auth[len("bearer "):])
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return nil, false
	}
	claims, err := signer.VerifyOAuthAccess(raw)
	if err != nil {
		base := requestBaseURL(r)
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="invalid_token", resource_metadata="%s/.well-known/oauth-protected-resource"`, base))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return nil, false
	}
	return claims, true
}

func hasMCPScope(scopeStr, required string) bool {
	if strings.TrimSpace(scopeStr) == "" {
		return true
	}
	scopes := strings.Fields(scopeStr)
	if slices.Contains(scopes, required) {
		return true
	}
	if required == "mcp:read" && slices.Contains(scopes, "mcp:write") {
		return true
	}
	return false
}
