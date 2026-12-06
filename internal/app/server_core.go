package app

import (
	"fmt"
	"github.com/misty-org/misty-server/internal/platform/email"

	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/metrics"
)

type Server struct {
	AbuseGuard    *api.AbuseGuard
	Router        *chi.Mux
	Database      *db.Database
	LibraryStore  api.LibraryObjectStore
	Library       *api.SpaceLibraryService
	Artifacts     *api.SpaceArtifactService
	ProjectRepos  *api.ProjectRepoService
	Spaces        *api.SpacesService
	Realtime      *api.RealtimeService
	HealthMonitor *healthMonitor
	Metrics       *metrics.Registry
	Suspensions   *api.SuspensionGuard
	LiveKitRooms  *api.LiveKitRoomWatcher
}

func CreateServer() (*Server, error) {
	store, err := LibraryStoreFromEnv()
	if err != nil {
		return nil, err
	}
	return CreateServerWithStore(store)
}

func CreateServerWithStore(store api.LibraryObjectStore) (*Server, error) {
	if err := ValidateSettings(); err != nil {
		return nil, err
	}
	db.InviteEmailMustBeConfirmed = email.Configured()
	s := &Server{
		Router:       chi.NewRouter(),
		Database:     &db.Database{},
		LibraryStore: store,
		LiveKitRooms: api.NewLiveKitRoomWatcher(),
	}
	var err error
	s.Artifacts, err = api.NewSpaceArtifactService(s.Database, s.LibraryStore)
	if err != nil {
		return nil, fmt.Errorf("configure Space artifacts: %w", err)
	}
	s.ProjectRepos, err = api.NewProjectRepoService(s.Database, s.LibraryStore)
	if err != nil {
		return nil, fmt.Errorf("configure Project repositories: %w", err)
	}
	s.Library, err = api.NewSpaceLibraryService(s.Database, s.LibraryStore, api.DefaultUploadLimits())
	if err != nil {
		return nil, fmt.Errorf("configure Space uploads: %w", err)
	}
	s.Library.SetAttachmentsEnabled(true)
	s.Library.SetNoteAssetsEnabled(true)
	spaceKey, err := spaceLinkEncryptionKeyFromEnv()
	if err != nil {
		return nil, err
	}
	s.Spaces, err = api.NewSpacesService(s.Database, spaceKey)
	if err != nil {
		return nil, fmt.Errorf("configure Space link encryption: %w", err)
	}
	s.Spaces.SetLibraryProvider(s.Library)
	s.Spaces.SetAvatarStore(s.LibraryStore)
	s.Realtime = api.NewRealtimeService(s.Database, s.Database.GetDSN())
	api.SetCallRemoval(s.LiveKitRooms, s.Realtime, s.Database)

	s.HealthMonitor = NewHealthMonitor(s)

	return s, nil
}
