package app

import (
	"context"
	"log"
	"time"
)

func runSpaceSchedules(ctx context.Context, server *Server) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tickCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if err := server.Database.ReleaseExpiredQueueEdits(tickCtx); err != nil {
				log.Printf("expired queue edits: %v", err)
			}
			cancel()
			tickCtx, cancel = context.WithTimeout(ctx, 20*time.Second)
			if _, err := server.Database.ProcessDueSchedules(tickCtx, 20); err != nil {
				log.Printf("space schedules worker: %v", err)
			}
			cancel()
		}
	}
}
