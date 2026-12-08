package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"lukechampine.com/blake3"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	agentMissingChunksBodyLimit = 4 << 20
	agentFolderBodyLimit        = 10 << 20
)

func (s *AgentThreadService) deleteChunkObjects(ctx context.Context, keys []string) {
	if s.store == nil || len(keys) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, key := range keys {
		if err := s.store.Delete(ctx, key); err != nil && !errors.Is(err, ErrLibraryObjectNotFound) {
			log.Printf("agent thread chunk delete: %v", err)
		}
	}
}

func (s *AgentThreadService) MissingChunks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			Hashes []string `json:"hashes"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentMissingChunksBodyLimit); err != nil {
			return
		}
		missing, err := s.database.MissingAgentChunks(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, body.Hashes)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"missing": missing})
	}
}

func (s *AgentThreadService) Chunk() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if s.store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "storage_unavailable"})
			return
		}
		hash := chi.URLParam(r, "hash")
		if r.Method == http.MethodGet {
			s.readChunk(w, r, at, hash)
			return
		}
		s.writeChunk(w, r, at, hash)
	}
}

func (s *AgentThreadService) readChunk(w http.ResponseWriter, r *http.Request, at agentThreadPlace, hash string) {
	chunk, err := s.database.AgentChunk(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, hash)
	if err != nil {
		writeAgentThreadError(w, err)
		return
	}
	body, _, err := s.store.Open(r.Context(), chunk.ObjectKey)
	if errors.Is(err, ErrLibraryObjectNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
		return
	}
	if err != nil {
		log.Printf("agent thread chunk read: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "storage_unavailable"})
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", db.ArtifactBlobMIME)
	w.Header().Set("Content-Length", strconv.FormatInt(chunk.Size, 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(body, chunk.Size))
}

func (s *AgentThreadService) writeChunk(w http.ResponseWriter, r *http.Request, at agentThreadPlace, hash string) {
	if !db.AgentChunkHash(hash) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
		return
	}
	connectionID := r.URL.Query().Get("connection_id")
	sealed, err := io.ReadAll(http.MaxBytesReader(w, r.Body, db.MaxAgentChunkBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "too_large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
		return
	}
	sum := blake3.Sum256(sealed)
	if hex.EncodeToString(sum[:]) != hash {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "hash_mismatch"})
		return
	}
	epoch, err := db.AgentChunkEpoch(sealed)
	if err != nil {
		writeAgentThreadError(w, err)
		return
	}
	size := int64(len(sealed))
	held, err := s.database.PrepareAgentChunk(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, hash, connectionID, size, epoch)
	if err != nil {
		writeAgentThreadError(w, err)
		return
	}
	if held {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	key := db.NewAgentChunkObjectKey()
	checksum := sha256.Sum256(sealed)
	if err := s.store.Put(r.Context(), key, bytes.NewReader(sealed), LibraryObjectMetadata{
		ByteSize: size, SHA256: hex.EncodeToString(checksum[:]), MIMEType: db.ArtifactBlobMIME,
	}); err != nil {
		log.Printf("agent thread chunk write: %v", err)
		s.deleteChunkObjects(r.Context(), []string{key})
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "storage_unavailable"})
		return
	}
	stored, err := s.database.RecordAgentChunk(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, hash, connectionID, key, size, epoch)
	if !stored {
		s.deleteChunkObjects(r.Context(), []string{key})
	}
	if err != nil {
		writeAgentThreadError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *AgentThreadService) Folder() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			manifest, err := s.database.AgentFolder(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, 0)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, manifest)
			return
		}
		var body struct {
			agentSealedBody
			Version      *int64   `json:"version"`
			Expected     *int64   `json:"expected"`
			Chunks       []string `json:"chunks"`
			TurnNonce    string   `json:"turn_nonce"`
			ConnectionID string   `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentFolderBodyLimit); err != nil {
			return
		}
		if !body.present() || body.Version == nil || body.Expected == nil {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		version, err := s.database.PutAgentFolder(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, db.AgentFolderWrite{
			Version: *body.Version, Expected: *body.Expected, Epoch: *body.Epoch, Sealed: body.Sealed,
			Chunks: body.Chunks, TurnNonce: body.TurnNonce, ConnectionID: body.ConnectionID,
		})
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{"version": version})
	}
}

func (s *AgentThreadService) FolderVersions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		before, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("before")), 10, 64)
		if err != nil || before < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		limit, err := strconv.Atoi(defaultZero(r.URL.Query().Get("limit")))
		if err != nil || limit < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		versions, err := s.database.AgentFolderVersions(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, before, limit)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
	}
}

func (s *AgentThreadService) FolderVersion() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		version, err := strconv.ParseInt(chi.URLParam(r, "version"), 10, 64)
		if err != nil || version < 1 {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		manifest, err := s.database.AgentFolder(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, version)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, manifest)
	}
}
