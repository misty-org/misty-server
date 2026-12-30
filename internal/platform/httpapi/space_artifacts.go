package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	DeviceHeader                 = "X-Misty-Device"
	artifactSingleUploadMaxBytes = int64(100 << 20)
	artifactMinPartBytes         = int64(64 << 20)
	artifactMaxParts             = 10000
	artifactUploadLifetime       = 24 * time.Hour
	artifactPartURLTTL           = 60 * time.Minute
	artifactDownloadURLTTL       = 15 * time.Minute
	maxArtifactCompleteBodyBytes = 2 << 20
	maxArtifactBodyBytes         = 16 << 10
	artifactStoreConcurrency     = 16
)

type SpaceArtifactService struct {
	database     *db.Database
	Store        LibraryObjectStore
	Presigner    LibraryObjectPresigner
	Multipart    LibraryMultipartUploader
	UploadURLTTL time.Duration
}

func NewSpaceArtifactService(database *db.Database, store LibraryObjectStore) (*SpaceArtifactService, error) {
	if database == nil || store == nil {
		return nil, errors.New("artifact database and object store are required")
	}
	ttls := DefaultTransferTTLs()
	if _, err := validatePresignTTL(ttls.UploadURLTTL); err != nil {
		return nil, err
	}
	service := &SpaceArtifactService{database: database, Store: store, UploadURLTTL: ttls.UploadURLTTL}
	if presigner, ok := store.(LibraryObjectPresigner); ok {
		service.Presigner = presigner
	}
	if multipart, ok := store.(LibraryMultipartUploader); ok {
		service.Multipart = multipart
	}
	return service, nil
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return rejectInvalidJSON(w)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return rejectInvalidJSON(w)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return rejectInvalidJSON(w)
	}
	return nil
}

func writeArtifactError(w http.ResponseWriter, err error) {
	var stale db.ArtifactStaleError
	switch {
	case errors.As(err, &stale):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "version_conflict", "last_version": stale.Revision})
	case errors.Is(err, db.ErrArtifactNotFound), errors.Is(err, db.ErrLibraryNotFound), errors.Is(err, ErrLibraryObjectNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrSpaceStorageLimit), errors.Is(err, db.ErrLibraryQuota):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "storage_limit", "code": "storage_limit"})
	case errors.Is(err, ErrLibraryDirectTransferUnavailable), errors.Is(err, errLibraryMultipartUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "direct_transfer_unavailable"})
	default:
		for code, known := range map[string]error{
			"id_taken": db.ErrArtifactIDTaken, "current_version": db.ErrArtifactCurrentVersion,
			"blob_missing": db.ErrArtifactBlobMissing, "upload_incomplete": db.ErrArtifactUploadIncomplete,
			"upload_conflict": db.ErrLibraryConflict, "in_trash": db.ErrArtifactTrashed,
		} {
			if errors.Is(err, known) {
				writeJSON(w, http.StatusConflict, map[string]string{"code": code})
				return
			}
		}
		writeSpaceError(w, err)
	}
}

func artifactVersionParam(w http.ResponseWriter, value string) (int64, bool) {
	version, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || version < 1 {
		writeArtifactError(w, db.ErrLibraryInvalid)
		return 0, false
	}
	return version, true
}

func (s *SpaceArtifactService) cleanUpObjects(ctx context.Context, deleteKeys, retireKeys []string) {
	ctx = context.WithoutCancel(ctx)
	if len(retireKeys) > 0 {
		retired, err := s.database.RetireArtifactBlobs(ctx, retireKeys)
		if err != nil {
			log.Printf("artifact blob retirement: %v", err)
		}
		deleteKeys = append(deleteKeys, retired...)
	}
	var wait sync.WaitGroup
	slots := make(chan struct{}, artifactStoreConcurrency)
	for _, key := range deleteKeys {
		wait.Add(1)
		slots <- struct{}{}
		go func(key string) {
			defer func() { <-slots; wait.Done() }()
			if err := s.Store.Delete(ctx, key); err != nil && !errors.Is(err, ErrLibraryObjectNotFound) {
				log.Printf("artifact object delete: %v", err)
			}
		}(key)
	}
	wait.Wait()
}

