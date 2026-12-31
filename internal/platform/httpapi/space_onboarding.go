package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) InviteLinks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			links, err := s.database.SpaceInviteLinks(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"invite_links": links})
		case http.MethodPost:
			var body db.CreateInviteLinkInput
			if !decodeJSONBody(w, r, &body) {
				return
			}
			link, err := s.database.CreateSpaceInviteLink(r.Context(), userID, spaceID, body)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"invite_link": link})
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) RevokeInviteLink() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.RevokeSpaceInviteLink(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "linkID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) InviteLinkByCode() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := chi.URLParam(r, "code")
		switch r.Method {
		case http.MethodGet:
			preview, err := s.database.PreviewSpaceInviteLink(r.Context(), code)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"invite": preview})
		case http.MethodPost:
			userID, ok := authenticatedUser(w, r, s.database)
			if !ok {
				return
			}
			space, err := s.database.RedeemSpaceInviteLink(r.Context(), userID, code)
			if errors.Is(err, db.ErrSpaceJoinPending) {
				writeJSON(w, http.StatusAccepted, map[string]any{"pending": true})
				return
			}
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"space": space})
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) SpaceWelcome() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			welcome, err := s.database.SpaceWelcome(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, welcome)
		case http.MethodPut:
			var body struct {
				WelcomeMessage string                    `json:"welcome_message"`
				Checklist      []db.WelcomeChecklistItem `json:"checklist"`
			}
			if !decodeJSONBody(w, r, &body) {
				return
			}
			welcome, err := s.database.SetSpaceWelcome(r.Context(), userID, spaceID, body.WelcomeMessage, body.Checklist)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, welcome)
		default:
			w.Header().Set("Allow", "GET, PUT")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) MyWelcomeProgress() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			CheckedIDs []string `json:"checked_ids"`
			Dismissed  *bool    `json:"dismissed"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		welcome, err := s.database.UpdateMySpaceWelcomeProgress(r.Context(), userID, chi.URLParam(r, "spaceID"), body.CheckedIDs, body.Dismissed)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, welcome)
	}
}

func (s *SpacesService) SpaceOnboarding() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			state, err := s.database.SpaceOnboarding(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, state)
		case http.MethodPut:
			var body struct {
				Questions []db.OnboardingQuestion `json:"questions"`
			}
			if !decodeJSONBody(w, r, &body) {
				return
			}
			state, err := s.database.SetSpaceOnboarding(r.Context(), userID, spaceID, body.Questions)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, state)
		default:
			w.Header().Set("Allow", "GET, PUT")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) SubmitMyOnboarding() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			OptionIDs  []string `json:"option_ids"`
			RoleIDs    []string `json:"role_ids"`
			ChannelIDs []string `json:"channel_ids"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		state, err := s.database.SubmitMyOnboarding(r.Context(), userID, chi.URLParam(r, "spaceID"), body.OptionIDs, body.RoleIDs, body.ChannelIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, state)
	}
}
