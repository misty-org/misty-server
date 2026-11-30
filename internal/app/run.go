package app

import (
	"context"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/email"
)

func Run() {
	runtimeConfig := config.LoadRuntime()

	server, err := CreateServer()
	if err != nil {
		panic(err)
	}

	if err := server.Database.Start(); err != nil {
		panic(err)
	}
	defer server.Database.Stop()
	if err := server.Database.MigrateSpaceDirectMessages(context.Background()); err != nil {
		log.Printf("moving DMs out of Spaces: %v", err)
	}
	if err := server.MountHandlers(); err != nil {
		panic(err)
	}
	if err := server.StartRealtime(); err != nil {
		panic(err)
	}
	defer server.Realtime.Close()
	rooms, err := NewCollabService(server.Database)
	if err != nil {
		panic(err)
	}
	defer rooms.Close()
	liveKit, err := liveKitProxyFromEnv()
	if err != nil {
		panic(err)
	}
	relay, err := irohRelayFromEnv(server.Database)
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
	)
	if server.Metrics != nil {
		server.Metrics.StartSampling(workerContext, 15*time.Second)
	}

	log.Printf("Misty server running on :%s", runtimeConfig.Port)
	handler := edgeHandler(server.Router, rooms.Router, liveKit, relay)
	if err := runHTTPServer(NewHTTPServer(":"+runtimeConfig.Port, handler), stopWorkers, rooms.Stop); err != nil {
		panic(err)
	}
	log.Println("Misty server stopped")
}
