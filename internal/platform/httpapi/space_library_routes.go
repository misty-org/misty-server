package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type libraryRoute func(w http.ResponseWriter, r *http.Request, userID, spaceID string)

func (s *SpaceLibraryService) inSpace(next libraryRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		next(w, r, userID, chi.URLParam(r, "spaceID"))
	}
}

func (s *SpaceLibraryService) InitiateUpload() http.HandlerFunc { return s.inSpace(s.initiateUpload) }
func (s *SpaceLibraryService) FinalizeUpload() http.HandlerFunc { return s.inSpace(s.finalizeUpload) }
func (s *SpaceLibraryService) AbortUpload() http.HandlerFunc    { return s.inSpace(s.abortUpload) }

func (s *SpaceLibraryService) DownloadAttachment() http.HandlerFunc {
	return s.inSpace(func(w http.ResponseWriter, r *http.Request, userID, spaceID string) {
		download, err := s.database.MessageAttachmentDownload(r.Context(), userID, spaceID, chi.URLParam(r, "attachmentID"))
		s.downloadAttachment(w, r, download, err)
	})
}

func (s *SpaceLibraryService) UpdateAttachment() http.HandlerFunc {
	return s.inSpace(func(w http.ResponseWriter, r *http.Request, userID, spaceID string) {
		var body struct {
			DisplayName *string `json:"display_name"`
			AltText     *string `json:"alt_text"`
			Spoiler     *bool   `json:"spoiler"`
			DurationMs  *int    `json:"duration_ms"`
			Waveform    []int   `json:"waveform"`
			Transcript  *string `json:"transcript"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if body.DisplayName != nil {
			clean := sanitizeLibraryFilename(*body.DisplayName)
			body.DisplayName = &clean
		}
		attachment, err := s.database.UpdateMessageAttachment(r.Context(), userID, spaceID, chi.URLParam(r, "attachmentID"), db.AttachmentUpdate{
			DisplayName: body.DisplayName,
			AltText:     body.AltText,
			Spoiler:     body.Spoiler,
			DurationMs:  body.DurationMs,
			Waveform:    body.Waveform,
			Transcript:  body.Transcript,
		})
		if err != nil {
			writeLibraryError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"attachment": attachment})
	})
}
