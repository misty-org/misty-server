package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func reportQuery(r *http.Request) db.ReportQuery {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return db.ReportQuery{Status: r.URL.Query().Get("status"), Before: before, Limit: limit}
}

// CreateReport files a member's report. Reporting the same thing again while that report is open
// returns it with 200 instead of 201.
func (s *SpacesService) CreateReport() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			MessageID      string `json:"message_id"`
			UserID         string `json:"user_id"`
			ConversationID string `json:"conversation_id"`
			Reason         string `json:"reason"`
			Note           string `json:"note"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		report, created, err := s.database.CreateSpaceReport(r.Context(), userID, chi.URLParam(r, "spaceID"), db.NewSpaceReport(body))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, map[string]any{"report": report, "created": created})
	}
}

func (s *SpacesService) Reports() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		reports, err := s.database.SpaceReports(r.Context(), userID, chi.URLParam(r, "spaceID"), reportQuery(r))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"reports": reports})
	}
}

func (s *SpacesService) SettleReport() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		status, ok := settledStatus(w, r)
		if !ok {
			return
		}
		report, err := s.database.SettleSpaceReport(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "reportID"), status)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"report": report})
	}
}

func settledStatus(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Status string `json:"status"`
	}
	err := decodeJSON(w, r, &body)
	return body.Status, err == nil
}

func (s *SpaceLibraryService) DownloadReportFile() http.HandlerFunc {
	return s.inSpace(func(w http.ResponseWriter, r *http.Request, userID, spaceID string) {
		download, err := s.database.SpaceReportFile(r.Context(), userID, spaceID, chi.URLParam(r, "reportID"), chi.URLParam(r, "fileID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		s.WriteDownload(w, r, download)
	})
}

// OperatorReports serves every report on the server, and is the only way to reach the ones made in
// direct and group chats.
type OperatorReports struct {
	database *db.Database
	library  *SpaceLibraryService
}

func NewOperatorReports(database *db.Database, library *SpaceLibraryService) *OperatorReports {
	return &OperatorReports{database: database, library: library}
}

func (o *OperatorReports) Mount(r chi.Router) {
	r.Get("/reports", o.list)
	r.Patch("/reports/{reportID}", o.settle)
	if o.library != nil {
		r.Get("/reports/{reportID}/files/{fileID}", o.downloadFile)
	}
}

func (o *OperatorReports) list(w http.ResponseWriter, r *http.Request) {
	query := reportQuery(r)
	query.SpaceID = r.URL.Query().Get("space_id")
	reports, err := o.database.OperatorReports(r.Context(), query)
	if err != nil {
		writeSpaceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": reports})
}

func (o *OperatorReports) settle(w http.ResponseWriter, r *http.Request) {
	status, ok := settledStatus(w, r)
	if !ok {
		return
	}
	report, err := o.database.SettleOperatorReport(r.Context(), chi.URLParam(r, "reportID"), status)
	if err != nil {
		writeSpaceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": report})
}

func (o *OperatorReports) downloadFile(w http.ResponseWriter, r *http.Request) {
	download, err := o.database.OperatorReportFile(r.Context(), chi.URLParam(r, "reportID"), chi.URLParam(r, "fileID"))
	if err != nil {
		writeSpaceError(w, err)
		return
	}
	o.library.WriteDownload(w, r, download)
}
