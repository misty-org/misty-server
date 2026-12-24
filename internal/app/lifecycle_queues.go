package app

import (
	"context"
	"errors"
	"log"
	"sync"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/push"
)

func ownedQueueWork(server *Server, key string, process func(context.Context) (int, error)) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		var processed int
		owned, err := server.Database.WithSessionOwnership(ctx, key, func(ownedCtx context.Context) error {
			var workErr error
			processed, workErr = process(ownedCtx)
			return workErr
		})
		if err != nil || !owned {
			return 0, err
		}
		return processed, nil
	}
}

func runLifecycleQueues(ctx context.Context, server *Server) {
	queues := map[string]func(context.Context) (int, error){}
	if server.Spaces != nil {
		closings := api.NewAccountClosings(server.Database)
		queues["account-deletion"] = ownedQueueWork(server, "account-deletion", func(ctx context.Context) (int, error) {
			closed, closeErr := closings.Process(ctx, 25)
			processed, err := server.Spaces.ProcessAccountDeletions(ctx, 10)
			if err != nil {
				return closed + processed, errors.Join(closeErr, err)
			}
			purged, err := server.Spaces.PurgeDueAccountDeletions(ctx, 25)
			return closed + processed + purged, errors.Join(closeErr, err)
		})
	}
	queues["sign-in-keys"] = ownedQueueWork(server, "sign-in-keys", func(ctx context.Context) (int, error) {
		return server.Database.PruneSignInKeys(ctx, 1000)
	})
	if cfg, err := push.ConfigFromEnv(); err != nil {
		log.Printf("push is off: %v", err)
	} else {
		senders := push.NewSenders(cfg)
		queues["push"] = func(ctx context.Context) (int, error) { return push.Deliver(ctx, server.Database, senders) }
	}
	var workers sync.WaitGroup
	for kind, process := range queues {
		workers.Add(1)
		go func() { defer workers.Done(); runDatabaseQueue(ctx, server, kind, process) }()
	}
	workers.Wait()
}
