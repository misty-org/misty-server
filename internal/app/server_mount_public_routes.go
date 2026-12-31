package app

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountPublicRoutes(prefix string, deps *mountDeps) {
	s.mountPublicAuthRoutes(prefix, deps)
	s.mountPublicAccountRoutes(prefix, deps)
	s.mountPublicProfileRoutes(prefix, deps)
	s.mountPublicFeatureRoutes(prefix, deps)
}

func (s *Server) mountPublicAuthRoutes(prefix string, deps *mountDeps) {
	s.Router.Get(prefix+"/health", deps.health)
	s.Router.Get(prefix+"/ready", deps.ready)
	s.Router.Get(prefix+"/server/capabilities", deps.serverCapabilities)
	s.Router.Post(prefix+"/register", deps.register)
	s.Router.Post(prefix+"/login", deps.login)
	s.Router.Post(prefix+"/auth/owner-code", deps.redeemOwnerCode)
	s.Router.Post(prefix+"/setup-keys/redeem", deps.redeemSetupKey)
	s.Router.Post(prefix+"/auth/confirm-email", api.ConfirmEmail(s.Database))
	s.Router.Post(prefix+"/auth/confirm-email/sign-in", api.ConfirmEmailSignIn(s.Database))
	s.Router.Post(prefix+"/auth/forgot-password", api.ForgotPassword(s.Database))
	s.Router.Post(prefix+"/auth/reset-password", api.ResetForgottenPassword(s.Database))
	s.Router.Get(prefix+"/auth/google", deps.googleSignIn.Available())
	s.Router.Post(prefix+"/auth/google", deps.googleSignIn.Begin())
	s.Router.Get(prefix+"/auth/google/start", deps.googleSignIn.Start())
	s.Router.Get(prefix+"/auth/google/callback", deps.googleSignIn.Callback())
	s.Router.Post(prefix+"/auth/google/complete", deps.googleSignIn.Complete())
	s.Router.Get(prefix+"/auth/providers", api.AuthProviders())
	s.Router.Post(prefix+"/auth/email-code/start", api.StartEmailCodeSignIn(s.Database))
	s.Router.Post(prefix+"/auth/email-code/verify", api.VerifyEmailCodeSignIn(s.Database))
	s.Router.Post(prefix+"/auth/github", api.BeginOAuthSignIn(s.Database, "github"))
	s.Router.Get(prefix+"/auth/github/start", api.StartOAuthSignIn(s.Database, "github"))
	s.Router.Get(prefix+"/auth/github/callback", api.CallbackGitHubSignIn(s.Database))
	s.Router.Post(prefix+"/auth/github/complete", api.CompleteOAuthSignIn(s.Database, "github"))
	s.Router.Post(prefix+"/auth/apple", api.BeginOAuthSignIn(s.Database, "apple"))
	s.Router.Get(prefix+"/auth/apple/start", api.StartOAuthSignIn(s.Database, "apple"))
	s.Router.Post(prefix+"/auth/apple/callback", api.CallbackAppleSignIn(s.Database))
	s.Router.Post(prefix+"/auth/apple/complete", api.CompleteOAuthSignIn(s.Database, "apple"))
	s.Router.Post(prefix+"/logout", deps.logout)
	s.Router.Post(prefix+"/auth/refresh", api.RefreshSession(s.Database))
	s.Router.Post(prefix+"/auth/web-handoff", api.RedeemWebHandoff(s.Database))
	s.mountSignInRoutes(prefix)
}

func (s *Server) mountPublicAccountRoutes(prefix string, deps *mountDeps) {
	s.Router.Get(prefix+"/me", api.GetMe(s.Database))
	s.Router.Put(prefix+"/me/password", api.ChangePassword(s.Database))
	s.Router.Post(prefix+"/me/account-proof", s.liveSession(api.AccountProof(s.Database)))
	s.Router.Post(prefix+"/me/web-handoff", s.liveSession(api.WebHandoff(s.Database)))
	s.Router.Get(prefix+"/me/invite-code", api.MyInviteCode(s.Database))
	s.Router.Get(prefix+"/invites/{code}", api.InviteByCode(s.Database))
	s.Router.Post(prefix+"/me/owner-code", deps.claimOwnerCode)
	s.Router.Get(prefix+"/server/alerts", api.ServerAlerts(s.Database))
	s.Router.Get(prefix+"/server/status", deps.serverStatus)
}

