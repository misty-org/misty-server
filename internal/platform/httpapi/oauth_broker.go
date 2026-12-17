package api

import (
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
)

//go:embed oauth_providers.json
var embeddedOAuthProviders []byte

type OAuthProviderSpec struct {
	ID                      string            `json:"id"`
	Name                    string            `json:"name"`
	EnvPrefix               string            `json:"envPrefix"`
	AuthorizeURL            string            `json:"authorizeUrl"`
	TokenURL                string            `json:"tokenUrl"`
	DefaultScopes           []string          `json:"defaultScopes"`
	SupportsPKCE            bool              `json:"supportsPkce"`
	SingleUseRefresh        bool              `json:"singleUseRefresh"`
	AuthMethod              string            `json:"authMethod"`
	AcceptJSON              bool              `json:"acceptJson"`
	TokenEnvelope           string            `json:"tokenEnvelope"`
	AuthMode                string            `json:"authMode"`
	ExtraAuthParams         map[string]string `json:"extraAuthParams"`
	SupportsBaseURLOverride bool              `json:"supportsBaseUrlOverride"`
}

type oauthPendingState struct {
	Provider    string
	UserID      string
	RedirectURI string
	ExpiresAt   time.Time
}

type NormalizedOAuthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

type OAuthBrokerService struct {
	database     *db.Database
	httpClient   *http.Client
	providers    []OAuthProviderSpec
	byID         map[string]OAuthProviderSpec
	states       sync.Map
	refreshLocks sync.Map
	stateTTL     time.Duration
	now          func() time.Time
}

func NewOAuthBrokerService(database *db.Database) *OAuthBrokerService {
	var specs []OAuthProviderSpec
	if err := json.Unmarshal(embeddedOAuthProviders, &specs); err != nil {
		panic("invalid embedded oauth_providers.json: " + err.Error())
	}
	byID := make(map[string]OAuthProviderSpec, len(specs))
	for _, spec := range specs {
		byID[spec.ID] = spec
	}
	return &OAuthBrokerService{
		database:   database,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		providers:  specs,
		byID:       byID,
		stateTTL:   10 * time.Minute,
		now:        time.Now,
	}
}

func (s *OAuthBrokerService) providerEndpoints(spec OAuthProviderSpec) (string, string) {
	authURL, tokenURL := spec.AuthorizeURL, spec.TokenURL
	if !spec.SupportsBaseURLOverride {
		return authURL, tokenURL
	}
	override := strings.TrimSpace(config.Getenv(spec.EnvPrefix + "_BASE_URL"))
	if override == "" {
		return authURL, tokenURL
	}
	parsed, err := url.Parse(override)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return authURL, tokenURL
	}
	base := "https://" + parsed.Host
	if orig, err := url.Parse(authURL); err == nil {
		authURL = base + orig.Path
	}
	if orig, err := url.Parse(tokenURL); err == nil && tokenURL != "" {
		tokenURL = base + orig.Path
	}
	return authURL, tokenURL
}

func (s *OAuthBrokerService) providerCredentials(spec OAuthProviderSpec) (string, string, bool) {
	clientID := strings.TrimSpace(config.Getenv(spec.EnvPrefix + "_CLIENT_ID"))
	clientSecret := strings.TrimSpace(config.Getenv(spec.EnvPrefix + "_CLIENT_SECRET"))
	if clientID == "" {
		return "", "", false
	}
	if spec.AuthMode == "byo" {
		return clientID, clientSecret, true
	}
	if !spec.SupportsPKCE && clientSecret == "" {
		return "", "", false
	}
	return clientID, clientSecret, true
}

func isAllowedDesktopRedirect(raw string) bool {
	if raw == "" {
		return true
	}
	if strings.ContainsAny(raw, "\r\n\t\x00#") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return false
	}
	if parsed.Scheme == "misty" && parsed.Host == "oauth" && parsed.Path == "/callback" {
		return true
	}
	if parsed.Scheme == "http" {
		host := strings.ToLower(parsed.Hostname())
		return host == "127.0.0.1" || host == "localhost"
	}
	return false
}