// PurgeTrash deletes for good what has been in Trash for 30 days.
func (s *SpaceArtifactService) PurgeTrash(ctx context.Context, limit int) (int, error) {
	retire, purged, err := s.database.PurgeTrashedArtifacts(ctx, limit)
	s.cleanUpObjects(ctx, nil, retire)
	return purged, err
}

func (s *SpaceArtifactService) ListArtifacts() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		query := r.URL.Query()
		filter := db.ArtifactFilter{
			Cursor:   query.Get("cursor"),
			Trash:    query.Get("trash") == "1",
			TaskID:   strings.TrimSpace(query.Get("task_id")),
			ThreadID: strings.TrimSpace(query.Get("thread_id")),
			DocType:  strings.TrimSpace(query.Get("doc_type")),
		}
		if raw := query.Get("limit"); raw != "" {
			limit, err := strconv.Atoi(raw)
			if err != nil {
				writeArtifactError(w, db.ErrLibraryInvalid)
				return
			}
			filter.Limit = limit
		}
		page, err := s.database.Artifacts(r.Context(), userID, chi.URLParam(r, "spaceID"), filter)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, page)
	}
}

func (s *SpaceArtifactService) GetArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		artifact, err := s.database.Artifact(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"))
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, artifact)
	}
}

func (s *SpaceArtifactService) CreateArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		var body struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			MIME     string `json:"mime"`
			Path     string `json:"path"`
			UploadID string `json:"upload_id"`

			Notebook            bool    `json:"notebook"`
			NotebookID          string  `json:"notebook_id"`
			ParentArtifactID    string  `json:"parent_artifact_id"`
			DocType             string  `json:"doc_type"`
			TaskID              string  `json:"task_id"`
			ThreadID            string  `json:"thread_id"`
			PageID              string  `json:"page_id"`
			Shared              *bool   `json:"shared"`
			Icon                string  `json:"icon"`
			Position            float64 `json:"position"`
			ActorKind           string  `json:"actor_kind"`
			ActorAgentLabel     string  `json:"actor_agent_label"`
			ActorConversationID string  `json:"actor_conversation_id"`
		}
		if decodeJSONUpTo(w, r, &body, maxArtifactBodyBytes) != nil {
			return
		}
		if _, ok := RunPassFromContext(r.Context()); ok && strings.TrimSpace(body.ID) == "" {
			// An app names what it makes, so making it again is safe. An agent has its request's key for that.
			body.ID = "art_" + uuid.NewString()
		}
		spaceID := chi.URLParam(r, "spaceID")
		uploadID := strings.TrimSpace(body.UploadID)
		s.landArtifactUpload(r, userID, spaceID, uploadID)
		result, err := s.database.CreateArtifact(r.Context(), db.ArtifactCreateInput{
			UserID: userID, SpaceID: spaceID, ID: strings.TrimSpace(body.ID), Name: body.Name, MIME: body.MIME, Path: body.Path,
			UploadID: uploadID, Notebook: body.Notebook, NotebookID: strings.TrimSpace(body.NotebookID),
			ParentArtifactID: strings.TrimSpace(body.ParentArtifactID), DocType: strings.TrimSpace(body.DocType),
			TaskID: strings.TrimSpace(body.TaskID), ThreadID: strings.TrimSpace(body.ThreadID),
			PageID: strings.TrimSpace(body.PageID), Shared: body.Shared, Icon: body.Icon, Position: body.Position,
			ActorKind: strings.TrimSpace(body.ActorKind), ActorAgentLabel: strings.TrimSpace(body.ActorAgentLabel),
			ActorConversationID: strings.TrimSpace(body.ActorConversationID),
		})
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		s.cleanUpObjects(r.Context(), result.DiscardKeys, nil)
		status := http.StatusCreated
		if !result.Created {
			status = http.StatusOK
		}
		writeJSON(w, status, result.Artifact)
	}
}

