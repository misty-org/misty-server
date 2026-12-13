package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) ChannelDevices() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		result, err := s.database.ChannelDevices(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func (s *SpacesService) ChannelHosting(realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			DeviceID    string `json:"device_id"`
			TakeRuns    bool   `json:"take_runs"`
			HostingMode string `json:"hosting_mode"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		deviceID := body.DeviceID
		if deviceID == "" {
			if deviceID, ok = sessionDevice(w, r, s.database, userID); !ok {
				return
			}
		}
		result, err := s.database.SetChannelHosting(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"),
			deviceID, body.TakeRuns, body.HostingMode)
		if errors.Is(err, db.ErrDeviceNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "unknown_device"})
			return
		}
		if errors.Is(err, db.ErrAgentProjectMember) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "project_member_required"})
			return
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if body.TakeRuns && realtime != nil && deviceID != "" {
			go realtime.announceQueueTargets(userID, deviceID)
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func (s *SpacesService) ChannelDefaultDevice() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			DeviceID string `json:"device_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		result, err := s.database.SetChannelDefaultDevice(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body.DeviceID)
		if errors.Is(err, db.ErrChannelHostingOff) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "hosting_off"})
			return
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
