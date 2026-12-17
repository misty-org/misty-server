package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type grantRecipient struct {
	Recipient string `json:"recipient_id"`
	Username  string `json:"username"`
	Version   int64  `json:"pinned_version"`
}

// Zero is an intentional request to remove a deadline on PATCH. Reject
// missing, repeated or null values instead of silently creating permanent access.
type grantLifetime struct {
	seconds  int64
	supplied bool
}

func (t *grantLifetime) UnmarshalJSON(raw []byte) error {
	if t.supplied {
		return errInvalidJSON
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return errInvalidJSON
	}
	t.seconds, t.supplied = n, true
	return nil
}

// Use a separate endpoint for timed grants. An older deployment must fail
// closed even if its original grant decoder ignores unfamiliar fields.
func (s *SpaceArtifactService) issueLibraryGrant(expiring bool) personalHandler {
	return func(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
		if config.Getenv("MISTY_LIBRARY_LINKS") != "1" {
			return nil, db.ErrLibraryNotFound
		}
		var in struct {
			grantRecipient
			Lifetime grantLifetime `json:"ttl_seconds"`
		}
		if decodeStrictJSONWithLimit(w, r, &in, maxArtifactBodyBytes) != nil || in.Lifetime.supplied != expiring || (expiring && in.Lifetime.seconds <= 0) {
			return nil, db.ErrLibraryInvalid
		}
		if in.Username != "" {
			if in.Recipient != "" || len(in.Username) > 128 {
				return nil, db.ErrLibraryInvalid
			}
			user, err := s.database.LibraryRecipient(r.Context(), actor, in.Username)
			if err != nil {
				return nil, err
			}
			in.Recipient = user
		}
		id := chi.URLParam(r, "id")
		if expiring {
			return s.database.CreateExpiringLibraryGrant(r.Context(), actor, id, in.Recipient, in.Version, in.Lifetime.seconds)
		}
		return s.database.CreateLibraryGrant(r.Context(), actor, id, in.Recipient, in.Version)
	}
}

func (s *SpaceArtifactService) changeLibraryExpiry(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if config.Getenv("MISTY_LIBRARY_LINKS") != "1" {
		return nil, db.ErrLibraryNotFound
	}
	var in struct {
		Lifetime grantLifetime `json:"ttl_seconds"`
	}
	if decodeStrictJSONWithLimit(w, r, &in, maxArtifactBodyBytes) != nil || !in.Lifetime.supplied {
		return nil, db.ErrLibraryInvalid
	}
	return s.database.UpdateLibraryGrantExpiry(r.Context(), actor, chi.URLParam(r, "grantID"), in.Lifetime.seconds)
}
