package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func CheckMemoryFile(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		if caller.IsBot {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_cannot_check_memory"})
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		var body struct {
			ExpectedVersion int64 `json:"expected_version"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		file, err := database.CheckMemoryFile(r.Context(), caller.UserID, fileID, body.ExpectedVersion)
		if err != nil {
			writeMemoryFileError(w, err, file)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		writeJSON(w, http.StatusOK, file)
	}
}

func SetMemoryFilePublic(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		var body struct {
			IsPublic        bool  `json:"is_public"`
			ExpectedVersion int64 `json:"expected_version"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if caller.IsBot && body.IsPublic {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_cannot_publish_memory"})
			return
		}
		if caller.IsBot {
			cur, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
			if err != nil {
				writeMemoryFileError(w, err, nil)
				return
			}
			if cur.SpaceID == nil || !caller.allowsSpace(*cur.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		file, err := database.SetMemoryFilePublic(r.Context(), caller.UserID, fileID, body.ExpectedVersion, body.IsPublic)
		if err != nil {
			writeMemoryFileError(w, err, file)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		writeJSON(w, http.StatusOK, file)
	}
}

func MakeMemoryFolderAllPrivate(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		var body struct {
			SpaceID string `json:"space_id"`
			Prefix  string `json:"prefix"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(body.SpaceID)
		}
		if !caller.allowsSpace(spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		updated, err := database.MakeFolderAllPrivate(r.Context(), caller.UserID, spaceID, body.Prefix)
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
	}
}

func MoveMemoryFile(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		var body struct {
			TargetSpaceID   string `json:"target_space_id"`
			TargetPath      string `json:"target_path"`
			ExpectedVersion int64  `json:"expected_version"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if !caller.allowsSpace(strings.TrimSpace(body.TargetSpaceID)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		if caller.IsBot {
			cur, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
			if err != nil {
				writeMemoryFileError(w, err, nil)
				return
			}
			if cur.SpaceID == nil || !caller.allowsSpace(*cur.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		file, err := database.MoveMemoryFile(r.Context(), caller.UserID, fileID, body.TargetSpaceID, body.TargetPath, body.ExpectedVersion)
		if err != nil {
			writeMemoryFileError(w, err, file)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		writeJSON(w, http.StatusOK, file)
	}
}

func TrashMemoryFile(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		var body struct {
			ExpectedVersion int64 `json:"expected_version"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if caller.IsBot {
			cur, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
			if err != nil {
				writeMemoryFileError(w, err, nil)
				return
			}
			if cur.SpaceID == nil || !caller.allowsSpace(*cur.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		file, err := database.TrashMemoryFile(r.Context(), caller.UserID, fileID, body.ExpectedVersion)
		if err != nil {
			writeMemoryFileError(w, err, file)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		writeJSON(w, http.StatusOK, file)
	}
}

func RestoreMemoryFile(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		var body struct {
			ExpectedVersion int64 `json:"expected_version"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if caller.IsBot {
			cur, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
			if err != nil {
				writeMemoryFileError(w, err, nil)
				return
			}
			if cur.SpaceID == nil || !caller.allowsSpace(*cur.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		file, err := database.RestoreMemoryFile(r.Context(), caller.UserID, fileID, body.ExpectedVersion)
		if err != nil {
			writeMemoryFileError(w, err, file)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		writeJSON(w, http.StatusOK, file)
	}
}

func EmptyMemoryTrash(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		if caller.IsBot {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_cannot_empty_trash"})
			return
		}
		var body struct {
			SpaceID string `json:"space_id"`
		}
		if err := decodeOptionalJSON(w, r, &body, maxJSONBodyBytes); err != nil {
			return
		}
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(body.SpaceID)
		}
		deleted, err := database.EmptyMemoryTrash(r.Context(), caller.UserID, spaceID)
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
	}
}
