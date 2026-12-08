package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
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
