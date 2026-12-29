package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxMemoryFileRequestBytes = 128 << 10

type memoryCaller struct {
	UserID string
	IsBot  bool
	BotID  string
	JobID  string
	// SessionID is the chat of an agent's run.
	SessionID string
	// AllowedSpaceIDs is nil for every Space.
	AllowedSpaceIDs []string
}

func (c memoryCaller) allowsSpace(spaceID string) bool {
	if !c.IsBot || c.AllowedSpaceIDs == nil {
		return true
	}
	return slices.Contains(c.AllowedSpaceIDs, spaceID)
}

// allowsFile holds for a How-to of an allowed Space. One without a Space takes a run that isn't held to some.
func (c memoryCaller) allowsFile(spaceID *string) bool {
	if spaceID == nil {
		return c.allowsSpace("")
	}
	return c.allowsSpace(*spaceID)
}

func (c memoryCaller) hasNoSpaces() bool {
	return c.IsBot && c.AllowedSpaceIDs != nil && len(c.AllowedSpaceIDs) == 0
}

func authenticateMemoryCaller(w http.ResponseWriter, r *http.Request, database *db.Database) (memoryCaller, bool) {
	userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
	if !ok {
		return memoryCaller{}, false
	}
	if rp != nil {
		return memoryCaller{
			UserID:          rp.OwnerUserID,
			IsBot:           true,
			BotID:           rp.BotID,
			JobID:           rp.JobID,
			SessionID:       rp.SessionID,
			AllowedSpaceIDs: rp.AllowedSpaceIDs,
		}, true
	}
	return memoryCaller{UserID: userID}, true
}

func writeMemoryFileError(w http.ResponseWriter, err error, current any) {
	var runErr *db.RunDecisionError
	switch {
	case errors.As(err, &runErr):
		writeRunRefusal(w, runErr.Decision)
	case errors.Is(err, db.ErrMemoryInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrMemoryFileTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "memory_file_too_large"})
	case errors.Is(err, db.ErrMemoryQuotaExceeded):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "memory_quota_exceeded"})
	case errors.Is(err, db.ErrMemorySecretDetected):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "memory_secret_detected"})
	case errors.Is(err, db.ErrMemoryNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrMemoryConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "version_conflict", "current": current})
	default:
		writeSpaceError(w, err)
	}
}

func boolQueryParam(raw string) bool {
	return raw == "1" || strings.EqualFold(raw, "true")
}

func ListMemoryFiles(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(q.Get("space_id"))
		}
		if caller.hasNoSpaces() {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		if spaceID != "" && !caller.allowsSpace(spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		excludeTeammates := false
		if raw := strings.TrimSpace(q.Get("include_teammates")); raw == "0" || strings.EqualFold(raw, "false") {
			excludeTeammates = true
		}
		files, more, err := database.ListMemoryFilesPart(r.Context(), caller.UserID, db.ListMemoryFilesFilter{
			SpaceID:          spaceID,
			Prefix:           strings.TrimSpace(q.Get("prefix")),
			IncludeTrashed:   boolQueryParam(q.Get("include_trashed")),
			OnlyTrashed:      boolQueryParam(q.Get("only_trashed")),
			OnlyDeparted:     boolQueryParam(q.Get("only_departed")),
			ExcludeTeammates: excludeTeammates,
			Window:           listWindow(r),
		})
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		if caller.IsBot {
			filtered := make([]db.MemoryFile, 0, len(files))
			for _, f := range files {
				if caller.allowsFile(f.SpaceID) {
					filtered = append(filtered, f)
				}
			}
			files = filtered
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"files": files, "more": more})
	}
}

func GetMemoryFile(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		file, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		if caller.IsBot {
			if !caller.allowsFile(file.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		writeJSON(w, http.StatusOK, struct {
			*db.MemoryFile
			Mine bool `json:"mine"`
		}{file, file.OwnerUserID == caller.UserID})
	}
}

func ListMemoryFileVersions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		if caller.IsBot {
			file, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
			if err != nil {
				writeMemoryFileError(w, err, nil)
				return
			}
			if !caller.allowsFile(file.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		versions, err := database.ListMemoryFileVersions(r.Context(), caller.UserID, fileID)
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
	}
}

func SearchMemoryFiles(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(q.Get("space_id"))
		}
		if caller.hasNoSpaces() {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		if spaceID != "" && !caller.allowsSpace(spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		includeTeammates := true
		if raw := strings.TrimSpace(q.Get("include_teammates")); raw == "0" || strings.EqualFold(raw, "false") {
			includeTeammates = false
		}
		limit := 20
		if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 {
				writeMemoryFileError(w, db.ErrMemoryInvalid, nil)
				return
			}
			limit = parsed
		}
		hits, err := database.SearchMemoryFiles(r.Context(), caller.UserID, q.Get("q"), spaceID, includeTeammates, limit)
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		if caller.IsBot {
			filtered := make([]db.MemoryFileSearchHit, 0, len(hits))
			for _, h := range hits {
				if caller.allowsFile(h.SpaceID) {
					filtered = append(filtered, h)
				}
			}
			hits = filtered
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
	}
}

func WriteMemoryFile(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		var body struct {
			SpaceID         string `json:"space_id"`
			Path            string `json:"path"`
			Content         string `json:"content"`
			ExpectedVersion int64  `json:"expected_version"`
			Origin          string `json:"origin"`
			SourceDetail    string `json:"source_detail"`
		}
		if decodeJSONUpTo(w, r, &body, maxMemoryFileRequestBytes) != nil {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(body.SpaceID)
		}
		if caller.hasNoSpaces() {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		if spaceID != "" && !caller.allowsSpace(spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		if caller.IsBot && fileID != "" {
			cur, err := database.GetMemoryFile(r.Context(), caller.UserID, fileID)
			if err != nil {
				writeMemoryFileError(w, err, nil)
				return
			}
			if !caller.allowsFile(cur.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
		}
		writerKind, writerID := "user", caller.UserID
		origin := strings.TrimSpace(body.Origin)
		if caller.IsBot {
			writerKind, writerID = "bot", caller.BotID
			if origin == "" || origin == "you" {
				origin = "agent"
			}
		}
		file, created, err := database.WriteMemoryFile(r.Context(), caller.UserID, db.WriteMemoryFileInput{
			FileID:          fileID,
			SpaceID:         spaceID,
			Path:            body.Path,
			Content:         body.Content,
			ExpectedVersion: body.ExpectedVersion,
			WriterKind:      writerKind,
			WriterID:        writerID,
			Origin:          origin,
			SourceDetail:    body.SourceDetail,
		})
		if err != nil {
			writeMemoryFileError(w, err, file)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, file.ServerID)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, file)
	}
}