func (s *OAuthBrokerService) callbackURL(r *http.Request, providerID string) string {
	return requestBaseURL(r) + "/oauth/providers/" + url.PathEscape(providerID) + "/callback"
}

func (s *OAuthBrokerService) pruneExpiredStates() {
	now := s.now()
	s.states.Range(func(key, value any) bool {
		entry, ok := value.(oauthPendingState)
		if !ok || !entry.ExpiresAt.After(now) {
			s.states.Delete(key)
		}
		return true
	})
}

func generateOAuthState() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *OAuthBrokerService) ListProviders() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items := make([]map[string]any, 0, len(s.providers))
		for _, spec := range s.providers {
			_, _, configured := s.providerCredentials(spec)
			items = append(items, map[string]any{
				"id":               spec.ID,
				"name":             spec.Name,
				"envPrefix":        spec.EnvPrefix,
				"authMode":         spec.AuthMode,
				"configured":       configured,
				"supportsPkce":     spec.SupportsPKCE,
				"singleUseRefresh": spec.SingleUseRefresh,
				"defaultScopes":    spec.DefaultScopes,
				"callbackUrl":      s.callbackURL(r, spec.ID),
			})
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"providers": items})
	}
}

func (s *OAuthBrokerService) Start() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		providerID := chi.URLParam(r, "provider")
		spec, exists := s.byID[providerID]
		if !exists {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown_provider"})
			return
		}
		if spec.AuthMode != "oauth2" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provider_requires_byo"})
			return
		}
		clientID, _, configured := s.providerCredentials(spec)
		if !configured {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "provider_not_configured"})
			return
		}
		desktopRedirect := strings.TrimSpace(r.URL.Query().Get("redirect_uri"))
		if !isAllowedDesktopRedirect(desktopRedirect) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
			return
		}
		state, err := generateOAuthState()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		s.pruneExpiredStates()
		s.states.Store(state, oauthPendingState{
			Provider:    spec.ID,
			UserID:      userID,
			RedirectURI: desktopRedirect,
			ExpiresAt:   s.now().Add(s.stateTTL),
		})

		authBase, _ := s.providerEndpoints(spec)
		cbURL := s.callbackURL(r, spec.ID)
		q := url.Values{}
		q.Set("client_id", clientID)
		q.Set("redirect_uri", cbURL)
		q.Set("response_type", "code")
		q.Set("state", state)
		scope := strings.TrimSpace(r.URL.Query().Get("scope"))
		if scope == "" && len(spec.DefaultScopes) > 0 {
			scope = strings.Join(spec.DefaultScopes, " ")
		}
		if scope != "" {
			q.Set("scope", scope)
		}
		if challenge := strings.TrimSpace(r.URL.Query().Get("code_challenge")); challenge != "" {
			if !validMCPChallenge(challenge) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_code_challenge"})
				return
			}
			q.Set("code_challenge", challenge)
			q.Set("code_challenge_method", "S256")
		}
		for k, v := range spec.ExtraAuthParams {
			q.Set(k, v)
		}
		authorizeURL := authBase + "?" + q.Encode()
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			writeJSON(w, http.StatusOK, map[string]string{
				"authorize_url": authorizeURL,
				"state":         state,
				"callback_url":  cbURL,
			})
			return
		}
		http.Redirect(w, r, authorizeURL, http.StatusFound)
	}
}

func (s *OAuthBrokerService) Callback() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		providerID := chi.URLParam(r, "provider")
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		if state == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_state"})
			return
		}
		raw, loaded := s.states.LoadAndDelete(state)
		if !loaded {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_state"})
			return
		}
		pending, ok := raw.(oauthPendingState)
		if !ok || pending.Provider != providerID || !pending.ExpiresAt.After(s.now()) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_state"})
			return
		}
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		oauthErr := strings.TrimSpace(r.URL.Query().Get("error"))
		if pending.RedirectURI != "" {
			target, err := url.Parse(pending.RedirectURI)
			if err == nil {
				q := target.Query()
				q.Set("state", state)
				if code != "" {
					q.Set("code", code)
				}
				if oauthErr != "" {
					q.Set("error", oauthErr)
				}
				target.RawQuery = q.Encode()
				http.Redirect(w, r, target.String(), http.StatusFound)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "<!doctype html><html><body><p>Authorization complete for %s. You may return to Misty.</p></body></html>",
			html.EscapeString(providerID))
	}
}

