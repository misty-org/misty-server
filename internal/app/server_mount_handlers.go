package app

import (
	"context"
	"net/http"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/security"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/misty-org/misty-server/internal/platform/metrics"
)

type mountDeps struct {
	health         http.HandlerFunc
	register       http.HandlerFunc
	login          http.HandlerFunc
	redeemSetupKey http.HandlerFunc
	logout         http.HandlerFunc

	googleSignIn *api.GoogleSignInService
}

func (s *Server) MountHandlers() error {
	if _, err := security.SessionSignerFromEnv(); err != nil {
		return err
	}
	verifier, err := security.DPoPVerifierFromEnv()
	if err != nil {
		return err
	}
	accounts.UseDPoP(verifier)
	if err := s.mountRequestMiddleware(); err != nil {
		return err
	}

	deps, err := s.buildMountDeps()
	if err != nil {
		return err
	}

	s.mountPublicRoutes("/v1", deps)
	s.mountMCPOAuthRoutes()
	s.Router.Get("/health", deps.health)
	s.mountOperationalRoutes(deps)

	return nil
}

func (s *Server) mountMCPOAuthRoutes() {
	mcpOAuth := api.NewMCPOAuthService(s.Database, s.Realtime)
	s.Router.Get("/.well-known/oauth-protected-resource", mcpOAuth.ProtectedResourceMetadata())
	s.Router.Get("/.well-known/oauth-protected-resource/mcp", mcpOAuth.ProtectedResourceMetadata())
	s.Router.Get("/.well-known/oauth-protected-resource/spaces/{spaceID}/mcp", mcpOAuth.ProtectedResourceMetadata())
	s.Router.Get("/.well-known/oauth-authorization-server", mcpOAuth.AuthorizationServerMetadata())
	s.Router.Post("/oauth/register", mcpOAuth.RegisterClient())
	s.Router.MethodFunc(http.MethodGet, "/oauth/authorize", mcpOAuth.Authorize())
	s.Router.MethodFunc(http.MethodPost, "/oauth/authorize", s.liveSession(mcpOAuth.Authorize()))
	s.Router.Post("/oauth/finish", mcpOAuth.FinishReview)
	s.Router.Post("/v1/me/mcp/review", s.liveSession(mcpOAuth.Review))
	s.Router.Get("/v1/me/mcp/connections", s.liveSession(mcpOAuth.Connections))
	s.Router.Post("/v1/me/mcp/revoke", s.liveSession(mcpOAuth.Connections))
	s.Router.Post("/oauth/token", mcpOAuth.Token())
	s.Router.MethodFunc(http.MethodGet, "/mcp", mcpOAuth.MCPStreamableHTTP())
	s.Router.MethodFunc(http.MethodPost, "/mcp", mcpOAuth.MCPStreamableHTTP())
	s.Router.MethodFunc(http.MethodGet, "/spaces/{spaceID}/mcp", mcpOAuth.MCPStreamableHTTP())
	s.Router.MethodFunc(http.MethodPost, "/spaces/{spaceID}/mcp", mcpOAuth.MCPStreamableHTTP())

	oauthBroker := api.NewOAuthBrokerService(s.Database)
	s.Router.Get("/oauth/providers", oauthBroker.ListProviders())
	s.Router.Get("/v1/oauth/providers", oauthBroker.ListProviders())
	s.Router.Get("/oauth/providers/{provider}/start", oauthBroker.Start())
	s.Router.Get("/oauth/providers/{provider}/callback", oauthBroker.Callback())
	s.Router.Post("/oauth/providers/{provider}/exchange", s.liveSession(oauthBroker.Exchange()))
	s.Router.Post("/oauth/providers/{provider}/refresh", s.liveSession(oauthBroker.Refresh()))
}

func (s *Server) mountRequestMiddleware() error {
	minimumAppVersion, err := minimumAppVersionMiddleware()
	if err != nil {
		return err
	}
	s.Router.Use(accounts.SessionMiddleware)
	s.Router.Use(cors.Handler(cors.Options{
		AllowOriginFunc:  func(_ *http.Request, origin string) bool { return IsAllowedCORSOrigin(origin) },
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   allowedCORSRequestHeaders,
		AllowCredentials: true,
		ExposedHeaders: []string{"X-Misty-Signed-Download", "X-Request-ID", "Retry-After", "X-Misty-RateLimit-Scope",
			security.DPoPNonceHeader, "WWW-Authenticate"},
		MaxAge: 300,
	}))
	s.Router.Use(minimumAppVersion)
	s.Router.Use(api.CookieCSRFProtection(IsAllowedCORSOrigin))
	s.Router.Use(RequestObservabilityMiddleware)
	s.Router.Use(middleware.Recoverer)
	abuseGuard := api.NewAbuseGuard(api.DefaultAbusePolicy()).
		WithStore(context.Background(), s.Database)
	s.AbuseGuard = abuseGuard
	s.Router.Use(abuseGuard.Middleware)
	s.Router.Use(api.NewAPIRateLimiter().WithAbuseGuard(abuseGuard).Middleware)
	s.Suspensions = api.NewSuspensionGuard(s.Database)
	s.Router.Use(s.Suspensions.Middleware)
	s.Metrics = metrics.New()
	s.registerDomainGauges(s.Metrics)
	s.Router.Use(s.Metrics.Middleware)
	return nil
}

func (s *Server) buildMountDeps() (*mountDeps, error) {
	deps := &mountDeps{}
	if err := s.wireAccountHandlers(deps); err != nil {
		return nil, err
	}
	return deps, nil
}

func (s *Server) wireAccountHandlers(deps *mountDeps) error {
	googleSignIn, err := api.NewGoogleSignInService(s.Database)
	if err != nil {
		return err
	}
	deps.googleSignIn = googleSignIn
	deps.register = api.Register(s.Database)
	deps.login = api.Login(s.Database)
	deps.redeemSetupKey = api.RedeemSetupKey(s.Database)
	deps.logout = api.Logout(s.Database)
	deps.health = s.HealthMonitor.Handler()
	return nil
}

func (s *Server) mountLibraryRoutes(prefix string, library *api.SpaceLibraryService) {
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/library/usage", library.Usage())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/library/uploads", library.InitiateUpload())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/library/uploads/{uploadID}/finalize", library.FinalizeUpload())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/library/uploads/{uploadID}/abort", library.AbortUpload())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/attachments/{attachmentID}/download", library.DownloadAttachment())
}
