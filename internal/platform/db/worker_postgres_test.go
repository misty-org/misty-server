package db_test

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/workqueue"
	"github.com/misty-org/misty-server/test/testkit"
)

func workerWake(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case _, open := <-ch:
		if !open {
			t.Fatal("subscription closed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing worker wakeup")
	}
}

func workerQuiet(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("unexpected worker wakeup")
	case <-time.After(30 * time.Millisecond):
	}
}

func workerExec(t *testing.T, database *db.Database, statement string) {
	t.Helper()
	if err := database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(statement)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerNotificationsCommitRollbackIsolationAndReconnect(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	blocks, stopBlocks, err := database.SubscribeWorkerEvents(ctx, "abuse-blocks")
	if err != nil {
		t.Fatal(err)
	}
	defer stopBlocks()
	unrelated, stopUnrelated, err := database.SubscribeWorkerEvents(ctx, "account-deletion")
	if err != nil {
		t.Fatal(err)
	}
	defer stopUnrelated()
	peerDB := &db.Database{DSN: database.DSN}
	defer peerDB.Stop()
	peer, stopPeer, err := peerDB.SubscribeWorkerEvents(ctx, "abuse-blocks")
	if err != nil {
		t.Fatal(err)
	}
	defer stopPeer()
	rolledBack := errors.New("rolled back")
	err = database.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO abuse_blocks(block_key,blocked_until) VALUES('block',now()+interval '1 hour')`); err != nil {
			return err
		}
		workerQuiet(t, blocks)
		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	workerQuiet(t, blocks)
	if err = database.SaveAbuseBlock(ctx, db.AbuseBlock{Key: "block", BlockedUntil: time.Now().Add(time.Hour), BlockSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	workerWake(t, blocks)
	workerWake(t, peer)
	workerQuiet(t, unrelated)
	workerExec(t, database, `UPDATE abuse_blocks SET reason='unrelated' WHERE block_key='block'`)
	workerQuiet(t, blocks)
	if _, err = database.Conn.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
  WHERE datname=current_database() AND application_name='misty-worker-listener'`); err != nil {
		t.Fatal(err)
	}
	workerWake(t, blocks)
	workerWake(t, peer)
}

func TestWorkerDeadlinesOnEmptyQueues(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	for _, queue := range []string{"abuse-retention", "account-deletion", "push", "sign-in-keys"} {
		if _, pending, err := database.NextWorkerDelay(ctx, queue); err != nil || pending {
			t.Fatal("empty queue", queue, pending, err)
		}
	}
	if _, _, err := database.NextWorkerDelay(ctx, "social"); err == nil {
		t.Fatal("unknown queue accepted")
	}
}

func TestSignInKeysWakeTheirWorkerAndAreForgottenAfterTheirTime(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("old-device@example.test", "a password here")
	if err != nil {
		t.Fatal(err)
	}
	wake, stop, err := database.SubscribeWorkerEvents(ctx, "sign-in-keys")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	workerExec(t, database, `INSERT INTO account_sign_in_keys(user_id,dpop_jkt,client) VALUES('`+user.ID+`',repeat('a',43),'desktop')`)
	workerWake(t, wake)
	if delay, pending, err := database.NextWorkerDelay(ctx, "sign-in-keys"); err != nil || !pending || delay < 179*24*time.Hour {
		t.Fatalf("a fresh key is due in %v %v %v", delay, pending, err)
	}
	workerExec(t, database, `UPDATE account_sign_in_keys SET last_seen_at=now()-interval '181 days'`)
	if delay, pending, err := database.NextWorkerDelay(ctx, "sign-in-keys"); err != nil || !pending || delay != 0 {
		t.Fatalf("an old key is due in %v %v %v", delay, pending, err)
	}
	if n, err := database.PruneSignInKeys(ctx, 10); err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
}

func TestWorkerRunnerSleepsWhenEmptyAndExecutesPersistedDeadline(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var reads atomic.Int32
	empty, finished, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	q := workqueue.Queue{
		Subscribe: func(ctx context.Context) (<-chan struct{}, func(), error) {
			return database.SubscribeWorkerEvents(ctx, "abuse-retention")
		},
		Next: func(ctx context.Context) (time.Duration, bool, error) {
			delay, pending, err := database.NextWorkerDelay(ctx, "abuse-retention")
			if reads.Add(1) == 1 {
				close(empty)
			}
			return delay, pending, err
		},
		Process: func(ctx context.Context) (int, error) {
			n, err := database.PurgeExpiredAbuseBlocks(ctx, 250)
			if n > 0 {
				close(finished)
			}
			return n, err
		},
		OnError: func(err error) { t.Errorf("worker error: %v", err) },
	}
	go func() { defer close(stopped); q.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			t.Error("worker failed to stop")
		}
	})
	select {
	case <-empty:
	case <-time.After(2 * time.Second):
		t.Fatal("worker failed to initialize")
	}
	time.Sleep(150 * time.Millisecond)
	if reads.Load() != 1 {
		t.Fatal("empty worker performed repeated reads", reads.Load())
	}
	workerExec(t, database, `INSERT INTO abuse_blocks(block_key,blocked_until) VALUES('block',now()-interval '1 day'+interval '250 milliseconds')`)
	select {
	case <-finished:
		t.Fatal("ran before persisted deadline")
	case <-time.After(30 * time.Millisecond):
	}
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("missed deadline without notification")
	}
	cancel()
	<-stopped
}
