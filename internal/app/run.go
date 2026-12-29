package app

import (
	"context"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/email"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func Run() {
	server, err := CreateServer()
	if err != nil {
		panic(err)
	}

	if err := server.Database.Start(); err != nil {
		panic(err)
	}
	defer server.Database.Stop()
	if err := server.MountHandlers(); err != nil {
		panic(err)
	}
	if err := server.StartRealtime(); err != nil {
		panic(err)
	}
	defer server.Realtime.Close()
	internalURL, err := api.InternalURLFromEnv()
	if err != nil {
		panic(err)
	}
	rooms, err := NewCollabServiceInternal(server.Database, server.LibraryStore, internalURL)
	if err != nil {
		panic(err)
	}
	defer rooms.Close()
	liveKit, err := liveKitProxyFromEnv()
	if err != nil {
		panic(err)
	}
	workerContext, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()
	if err := rooms.Start(workerContext); err != nil {
		panic(err)
	}
	startWorkers(
		workerContext,
		WorkerFunc(func(ctx context.Context) {
			if server.AbuseGuard != nil {
				server.AbuseGuard.Run(ctx, func(reason string) { server.Metrics.RecordWorkerWake("abuse-blocks", reason) })
			}
		}),
		WorkerFunc(func(ctx context.Context) {
			runDatabaseQueue(ctx, server, "abuse-retention", func(ctx context.Context) (int, error) { return server.Database.PurgeExpiredAbuseBlocks(ctx, 250) })
		}),
		WorkerFunc(func(ctx context.Context) { runLifecycleQueues(ctx, server) }),
		WorkerFunc(func(ctx context.Context) { runRetention(ctx, server) }),
		WorkerFunc(func(ctx context.Context) { email.Run(ctx, server.Database) }),
		WorkerFunc(func(ctx context.Context) { server.LiveKitRooms.Run(ctx) }),
		WorkerFunc(func(ctx context.Context) { NewCalendarWorker(server.Database).Run(ctx) }),
		&SharedWorkspaceWorker{Database: server.Database},
	)
	if server.Metrics != nil {
		server.Metrics.StartSampling(workerContext, 15*time.Second)
	}

	log.Printf("Misty server running on :%s", config.Port())
	handler := edgeHandler(server.Router, rooms.Router, liveKit)
	beforeShutdown := func(ctx context.Context) {
		server.Realtime.StopWaiting()
		rooms.Stop(ctx)
	}
	if err := runHTTPServer(NewHTTPServer(":"+config.Port(), handler), stopWorkers, server.HealthMonitor.drainingFlag(), beforeShutdown); err != nil {
		panic(err)
	}
	log.Println("Misty server stopped")
}
