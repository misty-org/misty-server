package api

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) Spaces() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodGet:
			spaces, err := s.database.ListSpaces(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, fmt.Errorf("list spaces: %w", err))
				return
			}
			// A run only hears of the Spaces it works in, and nothing about invitations or storage.
			if rp, isRun := RunPassFromContext(r.Context()); isRun {
				spaces = slices.DeleteFunc(spaces, func(space db.Space) bool { return !RunPassAllowsSpace(rp, space.ID) })
				writeJSON(w, http.StatusOK, map[string]any{"spaces": spaces})
				return
			}
			invites, err := s.database.IncomingSpaceInvites(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, fmt.Errorf("list incoming space invites: %w", err))
				return
			}
			storage, err := s.database.OwnerStorageUsage(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, fmt.Errorf("load owner storage usage: %w", err))
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"spaces": spaces, "invitations": invites, "owner_storage": storage})
		case http.MethodPost:
			var body struct {
				Name     string `json:"name"`
				Template string `json:"template"`
			}
			if decodeJSON(w, r, &body) != nil {
				return
			}
			result, err := s.database.CreateSpaceWithTemplate(r.Context(), userID, body.Name, r.Header.Get("Idempotency-Key"), body.Template)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, result)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) Space() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			space, err := s.database.SpaceByID(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, space)
		case http.MethodPatch, http.MethodPut:
			var body struct {
				Name               string  `json:"name"`
				GeneralName        *string `json:"general_channel_name"`
				GeneralTopic       *string `json:"general_channel_topic"`
				TrashRetentionDays *int    `json:"trash_retention_days"`
			}
			if decodeJSON(w, r, &body) != nil {
				return
			}
			var space *db.Space
			var err error
			if body.TrashRetentionDays != nil {
				space, err = s.database.SetSpaceTrashRetention(r.Context(), userID, spaceID, *body.TrashRetentionDays)
			} else if body.GeneralTopic != nil {
				space, err = s.database.SetGeneralChannelTopic(r.Context(), userID, spaceID, *body.GeneralTopic)
			} else if body.GeneralName != nil {
				space, err = s.database.RenameGeneralChannel(r.Context(), userID, spaceID, *body.GeneralName)
			} else {
				space, err = s.database.RenameSpace(r.Context(), userID, spaceID, body.Name)
			}
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, space)
		case http.MethodDelete:
			var body struct {
				Confirmation string `json:"confirmation"`
			}
			if decodeJSON(w, r, &body) != nil {
				return
			}
			var memberIDs []string
			if members, err := s.database.SpaceMembers(r.Context(), userID, spaceID); err == nil {
				for _, member := range members {
					memberIDs = append(memberIDs, member.UserID)
				}
			}
			if err := s.database.DeleteSpace(r.Context(), userID, spaceID, body.Confirmation); err != nil {
				writeSpaceError(w, err)
				return
			}
			s.endSpaceCallsFor(r.Context(), spaceID, memberIDs)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}
