package api

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/misty-org/misty-server/internal/platform/db"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

func (s *AgentThreadService) Environment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var update *db.AgentEnvironmentChange
		if r.Method == http.MethodPut {
			update = &db.AgentEnvironmentChange{}
			if err := decodeJSONUpTo(w, r, update, 4096); err != nil {
				return
			}
			if update.Enabled != nil && *update.Enabled && update.ReviewDigest == "" {
				writeAgentThreadError(w, db.ErrSpaceConflict)
				return
			}
		}
		env, err := s.database.ThreadEnvironment(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, update)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, env)
	}
}
func (s *AgentThreadService) ResolveEnvironment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var request db.AgentEnvironmentRequest
		if err := decodeJSONUpTo(w, r, &request, 4096); err != nil {
			return
		}
		if request.DeviceID, ok = sessionDevice(w, r, s.database, at.userID); !ok {
			return
		}
		resolve := func() (db.AgentRunSnapshot, error) {
			if s.realtime == nil || !s.realtime.Live(at.userID, request.ConnectionID) {
				return db.AgentRunSnapshot{}, db.ErrAgentNoConnection
			}
			return s.database.ResolveThreadEnvironment(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, request)
		}
		snapshot, err := resolve()
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if a := snapshot.Document; a != nil {
			if s.store == nil {
				writeAgentThreadError(w, db.ErrSpaceConflict)
				return
			}
			body, _, err := s.store.Open(r.Context(), a.BlobKey)
			if err != nil {
				writeAgentThreadError(w, db.ErrSpaceConflict)
				return
			}
			defer body.Close()
			raw, err := io.ReadAll(io.LimitReader(body, db.AgentDocumentLimit+1))
			sum := sha256.Sum256(raw)
			if err != nil || int64(len(raw)) != a.Size || !utf8.Valid(raw) || strings.IndexByte(string(raw), 0) >= 0 || hex.EncodeToString(sum[:]) != a.SHA256 {
				writeAgentThreadError(w, db.ErrSpaceConflict)
				return
			}
			// Recheck the active lease and pinned version after object-store I/O.
			snapshot, err = resolve()
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			if d := snapshot.Document; d == nil || d.ID != a.ID || d.CurrentVersion != a.CurrentVersion || d.SHA256 != a.SHA256 {
				writeAgentThreadError(w, db.ErrSpaceConflict)
				return
			}
			snapshot.Context = &db.AgentDocument{ArtifactID: a.ID, Version: a.CurrentVersion, Text: string(raw)}
		}
		writeJSON(w, http.StatusOK, snapshot)
	}
}
