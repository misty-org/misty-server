package push

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	deliverBatch    = 50
	deliverParallel = 8
	sendTimeout     = 30 * time.Second
	firstRetry      = 30 * time.Second
	lastRetry       = time.Hour
)

type OutcomeKind int

const (
	Sent OutcomeKind = iota
	Retry
	Gone
	Dropped
)

type Outcome struct {
	Kind       OutcomeKind
	RetryAfter time.Duration
	Reason     string
}

type Sender interface {
	Send(ctx context.Context, due db.DuePush, notice Notice) Outcome
}

type Store interface {
	ClaimDuePushes(ctx context.Context, limit int) ([]db.DuePush, error)
	PushSent(ctx context.Context, id int64) error
	PushRetry(ctx context.Context, id int64, after time.Duration) error
	RemovePushTarget(ctx context.Context, targetID string) error
	ChatPushDigest(ctx context.Context, targetID, collapse, spaceID, conversationID string) (db.ChatPushDigest, error)
	AgentsPushDigest(ctx context.Context, targetID string) (db.AgentsPushDigest, error)
	TasksPushDigest(ctx context.Context, targetID string) (db.TasksPushDigest, error)
	PushBadge(ctx context.Context, targetID, joining string) (int, error)
	PushShown(ctx context.Context, targetID, collapse string) error
}

func (s Senders) senderFor(kind string) Sender {
	switch kind {
	case db.PushKindAPNs:
		return s.Apple
	case db.PushKindWebPush:
		return s.WebPush
	}
	return nil
}

func Backoff(attempts int, after time.Duration) time.Duration {
	wait := firstRetry
	for step := 1; step < attempts && wait < lastRetry; step++ {
		wait *= 2
	}
	return min(max(wait, after), lastRetry)
}

func Deliver(ctx context.Context, store Store, senders Senders) (int, error) {
	due, err := store.ClaimDuePushes(ctx, deliverBatch)
	if err != nil {
		return 0, err
	}
	var mu sync.Mutex
	var failures []error
	slots := make(chan struct{}, deliverParallel)
	var workers sync.WaitGroup
	for _, push := range due {
		slots <- struct{}{}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			if err := deliverOne(ctx, store, senders, push); err != nil {
				mu.Lock()
				failures = append(failures, err)
				mu.Unlock()
			}
		}()
	}
	workers.Wait()
	return len(due), errors.Join(failures...)
}

func deliverOne(ctx context.Context, store Store, senders Senders, push db.DuePush) error {
	notice, err := ParseNotice(push.Body)
	if err != nil || string(notice.Code) != push.Code {
		log.Printf("push %d holds a notice that is not one of the fixed codes; dropped", push.ID)
		return store.PushSent(ctx, push.ID)
	}
	sender := senders.senderFor(push.Kind)
	if sender == nil {
		return store.PushSent(ctx, push.ID)
	}
	notice, worthIt, err := tell(ctx, store, push.TargetID, notice)
	if err != nil {
		return err
	}
	if !worthIt {
		return store.PushSent(ctx, push.ID)
	}
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	outcome := sender.Send(sendCtx, push, notice)
	cancel()
	switch outcome.Kind {
	case Sent:
		if notice.batched() {
			if err := store.PushShown(ctx, push.TargetID, notice.PushCollapse()); err != nil {
				log.Printf("push target %s: remember the notice: %v", push.TargetID, err)
			}
		}
		return store.PushSent(ctx, push.ID)
	case Gone:
		log.Printf("push target %s is gone (%s); removed", push.TargetID, outcome.Reason)
		return store.RemovePushTarget(ctx, push.TargetID)
	case Dropped:
		log.Printf("push %d (%s) refused (%s); dropped", push.ID, push.Code, outcome.Reason)
		return store.PushSent(ctx, push.ID)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if push.Attempts >= db.MaxPushAttempts {
		log.Printf("push %d (%s) not sent after %d attempts (%s); dropped", push.ID, push.Code, push.Attempts, outcome.Reason)
		return store.PushSent(ctx, push.ID)
	}
	return store.PushRetry(ctx, push.ID, Backoff(push.Attempts, outcome.RetryAfter))
}
