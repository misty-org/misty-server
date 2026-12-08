package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxKeyBodyBytes = int64(4 << 20)

type ProjectKeyService struct {
	database *db.Database
}

func NewProjectKeyService(database *db.Database) *ProjectKeyService {
	return &ProjectKeyService{database: database}
}

func defaultZero(value string) string {
	if value == "" {
		return "0"
	}
	return value
}

func writeProjectError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrProjectNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrEpochRefused):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "key_rotation_needed"})
	default:
		writeSpaceError(w, err)
	}
}

func deviceOf(r *http.Request) string {
	return strings.ToLower(strings.TrimSpace(r.Header.Get(DeviceHeader)))
}

func writeKeyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrDeviceUntrusted):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_untrusted"})
	case errors.Is(err, db.ErrNoKeyPackage):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "no_key_package"})
	case errors.Is(err, db.ErrEpochStale):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "stale"})
	case errors.Is(err, db.ErrKeyGroupHeld):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "group_held"})
	default:
		writeProjectError(w, err)
	}
}

func (s *ProjectKeyService) ConfirmDevice() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Certificate []byte `json:"certificate"`
			Signature   []byte `json:"signature"`
		}
		if err := decodeOptionalJSON(w, r, &body, 16<<10); err != nil {
			return
		}
		if err := s.database.ConfirmAccountDevice(r.Context(), userID, body.Certificate, body.Signature); err != nil {
			writeKeyError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *ProjectKeyService) RecoveryKey() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			key, err := s.database.RecoverySealingKey(r.Context(), userID)
			if err != nil {
				writeKeyError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"sealing_key": key})
			return
		}
		if !requireDevice(w, r) {
			return
		}
		var body struct {
			SigningKey []byte `json:"signing_key"`
			SealingKey []byte `json:"sealing_key"`
			Signature  []byte `json:"signature"`
		}
		if err := decodeOptionalJSON(w, r, &body, 16<<10); err != nil {
			return
		}
		if err := s.database.SetRecoveryKey(r.Context(), userID, deviceOf(r), body.SigningKey, body.SealingKey, body.Signature); err != nil {
			writeKeyError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *ProjectKeyService) SealedProjectKeys() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		keys, err := s.database.SealedProjectKeys(r.Context(), userID)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
	}
}

func (s *ProjectKeyService) PutSealedProjectKey() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Epoch  int64  `json:"epoch"`
			Sealed []byte `json:"sealed"`
		}
		if err := decodeOptionalJSON(w, r, &body, 8<<10); err != nil {
			return
		}
		if err := s.database.PutSealedProjectKey(r.Context(), userID, chi.URLParam(r, "projectID"), body.Epoch, body.Sealed); err != nil {
			writeKeyError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *ProjectKeyService) PublishKeyPackages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body struct {
			Packages [][]byte `json:"packages"`
		}
		if err := decodeOptionalJSON(w, r, &body, maxKeyBodyBytes); err != nil {
			return
		}
		if err := s.database.PublishKeyPackages(r.Context(), userID, deviceOf(r), body.Packages); err != nil {
			writeKeyError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *ProjectKeyService) Keys() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		state, err := s.database.ProjectKeys(r.Context(), userID, chi.URLParam(r, "projectID"))
		if err != nil {
			writeKeyError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, state)
	}
}

func (s *ProjectKeyService) Genesis() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		mine, err := s.database.ClaimProjectGenesis(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"))
		if err != nil {
			writeKeyError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"mine": mine})
	}
}

func (s *ProjectKeyService) Restart() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body db.KeyRestart
		if err := decodeOptionalJSON(w, r, &body, 16<<10); err != nil {
			return
		}
		epoch, err := s.database.RestartProjectKeys(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"), body)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]int64{"epoch": epoch})
	}
}

func (s *ProjectKeyService) ClaimKeyPackage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body struct {
			UserID   string `json:"user_id"`
			DeviceID string `json:"device_id"`
		}
		if err := decodeOptionalJSON(w, r, &body, 4096); err != nil {
			return
		}
		pkg, err := s.database.ClaimKeyPackage(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"), body.UserID, body.DeviceID)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"package": pkg})
	}
}

func (s *ProjectKeyService) PostCommit() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body db.MLSCommit
		if err := decodeOptionalJSON(w, r, &body, maxKeyBodyBytes*4); err != nil {
			return
		}
		epoch, err := s.database.PostProjectCommit(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"), body)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]int64{"epoch": epoch})
	}
}

func (s *ProjectKeyService) Messages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		since, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("since")), 10, 64)
		if err != nil || since < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		messages, err := s.database.ProjectMLSMessages(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"), since)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
	}
}

func (s *ProjectKeyService) History() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		upTo, err := strconv.ParseInt(r.URL.Query().Get("up_to"), 10, 64)
		if err != nil || upTo < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		history, err := s.database.ProjectEpochHistory(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"), upTo)
		if err != nil {
			writeKeyError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"history": history})
	}
}
