package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/projectrepo"
)

const maxBranchUpdateBodyBytes = int64(projectrepo.MaxRecordBytes*2 + 4096)

var packIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ProjectRepoService struct {
	database *db.Database
	store    LibraryObjectStore
}

func NewProjectRepoService(database *db.Database, store LibraryObjectStore) (*ProjectRepoService, error) {
	if database == nil || store == nil {
		return nil, errors.New("project repositories need a database and an object store")
	}
	return &ProjectRepoService{database: database, store: store}, nil
}

func writeProjectRepoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrProjectNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrEpochRefused):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "key_rotation_needed"})
	case errors.Is(err, db.ErrPackExists):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "pack_exists"})
	case errors.Is(err, projectrepo.ErrStale), errors.Is(err, projectrepo.ErrSourceStale):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "stale"})
	case errors.Is(err, projectrepo.ErrMalformed), errors.Is(err, projectrepo.ErrUnknownPack):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_update"})
	case errors.Is(err, projectrepo.ErrBadSignature), errors.Is(err, projectrepo.ErrDeviceRefused):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_refused"})
	case errors.Is(err, projectrepo.ErrBranchForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "branch_forbidden"})
	case errors.Is(err, projectrepo.ErrMainProtected):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "main_protected"})
	case errors.Is(err, projectrepo.ErrApprovals):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "approvals_required"})
	case errors.Is(err, projectrepo.ErrNotMember):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	default:
		writeSpaceError(w, err)
	}
}

func (s *ProjectRepoService) UploadPack() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		projectID, packID := chi.URLParam(r, "projectID"), chi.URLParam(r, "packID")
		if !packIDPattern.MatchString(packID) || r.ContentLength <= 0 || r.ContentLength > db.MaxProjectPackBytes {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_pack"})
			return
		}
		deviceID := r.Header.Get(DeviceHeader)
		key := db.ProjectPackObjectKey(projectID, packID)
		if _, err := s.database.ProjectPackForMember(r.Context(), userID, projectID, packID); err == nil {
			writeProjectRepoError(w, db.ErrPackExists)
			return
		}
		limited := http.MaxBytesReader(w, r.Body, r.ContentLength)
		header := make([]byte, projectrepo.PackHeaderSize)
		if _, err := io.ReadFull(limited, header); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_pack"})
			return
		}
		epoch, ok := projectrepo.PackEpoch(header)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_pack"})
			return
		}
		hash := sha256.New()
		body := io.TeeReader(io.MultiReader(bytes.NewReader(header), limited), hash)
		if err := s.store.Put(r.Context(), key, body, LibraryObjectMetadata{ByteSize: r.ContentLength, SHA256: packID, MIMEType: db.ArtifactBlobMIME}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "upload_failed"})
			return
		}
		if hex.EncodeToString(hash.Sum(nil)) != packID {
			s.discard(r, key)
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "pack_id_mismatch"})
			return
		}
		pack, err := s.database.RegisterProjectPack(r.Context(), userID, deviceID, projectID, packID, r.ContentLength, epoch)
		if err != nil {
			if !errors.Is(err, db.ErrPackExists) {
				s.discard(r, key)
			}
			writeProjectRepoError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, pack)
	}
}

func (s *ProjectRepoService) discard(r *http.Request, key string) {
	if err := s.store.Delete(r.Context(), key); err != nil && !errors.Is(err, ErrLibraryObjectNotFound) {
		log.Printf("project pack discard: %v", err)
	}
}

func (s *ProjectRepoService) DownloadPack() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID, packID := chi.URLParam(r, "projectID"), chi.URLParam(r, "packID")
		if !packIDPattern.MatchString(packID) {
			writeProjectRepoError(w, db.ErrProjectNotFound)
			return
		}
		pack, err := s.database.ProjectPackForMember(r.Context(), userID, projectID, packID)
		if err != nil {
			writeProjectRepoError(w, err)
			return
		}
		reader, _, err := s.store.Open(r.Context(), pack.ObjectKey)
		if err != nil {
			writeProjectRepoError(w, db.ErrProjectNotFound)
			return
		}
		defer reader.Close()
		w.Header().Set("Content-Type", db.ArtifactBlobMIME)
		w.Header().Set("Content-Length", strconv.FormatInt(pack.Size, 10))
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		if _, err := io.Copy(w, reader); err != nil {
			log.Printf("project pack download: %v", err)
		}
	}
}

func (s *ProjectRepoService) PushUpdate() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Record    []byte `json:"record"`
			Signature []byte `json:"signature"`
		}
		if err := decodeOptionalJSON(w, r, &body, maxBranchUpdateBodyBytes); err != nil {
			return
		}
		update, err := projectrepo.DecodeUpdate(body.Record, body.Signature)
		if err != nil {
			writeProjectRepoError(w, err)
			return
		}
		if update.ProjectID != chi.URLParam(r, "projectID") {
			writeProjectRepoError(w, projectrepo.ErrMalformed)
			return
		}
		logSeq, err := s.database.AcceptProjectBranchUpdate(r.Context(), userID, update)
		if err != nil {
			writeProjectRepoError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]int64{"log_seq": logSeq})
	}
}

func (s *ProjectRepoService) Log() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		sinceUpdate, err1 := strconv.ParseInt(defaultZero(r.URL.Query().Get("since_update")), 10, 64)
		sincePack, err2 := strconv.ParseInt(defaultZero(r.URL.Query().Get("since_pack")), 10, 64)
		if err1 != nil || err2 != nil || sinceUpdate < 0 || sincePack < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		updates, packs, branches, err := s.database.ProjectRepoLog(r.Context(), userID, chi.URLParam(r, "projectID"), sinceUpdate, sincePack)
		if err != nil {
			writeProjectRepoError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"updates": updates, "packs": packs, "branches": branches})
	}
}

func defaultZero(value string) string {
	if value == "" {
		return "0"
	}
	return value
}

func (s *ProjectRepoService) Approvals() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if r.Method == http.MethodGet {
			branch := r.URL.Query().Get("branch")
			if !projectrepo.ValidBranchName(branch) || branch == projectrepo.MainBranch {
				writeProjectRepoError(w, projectrepo.ErrMalformed)
				return
			}
			approvals, err := s.database.ProjectApprovals(r.Context(), userID, projectID, branch)
			if err != nil {
				writeProjectRepoError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, map[string]any{"approvals": approvals})
			return
		}
		if !requireDevice(w, r) {
			return
		}
		var body struct {
			Record    []byte `json:"record"`
			Signature []byte `json:"signature"`
		}
		if err := decodeOptionalJSON(w, r, &body, 16<<10); err != nil {
			return
		}
		if err := s.database.AddProjectApproval(r.Context(), userID, projectID, body.Record, body.Signature); err != nil {
			writeProjectRepoError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
