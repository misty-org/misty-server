package api

import (
	"github.com/misty-org/misty-server/internal/platform/config"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

type socialEndpoint func(http.ResponseWriter, *http.Request, string, string) (any, error)

func (s *SocialService) MountGlobalChats(router chi.Router, prefix string, store LibraryObjectStore) {
	mount := func(method, path string, endpoint socialEndpoint) {
		router.MethodFunc(method, prefix+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if config.Getenv("MISTY_SOCIAL") != "1" {
				http.NotFound(w, r)
				return
			}
			user, ok := authenticatedUser(w, r, s.database)
			if !ok {
				return
			}
			result, err := endpoint(w, r, user, chi.URLParam(r, "chatID"))
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			if result != nil {
				writeJSON(w, http.StatusOK, result)
			}
		})
	}
	mount("GET", "/friends", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		return s.database.Friends(r.Context(), user)
	})
	mount("POST", "/friends", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		var body struct {
			Username string `json:"username"`
		}
		if decodeJSONUpTo(w, r, &body, 1024) != nil {
			return nil, nil
		}
		if err := s.database.RequestFriend(r.Context(), user, body.Username); err != nil {
			return nil, err
		}
		return s.database.Friends(r.Context(), user)
	})
	for _, method := range []string{"PUT", "DELETE"} {
		mount(method, "/friends/{userID}", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
			if err := s.database.RespondFriend(r.Context(), user, chi.URLParam(r, "userID"), r.Method == "PUT"); err != nil {
				return nil, err
			}
			return s.database.Friends(r.Context(), user)
		})
	}
	mount("GET", "/dms", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		chats, err := s.database.GlobalChats(r.Context(), user)
		return map[string]any{"conversations": chats}, err
	})
	mount("POST", "/dms", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		var body db.GlobalChatInput
		if decodeJSONUpTo(w, r, &body, 8192) != nil {
			return nil, nil
		}
		return s.database.CreateGlobalChat(r.Context(), user, body)
	})
	mount("POST", "/dms/{chatID}/members", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		var body struct {
			UserID string `json:"user_id"`
			Share  bool   `json:"share_history"`
		}
		if decodeJSONUpTo(w, r, &body, 1024) != nil {
			return nil, nil
		}
		return s.database.AddGlobalMember(r.Context(), user, id, body.UserID, body.Share)
	})
	mount("DELETE", "/dms/{chatID}/members/me", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		return map[string]bool{"ok": true}, s.database.LeaveGlobalChat(r.Context(), user, id)
	})
	mount("POST", "/dms/{chatID}/agents", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		var body struct {
			ID       string `json:"publication_id"`
			Revision int64  `json:"revision"`
		}
		if decodeJSONUpTo(w, r, &body, 1024) != nil {
			return nil, nil
		}
		return s.database.InviteGlobalAgent(r.Context(), user, id, body.ID, body.Revision)
	})
	mount("PUT", "/dms/{chatID}/read", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		var body struct {
			Seq int64 `json:"seq"`
		}
		if decodeJSONUpTo(w, r, &body, 512) != nil {
			return nil, nil
		}
		return map[string]bool{"ok": true}, s.database.GlobalRead(r.Context(), user, id, body.Seq)
	})
	mount("GET", "/dms/{chatID}/messages", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		before, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("before")), 10, 64)
		if err != nil {
			return nil, db.ErrSpaceInvalid
		}
		return s.database.GlobalMessages(r.Context(), user, id, before, r.URL.Query().Get("q"))
	})
	mount("POST", "/dms/{chatID}/messages", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		var body db.GlobalMessageInput
		if decodeJSONUpTo(w, r, &body, 65536) != nil {
			return nil, nil
		}
		if len(body.Attachments) > 0 && config.Getenv("MISTY_PERSONAL_LIBRARY") != "1" {
			return nil, db.ErrSpaceForbidden
		}
		if notice, err := push.New(push.Direct, push.Fields{Space: "global", Channel: id}); err == nil {
			body.Notice = notice
		}
		return s.database.SendGlobalMessage(r.Context(), user, id, body)
	})
	for _, method := range []string{"PUT", "DELETE"} {
		mount(method, "/dms/{chatID}/messages/{messageID}/reactions", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
			var body struct {
				Emoji string `json:"emoji"`
			}
			if decodeJSONUpTo(w, r, &body, 512) != nil {
				return nil, nil
			}
			return s.database.ReactGlobalMessage(r.Context(), user, id, chi.URLParam(r, "messageID"), body.Emoji, r.Method == "PUT")
		})
	}
	mount("GET", "/dms/{chatID}/attachments/{attachmentID}", func(w http.ResponseWriter, r *http.Request, user, id string) (any, error) {
		if store == nil {
			return nil, db.ErrSpaceNotFound
		}
		key := chi.URLParam(r, "attachmentID")
		a, err := s.database.GlobalAttachment(r.Context(), user, id, key)
		if err != nil {
			return nil, err
		}
		reader, meta, err := store.Open(r.Context(), a.BlobKey)
		if err != nil {
			return nil, db.ErrSpaceNotFound
		}
		defer reader.Close()
		if meta.ByteSize != a.Size {
			return nil, db.ErrSpaceNotFound
		}
		return nil, serveRevocableFile(w, reader, a.Size, func() {
			w.Header().Set("Content-Disposition", safeContentDisposition(a.Name))
			w.Header().Set("Content-Length", strconv.FormatInt(a.Size, 10))
			w.Header().Set("Content-Type", a.MIME)
			w.Header().Set("Content-Security-Policy", "sandbox")
			w.Header().Set("X-Content-Type-Options", "nosniff")
		}, func() error {
			if config.Getenv("MISTY_SOCIAL") != "1" {
				return db.ErrSpaceNotFound
			}
			current, err := s.database.GlobalAttachment(r.Context(), user, id, key)
			if err != nil {
				return err
			}
			if current != a {
				return db.ErrSpaceNotFound
			}
			return nil
		})
	})
}

func addGlobalChatPolicies(policies map[string]RateLimitPolicy) {
	for _, route := range []string{"POST /friends", "POST /dms", "POST /dms/{id}/members", "POST /dms/{id}/agents"} {
		policies[route] = RateLimitPolicy{Limit: 20, Window: time.Minute}
	}
	policies["POST /dms/{id}/messages"] = RateLimitPolicy{Limit: 60, Window: time.Minute}
}