func (s *OAuthBrokerService) Exchange() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if _, ok := authenticatedUser(w, r, s.database); !ok {
			return
		}
		providerID := chi.URLParam(r, "provider")
		spec, exists := s.byID[providerID]
		if !exists {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown_provider"})
			return
		}
		clientID, clientSecret, configured := s.providerCredentials(spec)
		if !configured || spec.TokenURL == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "provider_not_configured"})
			return
		}
		var body struct {
			Code         string `json:"code"`
			RedirectURI  string `json:"redirect_uri"`
			CodeVerifier string `json:"code_verifier"`
		}
		if decodeJSONUpTo(w, r, &body, 16<<10) != nil {
			return
		}
		if strings.TrimSpace(body.Code) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		redirectURI := strings.TrimSpace(body.RedirectURI)
		if redirectURI == "" {
			redirectURI = s.callbackURL(r, spec.ID)
		}
		form := url.Values{}
		form.Set("grant_type", "authorization_code")
		form.Set("code", strings.TrimSpace(body.Code))
		form.Set("redirect_uri", redirectURI)
		if v := strings.TrimSpace(body.CodeVerifier); v != "" {
			form.Set("code_verifier", v)
		}
		token, status, err := s.doTokenRequest(r, spec, clientID, clientSecret, form)
		if err != nil {
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, token)
	}
}

func (s *OAuthBrokerService) Refresh() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		providerID := chi.URLParam(r, "provider")
		spec, exists := s.byID[providerID]
		if !exists {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown_provider"})
			return
		}
		clientID, clientSecret, configured := s.providerCredentials(spec)
		if !configured || spec.TokenURL == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "provider_not_configured"})
			return
		}
		var body struct {
			RefreshToken string `json:"refresh_token"`
			Scope        string `json:"scope"`
		}
		if decodeJSONUpTo(w, r, &body, 16<<10) != nil {
			return
		}
		if strings.TrimSpace(body.RefreshToken) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		lockKey := spec.ID + ":" + userID
		muAny, _ := s.refreshLocks.LoadOrStore(lockKey, &sync.Mutex{})
		mu := muAny.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()

		form := url.Values{}
		form.Set("grant_type", "refresh_token")
		form.Set("refresh_token", strings.TrimSpace(body.RefreshToken))
		if sc := strings.TrimSpace(body.Scope); sc != "" {
			form.Set("scope", sc)
		}
		token, status, err := s.doTokenRequest(r, spec, clientID, clientSecret, form)
		if err != nil {
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, token)
	}
}

func (s *OAuthBrokerService) doTokenRequest(
	r *http.Request,
	spec OAuthProviderSpec,
	clientID, clientSecret string,
	form url.Values,
) (*NormalizedOAuthToken, int, error) {
	_, tokenURL := s.providerEndpoints(spec)
	if spec.AuthMethod != "basic" {
		form.Set("client_id", clientID)
		if clientSecret != "" {
			form.Set("client_secret", clientSecret)
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("server_error")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if spec.AcceptJSON {
		req.Header.Set("Accept", "application/json")
	}
	if spec.AuthMethod == "basic" {
		req.SetBasicAuth(clientID, clientSecret)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("upstream_unavailable")
	}
	defer resp.Body.Close()
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("upstream_read_error")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, http.StatusBadGateway, fmt.Errorf("upstream_rejected")
	}
	token, err := normalizeProviderToken(spec, rawBytes)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	return token, http.StatusOK, nil
}
