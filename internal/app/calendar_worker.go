package app

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const (
	defaultCalendarWorkerInterval = time.Minute
	defaultStaleBotJobTimeout     = 15 * time.Minute
)

type CalendarWorkerReport struct {
	RemindersSent        int
	MissedRescheduled    int
	StaleJobsInterrupted int
	LostRunsEnded        int
	ExchangesExpired     int
	AutomationRunsClosed int
	QuestionsTimedOut    int
	LateAutomationsSent  int
	DueTasksTold         int
	CyclesTurned         int
}

// CalendarWorker runs deterministic server-side maintenance passes (NO AI):
// reminders -> missed-session rescheduler -> 15-min stale job interrupter ->
// expired question timeout -> automation late-run notices -> due tasks -> team cycles.
type CalendarWorker struct {
	Database        *db.Database
	Interval        time.Duration
	StaleJobTimeout time.Duration
	Now             func() time.Time
}

func NewCalendarWorker(database *db.Database) *CalendarWorker {
	return &CalendarWorker{
		Database:        database,
		Interval:        defaultCalendarWorkerInterval,
		StaleJobTimeout: defaultStaleBotJobTimeout,
		Now:             time.Now,
	}
}

func (w *CalendarWorker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w *CalendarWorker) interval() time.Duration {
	if w.Interval > 0 {
		return w.Interval
	}
	return defaultCalendarWorkerInterval
}

func (w *CalendarWorker) staleTimeout() time.Duration {
	if w.StaleJobTimeout > 0 {
		return w.StaleJobTimeout
	}
	return defaultStaleBotJobTimeout
}

func (w *CalendarWorker) RunOnce(ctx context.Context) (CalendarWorkerReport, error) {
	var report CalendarWorkerReport
	if w == nil || w.Database == nil {
		return report, nil
	}
	now := w.now()
	var errs []error

	// 1. Due calendar reminders -> push_outbox
	if reminders, err := w.Database.CollectDueReminders(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		for _, rem := range reminders {
			notice, nErr := push.New(push.Sync, push.Fields{
				Title: rem.Title,
				Who:   "calendar_reminder",
				At:    rem.StartAt,
			})
			if nErr != nil {
				errs = append(errs, nErr)
				continue
			}
			if _, pErr := w.Database.EnqueuePush(ctx, rem.OwnerUserID, "", notice); pErr != nil {
				errs = append(errs, pErr)
				continue
			}
			report.RemindersSent++
		}
	}

	// 2. Fixed-rule missed-session rescheduler (NO AI)
	if n, err := w.Database.RescheduleMissedSessions(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		report.MissedRescheduled = n
	}

	// 3. 15-minute stale Bot job vanish interrupter
	if n, err := w.Database.InterruptStaleBotJobs(ctx, now.Add(-w.staleTimeout())); err != nil {
		errs = append(errs, err)
	} else {
		report.StaleJobsInterrupted = n
	}

	// A run whose computer is gone ends, so nothing shows it as working and its pass stays dead.
	if n, err := w.Database.TidyRuns(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		report.LostRunsEnded = n
	}

	// 4. Expired approval question timeout
	if n, err := w.Database.TimeoutExpiredBotQuestions(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		report.QuestionsTimedOut = n
	}

	// What a Bot asked another one for and nobody did in time, and automation runs that never said how they went
	if n, err := w.Database.ExpireBotExchanges(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		report.ExchangesExpired = n
	}
	if n, err := w.Database.CloseOldAutomationRuns(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		report.AutomationRunsClosed = n
	}

	// 5. Automation late-run notices -> push_outbox
	if late, err := w.Database.CollectLateAutomations(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		for _, item := range late {
			notice, nErr := push.New(push.Sync, push.Fields{
				Title: item.Name,
				Who:   "automation_late",
				At:    item.LateAfter,
			})
			if nErr != nil {
				errs = append(errs, nErr)
				continue
			}
			if _, pErr := w.Database.EnqueuePush(ctx, item.OwnerUserID, "", notice); pErr != nil {
				errs = append(errs, pErr)
				continue
			}
			report.LateAutomationsSent++
		}
	}

	// 6. Tasks that are due soon or late -> push_outbox, in their owner's morning
	if notice, err := push.New(push.Tasks, push.Fields{}); err != nil {
		errs = append(errs, err)
	} else if n, err := w.Database.QueueDueTasksPush(ctx, now, notice); err != nil {
		errs = append(errs, err)
	} else {
		report.DueTasksTold = n
	}

	if _, err := w.Database.TellDueTasks(ctx, now); err != nil {
		errs = append(errs, err)
	}

	// 7. Teams' cycles that are over
	if n, err := w.Database.TurnTeamCycles(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		report.CyclesTurned = n
	}

	return report, errors.Join(errs...)
}

// Start runs the periodic worker loop until ctx is canceled.
func (w *CalendarWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(w.interval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if w.Database == nil {
				continue
			}
			_, err := w.Database.WithSessionOwnership(ctx, "calendar_worker", func(runCtx context.Context) error {
				_, runErr := w.RunOnce(runCtx)
				return runErr
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				log.Printf("calendar worker pass: %v", err)
			}
		}
	}
}

// Run satisfies the app.Worker interface.
func (w *CalendarWorker) Run(ctx context.Context) {
	w.Start(ctx)
}