func (s *Server) mountPublicProfileRoutes(prefix string, deps *mountDeps) {
	s.Router.Get(prefix+"/me/events", s.Spaces.AccountEvents())
	s.Router.Post(prefix+"/me/export", s.Spaces.AccountExportManifest())
	s.Router.Post(prefix+"/me/deletion", s.Spaces.BeginAccountDeletion())
	s.Router.MethodFunc(http.MethodGet, prefix+"/me/avatar", api.UserAvatar(s.Database, s.LibraryStore, s.Realtime))
	s.Router.MethodFunc(http.MethodPut, prefix+"/me/avatar", api.UserAvatar(s.Database, s.LibraryStore, s.Realtime))
	s.Router.MethodFunc(http.MethodDelete, prefix+"/me/avatar", api.UserAvatar(s.Database, s.LibraryStore, s.Realtime))
	s.Router.Put(prefix+"/me/avatar/decoration", api.UserAvatarDecoration(s.Database, s.Realtime))
	s.Router.MethodFunc(http.MethodGet, prefix+"/me/banner", api.UserBanner(s.Database, s.LibraryStore))
	s.Router.MethodFunc(http.MethodPut, prefix+"/me/banner", api.UserBanner(s.Database, s.LibraryStore))
	s.Router.MethodFunc(http.MethodDelete, prefix+"/me/banner", api.UserBanner(s.Database, s.LibraryStore))
	s.Router.Get(prefix+"/me/settings", api.GetSettings(s.Database))
	s.Router.Put(prefix+"/me/settings", api.UpdateSettings(s.Database))
	s.Router.Get(prefix+"/me/work-sync", api.GetWorkSync(s.Database))
	s.Router.Put(prefix+"/me/work-sync", api.PutWorkSync(s.Database))
	s.Router.Get(prefix+"/me/drafts", s.liveSession(api.ListOwnerDrafts(s.Database)))
	s.Router.Put(prefix+"/me/drafts", s.liveSession(api.PutOwnerDraft(s.Database)))
	s.Router.Delete(prefix+"/me/drafts", s.liveSession(api.DeleteOwnerDraft(s.Database)))
	s.mountOwnerRoutes(prefix)
	s.Router.Put(prefix+"/me/buddy-name", api.UpdateBuddyName(s.Database))
	s.Router.Put(prefix+"/me/username", api.UpdateUsername(s.Database))
	s.Router.Put(prefix+"/me/profile", api.UpdateProfile(s.Database, s.Realtime))
	s.Router.Put(prefix+"/me/activity", api.UpdateActivity(s.Database, s.Realtime))
	s.Router.MethodFunc(http.MethodGet, prefix+"/me/person-notes/{userID}", api.PersonNote(s.Database))
	s.Router.MethodFunc(http.MethodPut, prefix+"/me/person-notes/{userID}", api.PersonNote(s.Database))
	s.Router.Get(prefix+"/me/space-people", api.SpacePeople(s.Database))
}

func (s *Server) mountPublicFeatureRoutes(prefix string, deps *mountDeps) {
	s.mountSpacesRoutes(prefix, s.Spaces, s.Realtime)
	if s.Library != nil {
		s.mountLibraryRoutes(prefix, s.Library)
	}
	if s.Artifacts != nil {
		s.mountArtifactRoutes(prefix, s.Artifacts)
	}
}

func (s *Server) mountOperationalRoutes(deps *mountDeps) {
	s.Router.Get("/metrics", s.Metrics.Handler(metricsToken()))
	s.mountOperatorRoutes()
}

func (s *Server) mountOperatorRoutes() {
	token := api.OperatorToken()
	operator := api.NewOperatorAccounts(s.Database, s.Suspensions)
	s.Router.Route("/operator/v1", func(r chi.Router) {
		r.Use(api.RequireOperator(token))
		operator.Mount(r)
		api.NewOperatorReports(s.Database, s.Library).Mount(r)
		r.Post("/accounts/{id}/export", s.Spaces.OperatorAccountExport())
	})
}
