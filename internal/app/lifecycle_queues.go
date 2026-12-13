package app

import (
	"context"
	"errors"
	"log"
	"sync"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/push"
)

func runLifecycleQueues(ctx context.Context, server *Server) {
	queues := map[string]func(context.Context) (int, error){}
	if server.Spaces != nil {
		closings := api.NewAccountClosings(server.Database)
		queues["account-deletion"] = func(ctx context.Context) (int, error) {
			closed, closeErr := closings.Process(ctx, 25)
			processed, err := server.Spaces.ProcessAccountDeletions(ctx, 10)
			if err != nil {
				return closed + processed, errors.Join(closeErr, err)
			}
			purged, err := server.Spaces.PurgeDueAccountDeletions(ctx, 25)
			return closed + processed + purged, errors.Join(closeErr, err)
		}
	}
	queues["sign-in-keys"] = func(ctx context.Context) (int, error) { return server.Database.PruneSignInKeys(ctx, 1000) }
	if cfg, err := push.ConfigFromEnv(); err != nil {
		log.Printf("push is off: %v", err)
	} else {
		senders := push.NewSenders(cfg)
		if relay, ok := senders.Apple.(*push.Relay); ok {
			relay.Alerts = server.Database
		}
		queues["push"] = func(ctx context.Context) (int, error) { return push.Deliver(ctx, server.Database, senders) }
	}
	var workers sync.WaitGroup
	for kind, process := range queues {
		workers.Add(1)
		go func() { defer workers.Done(); runDatabaseQueue(ctx, server, kind, process) }()
	}
	workers.Wait()
}
