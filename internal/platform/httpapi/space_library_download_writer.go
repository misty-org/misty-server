package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpaceLibraryService) WriteDownload(w http.ResponseWriter, r *http.Request, download *db.LibraryDownload) {
	if s.egress != nil && !s.egress.Allow(RateLimitIdentity(r), download.ByteSize) {
		WriteQuotaExceeded(w)
		return
	}
	if !s.DirectTransfersActive() {
		writeLibraryError(w, ErrLibraryDirectTransferUnavailable)
		return
	}
	descriptor, err := s.Presigner.PresignGet(r.Context(), download.ObjectKey, download.Filename, s.Transfers.DownloadURLTTL)
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set(LibrarySignedDownloadHeader, "1")
	writeJSON(w, http.StatusOK, descriptor)
}
