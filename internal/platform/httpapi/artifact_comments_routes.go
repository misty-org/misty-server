package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const maxArtifactCommentBodyBytes = 64 << 10

type ArtifactCommentsService struct {
	database *db.Database
}

func NewArtifactCommentsService(database *db.Database) (*ArtifactCommentsService, error) {
	if database == nil {
		return nil, errors.New("artifact comments database is required")
	}
	return &ArtifactCommentsService{database: database}, nil
}

// tellArtifactCommentMention dispatches a best-effort push notice to @mentioned collaborators.
// Failures are logged and never block saving the comment itself.
func tellArtifactCommentMention(ctx context.Context, database *db.Database, mention *db.ArtifactCommentMentionResult) {
	if mention == nil || len(mention.MentionedUserIDs) == 0 {
		return
	}
	notice, err := push.New(push.CommentMention, push.Fields{
		Space:   mention.SpaceID,
		Channel: mention.ArtifactID,
		Title:   mention.ArtifactName,
		Who:     mention.ActorName,
	})
	if err == nil {
		err = database.QueueArtifactCommentMentionPush(context.WithoutCancel(ctx), mention, notice)
	}
	if err != nil {
		log.Printf("queue artifact comment mention push: %v", err)
	}
}

// ListArtifactComments serves GET /v1/spaces/{spaceID}/artifacts/{artifactID}/comments.
func (s *ArtifactCommentsService) ListArtifactComments() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		artifactID := chi.URLParam(r, "artifactID")
		status := r.URL.Query().Get("status")
		threads, err := s.database.ListArtifactComments(r.Context(), userID, spaceID, artifactID, status)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
	}
}

// ListSpaceComments serves GET /v1/spaces/{spaceID}/comments (supports ?artifact_id=, ?status=, ?limit=).
func (s *ArtifactCommentsService) ListSpaceComments() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		query := r.URL.Query()
		status := query.Get("status")
		if artifactID := query.Get("artifact_id"); artifactID != "" {
			threads, err := s.database.ListArtifactComments(r.Context(), userID, spaceID, artifactID, status)
			if err != nil {
				writeArtifactError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
			return
		}
		limit := 0
		if raw := query.Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 {
				writeSpaceError(w, db.ErrSpaceInvalid)
				return
			}
			limit = parsed
		}
		threads, err := s.database.ListSpaceArtifactComments(r.Context(), userID, spaceID, status, limit)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
	}
}

// CreateArtifactComment serves POST /v1/spaces/{spaceID}/artifacts/{artifactID}/comments.
func (s *ArtifactCommentsService) CreateArtifactComment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input db.ArtifactCommentCreateInput
		if decodeJSONUpTo(w, r, &input, maxArtifactCommentBodyBytes) != nil {
			return
		}
		thread, mention, err := s.database.CreateArtifactComment(
			r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "artifactID"), input,
		)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		tellArtifactCommentMention(r.Context(), s.database, mention)
		writeJSON(w, http.StatusCreated, thread)
	}
}

// CreateArtifactCommentReply serves POST /v1/spaces/{spaceID}/comments/{threadID}/replies.
func (s *ArtifactCommentsService) CreateArtifactCommentReply() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input db.ArtifactCommentReplyInput
		if decodeJSONUpTo(w, r, &input, maxArtifactCommentBodyBytes) != nil {
			return
		}
		reply, mention, err := s.database.ReplyArtifactComment(
			r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "threadID"), input,
		)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		tellArtifactCommentMention(r.Context(), s.database, mention)
		writeJSON(w, http.StatusCreated, reply)
	}
}

// ResolveArtifactComment serves POST /v1/spaces/{spaceID}/comments/{threadID}/resolve.
func (s *ArtifactCommentsService) ResolveArtifactComment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		thread, err := s.database.SetArtifactCommentStatus(
			r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "threadID"), db.ArtifactCommentStatusResolved,
		)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, thread)
	}
}

// ReopenArtifactComment serves POST /v1/spaces/{spaceID}/comments/{threadID}/reopen.
func (s *ArtifactCommentsService) ReopenArtifactComment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		thread, err := s.database.SetArtifactCommentStatus(
			r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "threadID"), db.ArtifactCommentStatusOpen,
		)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, thread)
	}
}

// DeleteArtifactComment serves DELETE /v1/spaces/{spaceID}/comments/{threadID}.
// Only human authors or Space admins/owners may delete a comment thread; run passes are rejected.
func (s *ArtifactCommentsService) DeleteArtifactComment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteArtifactComment(
			r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "threadID"),
		); err != nil {
			writeArtifactError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// NotifyPageCommentMentions serves POST /v1/spaces/{spaceID}/pages/{pageID}/comment-mentions.
func (s *ArtifactCommentsService) NotifyPageCommentMentions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, s.database)
		if !ok {
			return
		}
		var input db.PageCommentMentionInput
		if decodeJSONUpTo(w, r, &input, maxArtifactCommentBodyBytes) != nil {
			return
		}
		mention, err := s.database.RecordPageCommentMentions(
			r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "pageID"), input,
		)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		tellArtifactCommentMention(r.Context(), s.database, mention)
		count := 0
		if mention != nil {
			count = len(mention.MentionedUserIDs)
		}
		writeJSON(w, http.StatusOK, map[string]any{"notified": count})
	}
}
