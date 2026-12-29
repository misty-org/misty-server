package app

import (
	"context"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const sharedWorkspaceInterval = 5 * time.Second

// SharedWorkspaceWorker keeps the queues of shared workspaces moving when the computer that is next is away.
type SharedWorkspaceWorker struct {
	Database *db.Database
}

// Run satisfies the app.Worker interface.
func (w *SharedWorkspaceWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(sharedWorkspaceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, err := w.Database.WithSessionOwnership(ctx, "shared_workspace_worker", w.Database.TendSharedWorkspaces)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				log.Printf("shared workspaces pass: %v", err)
			}
		}
	}
}
