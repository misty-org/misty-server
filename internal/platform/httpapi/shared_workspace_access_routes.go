package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (c sharedCall) answerAccess(status int, value any, err error) {
	switch {
	case errors.Is(err, db.ErrSharedLastOwner):
		writeJSON(c.w, http.StatusConflict, map[string]string{"code": "last_owner"})
	case errors.Is(err, db.ErrSpaceJoinPending):
		writeJSON(c.w, http.StatusAccepted, map[string]string{"code": "join_pending"})
	default:
		c.answer(status, value, err)
	}
}

func (s *SharedWorkspaces) GetAccess() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		access, err := s.database.SharedWorkspaceAccess(c.r.Context(), c.userID, c.spaceID, c.id)
		c.answerAccess(http.StatusOK, access, err)
	})
}

func (s *SharedWorkspaces) SetScope() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			AccessScope string   `json:"access_scope"`
			TeamIDs     []string `json:"team_ids"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		access, err := s.database.SetSharedWorkspaceScope(c.r.Context(), c.userID, c.spaceID, c.id, body.AccessScope, body.TeamIDs)
		c.answerAccess(http.StatusOK, access, err)
	})
}

func (s *SharedWorkspaces) BatchInvite() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			Targets []db.SharedInviteTarget `json:"targets"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		result, err := s.database.BatchInviteSharedWorkspace(c.r.Context(), c.userID, c.spaceID, c.id, body.Targets)
		c.answerAccess(http.StatusCreated, result, err)
	})
}

func (s *SharedWorkspaces) CancelInvite() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		access, err := s.database.CancelSharedWorkspaceInvite(c.r.Context(), c.userID, c.spaceID, c.id, chi.URLParam(c.r, "inviteID"))
		c.answerAccess(http.StatusOK, access, err)
	})
}

func (s *SharedWorkspaces) RemoveAccessMember() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		access, err := s.database.RemoveSharedWorkspaceMember(c.r.Context(), c.userID, c.spaceID, c.id, chi.URLParam(c.r, "memberUserID"))
		c.answerAccess(http.StatusOK, access, err)
	})
}

func (s *SharedWorkspaces) AddAccessTeam() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			TeamID string `json:"team_id"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		access, err := s.database.AddSharedWorkspaceTeam(c.r.Context(), c.userID, c.spaceID, c.id, body.TeamID)
		c.answerAccess(http.StatusOK, access, err)
	})
}

func (s *SharedWorkspaces) RemoveAccessTeam() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		access, err := s.database.RemoveSharedWorkspaceTeam(c.r.Context(), c.userID, c.spaceID, c.id, chi.URLParam(c.r, "teamID"))
		c.answerAccess(http.StatusOK, access, err)
	})
}

func (s *SharedWorkspaces) IncomingInvites() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		invites, err := s.database.IncomingSharedWorkspaceInvites(c.r.Context(), c.userID)
		c.answerAccess(http.StatusOK, map[string]any{"invites": invites}, err)
	})
}

func (s *SharedWorkspaces) RespondInvite() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		action := chi.URLParam(c.r, "action")
		if action != "accept" && action != "decline" {
			c.answerAccess(0, nil, db.ErrSpaceInviteNotFound)
			return
		}
		accept := action == "accept"
		workspace, err := s.database.RespondSharedWorkspaceInvite(c.r.Context(), c.userID, chi.URLParam(c.r, "inviteID"), accept)
		if !accept {
			c.answerAccess(http.StatusNoContent, nil, err)
			return
		}
		c.answerAccess(http.StatusOK, workspace, err)
	})
}
