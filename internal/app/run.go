package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/email"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/shared"
)

// Run starts the server, or the part of it that MISTY_ROLE names, and returns once it has stopped.
func Run() {
	if err := run(); err != nil {
		panic(err)
	}
	log.Println("Misty server stopped")
}

func run() error {
	part, err := serverRole()
	if err != nil {
		return err
	}
	server, err := CreateServer()
	if err != nil {
		return err
	}
	if err := shared.Open(context.Background(), setting("MISTY_REDIS_URL")); err != nil {
		return err
	}
	defer shared.Close()
	if part != roleAll && !shared.On() {
		return errors.New("MISTY_REDIS_URL is required when MISTY_ROLE names one part: the copies reach each other through it")
	}
	if err := server.Database.Start(); err != nil {
		return err
	}
	defer server.Database.Stop()
	if err := server.MountHandlers(); err != nil {
		return err
	}
	if err := server.StartRealtime(); err != nil {
		return err
	}
	defer server.Realtime.Close()
	workerContext, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()

	handler := http.Handler(server.Router)
	beforeShutdown := func(context.Context) { server.Realtime.StopWaiting() }
	if part.live() {
		internalURL, err := api.InternalURLFromEnv()
		if err != nil {
			return err
		}
		rooms, err := NewCollabServiceInternal(server.Database, server.LibraryStore, internalURL)
		if err != nil {
			return err
		}
		defer rooms.Close()
		liveKit, err := liveKitProxyFromEnv()
		if err != nil {
			return err
		}
		if err := rooms.Start(workerContext); err != nil {
			return err
		}
		handler = edgeHandler(server.Router, rooms.Router, liveKit)
		beforeShutdown = func(ctx context.Context) {
			server.Realtime.StopWaiting()
			rooms.Stop(ctx)
		}
	}
	if part == roleRequests {
		if handler, err = withLiveElsewhere(server.Router); err != nil {
			return err
		}
	}
	// Each copy keeps its own list of blocked addresses and of who is in which call.
	startWorkers(workerContext,
		WorkerFunc(func(ctx context.Context) {
			if server.AbuseGuard != nil {
				server.AbuseGuard.Run(ctx, func(reason string) { server.Metrics.RecordWorkerWake("abuse-blocks", reason) })
			}
		}),
		WorkerFunc(func(ctx context.Context) { server.LiveKitRooms.Run(ctx) }),
	)
	if part.background() {
		startWorkers(workerContext, backgroundWork(server)...)
	}
	if server.Metrics != nil {
		server.Metrics.StartSampling(workerContext, 15*time.Second)
	}

	log.Printf("Misty server (%s) running on :%s", part, config.Port())
	return runHTTPServer(NewHTTPServer(":"+config.Port(), handler), stopWorkers, server.HealthMonitor.drainingFlag(), beforeShutdown)
}

// backgroundWork is everything nobody waits for. Any number of copies may do it: each piece is taken by one at a time.
func backgroundWork(server *Server) []Worker {
	return []Worker{
		WorkerFunc(func(ctx context.Context) {
			runDatabaseQueue(ctx, server, "abuse-retention", func(ctx context.Context) (int, error) { return server.Database.PurgeExpiredAbuseBlocks(ctx, 250) })
		}),
		WorkerFunc(func(ctx context.Context) { runLifecycleQueues(ctx, server) }),
		WorkerFunc(func(ctx context.Context) { runRetention(ctx, server) }),
		WorkerFunc(func(ctx context.Context) { email.Run(ctx, server.Database) }),
		NewCalendarWorker(server.Database),
		&SharedWorkspaceWorker{Database: server.Database},
		&SocialDueWorker{Database: server.Database},
	}
}
