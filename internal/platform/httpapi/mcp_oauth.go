package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const defaultMCPScopes = "mcp:read mcp:write"

type MCPOAuthService struct {
	database *db.Database
}

func NewMCPOAuthService(database *db.Database, _ *RealtimeService) *MCPOAuthService {
	return &MCPOAuthService{database: database}
}

func requestBaseURL(r *http.Request) string {
	if public, err := url.Parse(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL"))); err == nil && public.Host != "" && (public.Scheme == "https" || public.Scheme == "http") {
		return public.Scheme + "://" + public.Host
	}
	host := r.Host
	if host == "" {
		host = "localhost"
	}
	base := url.URL{Scheme: "https", Host: host}
	if r.TLS == nil && (base.Hostname() == "localhost" || base.Hostname() == "127.0.0.1" || base.Hostname() == "::1") && r.Header.Get("X-Forwarded-Proto") != "https" {
		base.Scheme = "http"
	}
	return base.String()
}

func mcpResourcePath(r *http.Request) string {
	if id := chi.URLParam(r, "spaceID"); mcpSpace.MatchString(id) {
		return "/spaces/" + id + "/mcp"
	}
	return "/mcp"
}

func (s *MCPOAuthService) ProtectedResourceMetadata() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base := requestBaseURL(r)
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 base + mcpResourcePath(r),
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
		for _, uri := range body.RedirectURIs {
			if mcpRedirectOrigin(uri) == "" {
				mcpProblem(w, 400, "invalid_redirect_uri")
				return
			}
		}
		if body.Scope != "" && mcpScopes(body.Scope) == "" {
			mcpProblem(w, 400, "invalid_scope")
			return
		}
		if strings.ContainsAny(body.ClientName, "\r\n\t\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069") {
			mcpProblem(w, 400, "invalid_client_metadata")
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

func (s *MCPOAuthService) Authorize() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if err := r.ParseForm(); err != nil {
			mcpProblem(w, 400, "invalid_request")
			return
		}
		params := r.Form
		for _, values := range params {
			if len(values) != 1 {
				mcpProblem(w, 400, "invalid_request")
				return
			}
		}
		state, redirect := params.Get("state"), params.Get("redirect_uri")
		challenge := params.Get("code_challenge")
		resource := params.Get("resource")
		space, ok := mcpRequestSpace(requestBaseURL(r), resource, params.Get("space_id"))
		if !ok || len(state) > 4096 || params.Get("response_type") != "code" || params.Get("code_challenge_method") != "S256" || !validMCPChallenge(challenge) {
			mcpProblem(w, 400, "invalid_request")
			return
		}
		client, err := s.database.OAuthClientByID(r.Context(), params.Get("client_id"))
		if err != nil || !client.HasRedirectURI(redirect) || mcpRedirectOrigin(redirect) == "" || !slices.Contains(client.GrantTypes, "authorization_code") || !slices.Contains(client.ResponseTypes, "code") {
			mcpProblem(w, 400, "invalid_client")
			return
		}
		ceiling := defaultMCPScopes
		if client.Scope != "" {
			ceiling = mcpScopes(client.Scope)
		}
		scope := ceiling
		if params.Get("scope") != "" {
			scope = mcpScopes(params.Get("scope"))
		}
		if scope == "" || ceiling == "" || (scope != ceiling && scope != "mcp:read") {
			mcpProblem(w, 400, "invalid_scope")
			return
		}
		if resource == "" {
			resource = requestBaseURL(r) + "/mcp"
		}
		req := db.OAuthAuthCode{ClientID: client.ClientID, SpaceID: space, RedirectURI: redirect, Scope: scope, CodeChallenge: challenge, CodeChallengeMethod: "S256", Resource: resource}
		if r.Method == http.MethodGet {
			s.startReview(w, r, req, state, client.ClientName)
			return
		}
		user, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		req.UserID = user
		switch r.PostForm.Get("decision") {
		case "deny":
			http.Redirect(w, r, mcpReturnURL(redirect, state, ""), http.StatusFound)
			return
		case "approve":
			if space == "" || params.Get("scope") == "" {
				mcpProblem(w, 400, "invalid_request")
				return
			}
			if _, err := s.database.SpaceByID(r.Context(), user, space); err != nil {
				mcpProblem(w, 403, "access_denied")
				return
			}
		default:
			mcpProblem(w, 400, "invalid_request")
			return
		}
		code, err := s.database.CreateOAuthAuthCode(r.Context(), req)
		if err != nil {
			mcpProblem(w, 500, "server_error")
			return
		}
		target := mcpReturnURL(redirect, state, code)
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			writeJSON(w, 200, map[string]string{"code": code, "state": state, "redirect_uri": target})
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
	}
}

