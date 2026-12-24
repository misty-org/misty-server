package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/lib/pq"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/collab"
	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/history"
	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/security"
)

var (
	_ collab.Store  = (*db.CollabStore)(nil)
	_ history.Store = (*db.CollabStore)(nil)
)

type CollabService struct {
	Database *db.Database
	Store    *db.CollabStore
	Rooms    *collab.Rooms
	Router   *chi.Mux
	listener *pq.Listener
}

func NewCollabService(database *db.Database, library api.LibraryObjectStore) (*CollabService, error) {
	return newCollabService(database, library, "", false)
}

func NewCollabServiceAt(database *db.Database, library api.LibraryObjectStore, self string) (*CollabService, error) {
	return newCollabService(database, library, self, false)
}

func NewCollabServiceInternal(database *db.Database, library api.LibraryObjectStore, internalURL string) (*CollabService, error) {
	return newCollabService(database, library, internalURL, true)
}

func newCollabService(database *db.Database, library api.LibraryObjectStore, self string, allowInternalProxy bool) (*CollabService, error) {
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		return nil, err
	}
	store := database.CollabStore()
	public := publicAPIOrigin()
	normalizedSelf := strings.TrimRight(strings.TrimSpace(self), "/")
	proxyInternal := false
	if allowInternalProxy && normalizedSelf != "" && normalizedSelf != public {
		if parsed, parseErr := api.ParseInternalURL(normalizedSelf); parseErr == nil && parsed != nil {
			normalizedSelf = parsed.String()
			proxyInternal = true
		}
	}
	rooms := collab.New(collab.Config{
		Store:     store,
		Gate:      collabGate(database, signer, public),
		Bindings:  []collab.BindingFactory{history.Factory(store, store.HistoryDays)},
		SelfURL:   normalizedSelf,
		PublicURL: public,
	})
	store.OnLost = rooms.HandBack
	service := &CollabService{Database: database, Store: store, Rooms: rooms, Router: chi.NewRouter()}
	service.Router.Use(middleware.Recoverer)
	service.Router.Use(accounts.SessionMiddleware)
	service.Router.Get("/health", service.health())
	(&api.CollabTransports{
		Rooms:         rooms,
		SelfURL:       normalizedSelf,
		ProxyInternal: proxyInternal,
	}).Mount(service.Router)
	return service, nil
}

const collabSessionCheckBound = 5 * time.Second

func collabGate(database *db.Database, signer *security.SessionSigner, apiOrigin string) admit.Gate {
	return admit.Gate{
		VerifyPerson: func(token string) (admit.PersonToken, error) {
			claims, err := signer.Verify(token, "room")
			if err != nil || accounts.SessionRevoked(claims.SessionID) {
				return admit.PersonToken{}, admit.ErrUnauthorized
			}
			ctx, cancel := context.WithTimeout(context.Background(), collabSessionCheckBound)
			defer cancel()
			live, err := database.AccountSessionLive(ctx, claims.SessionID, claims.Subject)
			if err != nil || !live {
				return admit.PersonToken{}, admit.ErrUnauthorized
			}
			return admit.PersonToken{UserID: claims.Subject, SessionID: claims.SessionID, JKT: claims.JKT()}, nil
		},
		Member: func(ctx context.Context, spaceID, userID string) (admit.Member, error) {
			member, err := database.CollabMember(ctx, spaceID, userID)
			if err != nil {
				return admit.Member{}, collabAccessError(err)
			}
			out := admit.Member{Name: member.Name}
			if member.AvatarVersion > 0 {
				out.Avatar = fmt.Sprintf("%s/v1/spaces/%s/members/%s/avatar?v=%d", apiOrigin, spaceID, userID, member.AvatarVersion)
			}
			return out, nil
		},
		File: func(ctx context.Context, spaceID, artifactID, userID string) (admit.FileAccess, error) {
			read, write, err := database.CollabFileAccess(ctx, spaceID, artifactID, userID)
			if err != nil {
				return admit.FileAccess{}, collabAccessError(err)
			}
			return admit.FileAccess{Read: read, Write: write}, nil
		},
	}
}

func collabAccessError(err error) error {
	switch {
	case errors.Is(err, db.ErrSpaceNotFound):
		return admit.ErrSpaceMissing
	case errors.Is(err, db.ErrSpaceForbidden):
		return admit.ErrNotMember
	case errors.Is(err, db.ErrArtifactNotFound):
		return admit.ErrFileMissing
	case errors.Is(err, db.ErrProjectNotFound):
		return admit.ErrNotInProject
	}
	return err
}

func (service *CollabService) health() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := service.Database.Conn.PingContext(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		if service.listener != nil {
			if err := service.listener.Ping(); err != nil {
				http.Error(w, "control channel unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok\n"))
	}
}

func (service *CollabService) listen(ctx context.Context) error {
	service.listener = pq.NewListener(service.Database.GetDSN(), time.Second, 30*time.Second, func(event pq.ListenerEventType, err error) {
		if err != nil {
			log.Printf("collab control channel: %v", err)
		}
		if event == pq.ListenerEventReconnected {
			service.Rooms.Control([]byte(`{"type":"` + collab.SignalAccessRecheck + `"}`))
		}
	})
	if err := service.listener.Listen("misty_space_control"); err != nil {
		return err
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case notification, ok := <-service.listener.Notify:
				if !ok {
					return
				}
				if notification != nil {
					accounts.RevokeFromSignal([]byte(notification.Extra))
					service.Rooms.Control([]byte(notification.Extra))
				}
			}
		}
	}()
	return nil
}

func (service *CollabService) Start(ctx context.Context) error {
	return service.listen(ctx)
}

func (service *CollabService) Stop(ctx context.Context) {
	service.Rooms.Shutdown(ctx)
}

func (service *CollabService) Close() {
	if service.listener != nil {
		_ = service.listener.Close()
	}
	service.Store.Close()
}
