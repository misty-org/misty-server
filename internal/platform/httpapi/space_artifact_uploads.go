package api

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/projectrepo"
)

type artifactUploadTarget struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
}

type artifactUploadPartTarget struct {
	Number int32  `json:"number"`
	URL    string `json:"url"`
}

type artifactMultipartTarget struct {
	PartSize int64                      `json:"part_size"`
	Parts    []artifactUploadPartTarget `json:"parts"`
}

func artifactPartSize(size int64) int64 {
	part := artifactMinPartBytes
	if needed := (size + artifactMaxParts - 1) / artifactMaxParts; needed > part {
		part = (needed + (1<<20 - 1)) / (1 << 20) * (1 << 20)
	}
	return part
}

func (s *SpaceArtifactService) abortUploads(ctx context.Context, uploads []db.ArtifactUpload) {
	ctx = context.WithoutCancel(ctx)
	keys := []string{}
	for _, upload := range uploads {
		if upload.MultipartUploadID != "" && s.Multipart != nil {
			if err := s.Multipart.AbortMultipartUpload(ctx, upload.ObjectKey, upload.MultipartUploadID); err != nil && !errors.Is(err, ErrLibraryObjectNotFound) {
				log.Printf("artifact multipart abort: %v", err)
			}
		}
		keys = append(keys, upload.ObjectKey)
	}
	s.cleanUpObjects(ctx, keys, nil)
}

func (s *SpaceArtifactService) StartArtifactUpload() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body struct {
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if s.Presigner == nil {
			writeArtifactError(w, ErrLibraryDirectTransferUnavailable)
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		sha := strings.ToLower(strings.TrimSpace(body.SHA256))
		started, err := s.database.StartArtifactUpload(r.Context(), userID, spaceID, sha, body.Size, time.Now().Add(artifactUploadLifetime).UTC())
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		s.abortUploads(r.Context(), started.Released)
		upload := started.Upload
		if started.Present {
			writeJSON(w, http.StatusOK, map[string]any{"upload_id": upload.ID, "present": true})
			return
		}
		if s.Multipart == nil || upload.Size <= artifactSingleUploadMaxBytes {
			signed, err := s.Presigner.PresignPut(r.Context(), upload.ObjectKey, LibraryObjectMetadata{
				ByteSize: upload.Size, SHA256: upload.SHA256, MIMEType: db.ArtifactBlobMIME,
			}, s.UploadURLTTL)
			if err != nil {
				writeArtifactError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"upload_id": upload.ID,
				"single": artifactUploadTarget{URL: signed.URL, Method: signed.Method, Headers: signed.Headers}})
			return
		}
		target, err := s.multipartTarget(r.Context(), userID, spaceID, upload)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload_id": upload.ID, "multipart": target})
	}
}

func (s *SpaceArtifactService) multipartTarget(ctx context.Context, userID, spaceID string, upload db.ArtifactUpload) (*artifactMultipartTarget, error) {
	if upload.MultipartUploadID == "" {
		partSize := artifactPartSize(upload.Size)
		multipartID, err := s.Multipart.CreateMultipartUpload(ctx, upload.ObjectKey, LibraryObjectMetadata{
			ByteSize: upload.Size, SHA256: upload.SHA256, MIMEType: db.ArtifactBlobMIME,
		})
		if err != nil {
			return nil, err
		}
		if err := s.database.SetArtifactUploadMultipart(ctx, userID, spaceID, upload.ID, multipartID, partSize); err != nil {
			_ = s.Multipart.AbortMultipartUpload(context.WithoutCancel(ctx), upload.ObjectKey, multipartID)
			if !errors.Is(err, db.ErrLibraryConflict) {
				return nil, err
			}
			current, err := s.database.ArtifactUploadByID(ctx, userID, spaceID, upload.ID)
			if err != nil {
				return nil, err
			}
			if current.MultipartUploadID == "" {
				return nil, db.ErrArtifactUploadIncomplete
			}
			upload = *current
		} else {
			upload.MultipartUploadID, upload.PartSize = multipartID, partSize
		}
	}
	target := &artifactMultipartTarget{PartSize: upload.PartSize, Parts: []artifactUploadPartTarget{}}
	for number, offset := int32(1), int64(0); offset < upload.Size; number, offset = number+1, offset+upload.PartSize {
		url, err := s.Multipart.PresignUploadPart(ctx, upload.ObjectKey, upload.MultipartUploadID, number, min(upload.PartSize, upload.Size-offset), artifactPartURLTTL)
		if err != nil {
			return nil, err
		}
		target.Parts = append(target.Parts, artifactUploadPartTarget{Number: number, URL: url})
	}
	return target, nil
}