func (s *MCPOAuthService) Token() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var (
			grantType         string
			requestedResource string
			code              string
			redirectURI       string
			codeVerifier      string
			refreshToken      string
			clientID          string
			clientSecret      string
		)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				GrantType    string `json:"grant_type"`
				Resource     string `json:"resource"`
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
			requestedResource = body.Resource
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
			grantType = r.PostForm.Get("grant_type")
			requestedResource = r.PostForm.Get("resource")
			code = r.PostForm.Get("code")
			redirectURI = r.PostForm.Get("redirect_uri")
			codeVerifier = r.PostForm.Get("code_verifier")
			refreshToken = r.PostForm.Get("refresh_token")
			clientID = r.PostForm.Get("client_id")
			clientSecret = r.PostForm.Get("client_secret")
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

		var connectionID, userID, spaceID, scope, resource, nextRefresh string
		switch grantType {
		case "authorization_code":
			consumed, err := s.database.ConsumeOAuthAuthCode(r.Context(), code, client.ClientID, redirectURI, codeVerifier, requestedResource)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
				return
			}
			connectionID = consumed.ConnectionID
			userID, spaceID, scope, resource = consumed.UserID, consumed.SpaceID, consumed.Scope, consumed.Resource
			nextRefresh, err = s.database.CreateOAuthRefreshToken(r.Context(), db.OAuthRefreshToken{
				ConnectionID: connectionID,
				ClientID:     client.ClientID,
				UserID:       userID,
				SpaceID:      spaceID,
				Scope:        scope,
				Resource:     resource,
			})
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
				return
			}
		case "refresh_token":
			rotated, nextTok, err := s.database.RotateOAuthRefreshToken(r.Context(), refreshToken, client.ClientID, requestedResource)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
				return
			}
			connectionID = rotated.ConnectionID
			userID, spaceID, scope, resource, nextRefresh = rotated.UserID, rotated.SpaceID, rotated.Scope, rotated.Resource, nextTok
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
			return
		}

		if connectionID != "" && s.database.ValidateMCPConnection(r.Context(), connectionID, userID, client.ClientID, spaceID, scope, resource) != nil {
			mcpProblem(w, 400, "invalid_grant")
			return
		}
		expiresAt := time.Now().Add(security.OAuthAccessTokenTTL)
		accessToken, err := signer.MintConnectedOAuthAccess(userID, client.ClientID, scope, spaceID, resource, connectionID, expiresAt)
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
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource%s"`, base, mcpResourcePath(r)))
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
	if err == nil && claims.ConnectionID != "" && claims.Resource != requestBaseURL(r)+"/mcp" && claims.Resource != requestBaseURL(r)+mcpResourcePath(r) {
		err = db.ErrOAuthInvalidGrant
	}
	if err == nil && claims.ConnectionID != "" {
		err = s.database.ValidateMCPConnection(r.Context(), claims.ConnectionID, claims.Subject, claims.ClientID, claims.SpaceID, claims.Scope, claims.Resource)
	}
	if err != nil {
		base := requestBaseURL(r)
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="invalid_token", resource_metadata="%s/.well-known/oauth-protected-resource%s"`, base, mcpResourcePath(r)))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return nil, false
	}
	return claims, true
}

func hasMCPScope(scopeStr, required string) bool {
	scopes := strings.Fields(scopeStr)
	if slices.Contains(scopes, required) {
		return true
	}
	if required == "mcp:read" && slices.Contains(scopes, "mcp:write") {
		return true
	}
	return false
}
