package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxOwnerPageHTTPBody = 320 << 10

// listWindow is the part of a long list a request asks for, with limit and offset. An answer says when there is more.
func listWindow(r *http.Request) db.ListWindow {
	query := r.URL.Query()
	limit, _ := strconv.Atoi(query.Get("limit"))
	offset, _ := strconv.Atoi(query.Get("offset"))
	return db.ListWindow{Limit: limit, Offset: offset}
}

func ListOwnerPages(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		includeTrashed := q.Get("include_trashed") == "true" || q.Get("include_trashed") == "1"
		pages, more, err := database.ListPages(r.Context(), userID, q.Get("bot_id"), includeTrashed, listWindow(r))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"pages": pages, "more": more})
	}
}

func CreateOwnerPage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID              string          `json:"id"`
			BotID           string          `json:"bot_id"`
			JobID           string          `json:"job_id"`
			CalendarEventID string          `json:"calendar_event_id"`
			Title           string          `json:"title"`
			Body            string          `json:"body"`
			SourcesJSON     json.RawMessage `json:"sources_json"`
			NotCheckedJSON  json.RawMessage `json:"not_checked_json"`
			Origin          string          `json:"origin"`
			SourceDetail    string          `json:"source_detail"`
			TaintPrivate    bool            `json:"taint_private"`
			TaintOutside    bool            `json:"taint_outside"`
		}
		if decodeJSONUpTo(w, r, &body, maxOwnerPageHTTPBody) != nil {
			return
		}
		if rp != nil {
			body.BotID = rp.BotID
			body.JobID = rp.JobID
			if body.Origin == "" {
				body.Origin = "agent"
			}
		} else if body.Origin == "" {
			body.Origin = "you"
		}
		page, err := database.CreatePage(r.Context(), userID, db.CreateOwnerPageInput{
			ID: body.ID, BotID: body.BotID, JobID: body.JobID,
			CalendarEventID: body.CalendarEventID, IsBot: rp != nil,
			Title: body.Title, Body: body.Body,
			SourcesJSON: firstRawJSON(body.SourcesJSON), NotCheckedJSON: firstRawJSON(body.NotCheckedJSON),
			Origin: body.Origin, SourceDetail: body.SourceDetail,
			TaintPrivate: body.TaintPrivate, TaintOutside: body.TaintOutside,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, page)
	}
}

func GetOwnerPage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		page, err := database.GetPage(r.Context(), userID, chi.URLParam(r, "pageID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, page)
	}
}

func UpdateOwnerPage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Title            *string         `json:"title"`
			Body             *string         `json:"body"`
			SourcesJSON      json.RawMessage `json:"sources_json"`
			NotCheckedJSON   json.RawMessage `json:"not_checked_json"`
			ExpectedRevision int64           `json:"expected_revision"`
		}
		if decodeJSONUpTo(w, r, &body, maxOwnerPageHTTPBody) != nil {
			return
		}
		page, err := database.UpdatePage(r.Context(), userID, chi.URLParam(r, "pageID"), db.UpdateOwnerPageInput{
			Title: body.Title, Body: body.Body, SourcesJSON: firstRawJSON(body.SourcesJSON),
			NotCheckedJSON: firstRawJSON(body.NotCheckedJSON), ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeBotError(w, err, page)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}

func TrashOwnerPage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		if err := database.TrashPage(r.Context(), userID, chi.URLParam(r, "pageID")); err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func RestoreOwnerPage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		page, err := database.RestorePage(r.Context(), userID, chi.URLParam(r, "pageID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}

func sanitizeMarkdownFilename(title string) string {
	clean := strings.TrimSpace(strings.NewReplacer("/", "-", "\\", "-").Replace(title))
	if clean == "" {
		clean = "page"
	}
	if !strings.HasSuffix(strings.ToLower(clean), ".md") {
		clean += ".md"
	}
	if len(clean) > 200 {
		clean = clean[:197] + ".md"
	}
	return clean
}

// PublishOwnerPageToLibrary copies a private owner page into a shared Space's Library. A run always needs its owner's
// yes for it.
func PublishOwnerPageToLibrary(database *db.Database, store LibraryObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "library_unavailable"})
			return
		}
		var body struct {
			SpaceID string `json:"space_id"`
			Name    string `json:"name"`
			Path    string `json:"path"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		spaceID := strings.TrimSpace(body.SpaceID)
		if spaceID == "" {
			writeBotError(w, db.ErrOwnerSyncInvalid, nil)
			return
		}
		pageID := chi.URLParam(r, "pageID")
		page, err := database.GetPage(r.Context(), userID, pageID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		if page.TrashedAt != nil {
			writeBotError(w, db.ErrOwnerSyncNotFound, nil)
			return
		}
		content := []byte("# " + page.Title + "\n\n" + page.Body)
		if strings.HasPrefix(strings.TrimSpace(page.Body), "# ") {
			content = []byte(page.Body)
		}
		if len(content) == 0 {
			content = []byte("# " + page.Title + "\n")
		}
		sum := sha256.Sum256(content)
		digest := hex.EncodeToString(sum[:])

		start, err := database.StartArtifactUpload(r.Context(), userID, spaceID, digest, int64(len(content)), time.Now().UTC().Add(15*time.Minute))
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		if !start.Present {
			meta := LibraryObjectMetadata{ByteSize: int64(len(content)), SHA256: digest, MIMEType: db.ArtifactBlobMIME}
			if err := store.Put(r.Context(), start.Upload.ObjectKey, bytes.NewReader(content), meta); err != nil {
				_ = database.RejectArtifactUpload(r.Context(), userID, spaceID, start.Upload.ID)
				writeArtifactError(w, err)
				return
			}
			if err := database.MarkArtifactUploadLanded(r.Context(), userID, spaceID, start.Upload.ID); err != nil {
				writeArtifactError(w, err)
				return
			}
		}
		name := strings.TrimSpace(body.Name)
		if name == "" {
			name = sanitizeMarkdownFilename(page.Title)
		}
		shared := true
		created, err := database.CreateArtifact(r.Context(), db.ArtifactCreateInput{
			UserID:   userID,
			SpaceID:  spaceID,
			ID:       "art_" + uuid.NewString(),
			Name:     name,
			MIME:     "text/markdown",
			Path:     strings.TrimSpace(body.Path),
			UploadID: start.Upload.ID,
			Shared:   &shared,
		})
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		updatedPage, err := database.MarkPagePublishedToLibrary(r.Context(), userID, pageID, spaceID, created.Artifact.ID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"page":     updatedPage,
			"artifact": created.Artifact,
		})
	}
}