func (s *SpaceArtifactService) UpdateArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		var body struct {
			Name             *string  `json:"name"`
			Path             *string  `json:"path"`
			Icon             *string  `json:"icon"`
			Position         *float64 `json:"position"`
			NotebookID       *string  `json:"notebook_id"`
			ParentArtifactID *string  `json:"parent_artifact_id"`
			DocType          *string  `json:"doc_type"`
			TaskID           *string  `json:"task_id"`
			ThreadID         *string  `json:"thread_id"`
			Shared           *bool    `json:"shared"`
			Trashed          *bool    `json:"trashed"`
		}
		if decodeJSONUpTo(w, r, &body, maxArtifactBodyBytes) != nil {
			return
		}
		artifact, err := s.database.UpdateArtifact(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"),
			db.ArtifactPatch{Name: body.Name, Path: body.Path, Icon: body.Icon, Position: body.Position,
				NotebookID: body.NotebookID, ParentArtifactID: body.ParentArtifactID, DocType: body.DocType,
				TaskID: body.TaskID, ThreadID: body.ThreadID, Shared: body.Shared, Trashed: body.Trashed})
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, artifact)
	}
}

func (s *SpaceArtifactService) DeleteArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		retire, err := s.database.DeleteArtifact(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"))
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		s.cleanUpObjects(r.Context(), nil, retire)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpaceArtifactService) AddArtifactVersion() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		var body struct {
			UploadID            string `json:"upload_id"`
			Version             int64  `json:"version"`
			ActorKind           string `json:"actor_kind"`
			ActorAgentLabel     string `json:"actor_agent_label"`
			ActorConversationID string `json:"actor_conversation_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		uploadID := strings.TrimSpace(body.UploadID)
		s.landArtifactUpload(r, userID, spaceID, uploadID)
		result, err := s.database.AddArtifactVersion(r.Context(), db.ArtifactVersionInput{
			UserID: userID, SpaceID: spaceID, ArtifactID: chi.URLParam(r, "artifactID"), UploadID: uploadID,
			Version: body.Version, ActorKind: strings.TrimSpace(body.ActorKind),
			ActorAgentLabel: strings.TrimSpace(body.ActorAgentLabel), ActorConversationID: strings.TrimSpace(body.ActorConversationID),
		})
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		s.cleanUpObjects(r.Context(), result.DiscardKeys, nil)
		writeJSON(w, http.StatusOK, result.Artifact)
	}
}

func (s *SpaceArtifactService) ArtifactVersions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		versions, err := s.database.ArtifactVersions(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"))
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
	}
}

func (s *SpaceArtifactService) ArtifactContent() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		version := int64(0)
		if raw := r.URL.Query().Get("version"); raw != "" {
			if version, ok = artifactVersionParam(w, raw); !ok {
				return
			}
		}
		artifact, content, err := s.database.ArtifactContent(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"), version)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if s.Presigner != nil {
			signed, err := s.Presigner.PresignGet(r.Context(), content.BlobKey, artifact.Name, artifactDownloadURLTTL)
			if err != nil {
				writeArtifactError(w, err)
				return
			}
			http.Redirect(w, r, signed.URL, http.StatusFound)
			return
		}
		body, _, err := s.Store.Open(r.Context(), content.BlobKey)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		defer body.Close()
		// Match presigned object storage. MIME metadata on an artifact is user supplied.
		w.Header().Set("Content-Type", db.ArtifactBlobMIME)
		w.Header().Set("Content-Length", strconv.FormatInt(content.Size, 10))
		w.Header().Set("Content-Disposition", safeContentDisposition(artifact.Name))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, body)
	}
}

func (s *SpaceArtifactService) RestoreArtifactVersion() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		version, ok := artifactVersionParam(w, chi.URLParam(r, "version"))
		if !ok {
			return
		}
		artifact, err := s.database.RestoreArtifactVersion(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"), version)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, artifact)
	}
}

func (s *SpaceArtifactService) DeleteArtifactVersion() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		version, ok := artifactVersionParam(w, chi.URLParam(r, "version"))
		if !ok {
			return
		}
		retire, err := s.database.DeleteArtifactVersion(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"), version)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		s.cleanUpObjects(r.Context(), nil, retire)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpaceArtifactService) ClearArtifactVersions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		result, err := s.database.ClearArtifactVersions(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"))
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		s.cleanUpObjects(r.Context(), nil, result.RetireKeys)
		writeJSON(w, http.StatusOK, result.Artifact)
	}
}
