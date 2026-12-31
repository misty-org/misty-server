package app

import (
	"context"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const socialDueInterval = 30 * time.Second

// SocialDueWorker runs periodic background maintenance for Social features:
// auto-closing inactive threads, delivering due scheduled messages, firing reminders,
// expiring timed mutes/timeouts, and closing ended polls.
type SocialDueWorker struct {
	Database *db.Database
}

func (w *SocialDueWorker) RunOnce(ctx context.Context) error {
	if _, err := w.Database.CloseInactiveThreads(ctx); err != nil {
		return err
	}
	if _, err := w.Database.ExpireTimedMutes(ctx); err != nil {
		return err
	}
	if _, err := w.Database.DeliverDueScheduledMessages(ctx); err != nil {
		return err
	}
	if _, err := w.Database.FireDueMessageReminders(ctx); err != nil {
		return err
	}
	if _, err := w.Database.CloseEndedPolls(ctx); err != nil {
		return err
	}
	return nil
}

// Run satisfies the app.Worker interface.
func (w *SocialDueWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(socialDueInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, err := w.Database.WithSessionOwnership(ctx, "social_due_worker", func(ctx context.Context) error {
				return w.RunOnce(ctx)
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				log.Printf("social due worker pass: %v", err)
			}
		}
	}
}