func (s *SpaceArtifactService) verifyUpload(ctx context.Context, userID, spaceID string, upload db.ArtifactUpload) error {
	metadata, err := s.Store.Head(ctx, upload.ObjectKey)
	if errors.Is(err, ErrLibraryObjectNotFound) {
		return db.ErrArtifactUploadIncomplete
	}
	if err != nil {
		return err
	}
	if metadata.ByteSize != upload.Size || metadata.SHA256 != upload.SHA256 {
		log.Printf("artifact upload %s failed verification", upload.ID)
		if rejectErr := s.database.RejectArtifactUpload(ctx, userID, spaceID, upload.ID); rejectErr != nil {
			return rejectErr
		}
		s.cleanUpObjects(ctx, []string{upload.ObjectKey}, nil)
		return db.ErrLibraryUploadMismatch
	}
	return s.database.MarkArtifactUploadLanded(ctx, userID, spaceID, upload.ID)
}

func (s *SpaceArtifactService) landArtifactUpload(r *http.Request, userID, spaceID, uploadID string) {
	if uploadID == "" {
		return
	}
	upload, err := s.database.ArtifactUploadByID(r.Context(), userID, spaceID, uploadID)
	if err != nil || upload.MultipartUploadID != "" || (upload.State != "initiated" && upload.State != "uploading") {
		return
	}
	_ = s.verifyUpload(r.Context(), userID, spaceID, *upload)
}

func (s *SpaceArtifactService) CompleteArtifactUpload() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body struct {
			Parts []LibraryUploadPart `json:"parts"`
		}
		if decodeOptionalJSON(w, r, &body, maxArtifactCompleteBodyBytes) != nil {
			return
		}
		spaceID, uploadID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "uploadID")
		upload, err := s.database.ArtifactUploadByID(r.Context(), userID, spaceID, uploadID)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		switch {
		case upload.State == "uploaded_unverified" || upload.State == "ready":
			writeJSON(w, http.StatusOK, map[string]string{"upload_id": upload.ID})
			return
		case !upload.Pending():
			writeArtifactError(w, db.ErrArtifactUploadIncomplete)
			return
		}
		if upload.MultipartUploadID != "" {
			if len(body.Parts) == 0 || s.Multipart == nil {
				writeArtifactError(w, db.ErrLibraryInvalid)
				return
			}
			for _, part := range body.Parts {
				if part.Number < 1 || part.Number > artifactMaxParts || strings.TrimSpace(part.ETag) == "" {
					writeArtifactError(w, db.ErrLibraryInvalid)
					return
				}
			}
			if err := s.Multipart.CompleteMultipartUpload(r.Context(), upload.ObjectKey, upload.MultipartUploadID, body.Parts); err != nil {
				if _, headErr := s.Store.Head(r.Context(), upload.ObjectKey); headErr != nil {
					log.Printf("artifact multipart completion for %s: %v", upload.ID, err)
					writeArtifactError(w, db.ErrArtifactUploadIncomplete)
					return
				}
			}
		} else if len(body.Parts) > 0 {
			writeArtifactError(w, db.ErrLibraryInvalid)
			return
		}
		if err := s.verifyUpload(r.Context(), userID, spaceID, *upload); err != nil {
			if errors.Is(err, db.ErrLibraryUploadMismatch) {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "upload_verification_failed"})
				return
			}
			writeArtifactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"upload_id": upload.ID})
	}
}

func (s *SpaceArtifactService) uploadHeader(ctx context.Context, userID, spaceID, uploadID string) ([]byte, error) {
	if uploadID == "" {
		return nil, db.ErrLibraryInvalid
	}
	key, err := s.database.ArtifactUploadObject(ctx, userID, spaceID, uploadID)
	if err != nil {
		return nil, err
	}
	body, _, err := s.Store.Open(ctx, key)
	if errors.Is(err, ErrLibraryObjectNotFound) {
		return nil, db.ErrArtifactUploadIncomplete
	}
	if err != nil {
		return nil, err
	}
	defer body.Close()
	header := make([]byte, projectrepo.ArtifactHeaderSize)
	if _, err := io.ReadFull(body, header); err != nil {
		return nil, db.ErrLibraryInvalid
	}
	return header, nil
}
