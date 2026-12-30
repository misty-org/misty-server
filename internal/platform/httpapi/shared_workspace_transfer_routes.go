package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (c sharedCall) answerTransfer(status int, value any, err error) {
	switch {
	case errors.Is(err, db.ErrSharedTransferNotFound):
		writeJSON(c.w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrSharedTransferPending):
		writeJSON(c.w, http.StatusConflict, map[string]string{"code": "transfer_pending"})
	case errors.Is(err, db.ErrSharedTransferExpired):
		writeJSON(c.w, http.StatusGone, map[string]string{"code": "transfer_expired"})
	default:
		c.answer(status, value, err)
	}
}

func (s *SharedWorkspaces) ListSpaceTransfers() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		transfers, err := s.database.ListSharedWorkspaceTransfers(c.r.Context(), c.userID, c.spaceID, "")
		c.answerTransfer(http.StatusOK, map[string]any{"transfers": transfers}, err)
	})
}

func (s *SharedWorkspaces) ListWorkspaceTransfers() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		transfers, err := s.database.ListSharedWorkspaceTransfers(c.r.Context(), c.userID, c.spaceID, c.id)
		c.answerTransfer(http.StatusOK, map[string]any{"transfers": transfers}, err)
	})
}

func (s *SharedWorkspaces) CreateTransfer() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body db.NewSharedTransfer
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		transfer, err := s.database.CreateSharedWorkspaceTransfer(c.r.Context(), c.userID, c.spaceID, c.id, body)
		c.answerTransfer(http.StatusCreated, transfer, err)
	})
}

func (s *SharedWorkspaces) AcceptTransfer() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		workspace, transfer, err := s.database.AcceptSharedWorkspaceTransfer(c.r.Context(), c.userID, c.spaceID, chi.URLParam(c.r, "transferID"))
		c.answerTransfer(http.StatusOK, map[string]any{"workspace": workspace, "transfer": transfer}, err)
	})
}

func (s *SharedWorkspaces) DeclineTransfer() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		transfer, err := s.database.DeclineSharedWorkspaceTransfer(c.r.Context(), c.userID, c.spaceID, chi.URLParam(c.r, "transferID"))
		c.answerTransfer(http.StatusOK, transfer, err)
	})
}

func (s *SharedWorkspaces) CancelTransfer() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		transfer, err := s.database.CancelSharedWorkspaceTransfer(c.r.Context(), c.userID, c.spaceID, chi.URLParam(c.r, "transferID"))
		c.answerTransfer(http.StatusOK, transfer, err)
	})
}
