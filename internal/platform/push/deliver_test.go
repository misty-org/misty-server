package push

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type fakeStore struct {
	mu      sync.Mutex
	due     []db.DuePush
	sent    []int64
	retried map[int64]time.Duration
	removed []string
	shown   []string
	chat    db.ChatPushDigest
	agents  db.AgentsPushDigest
	tasks   db.TasksPushDigest
}

func (f *fakeStore) ChatPushDigest(context.Context, string, string, string, string) (db.ChatPushDigest, error) {
	return f.chat, nil
}

func (f *fakeStore) AgentsPushDigest(context.Context, string) (db.AgentsPushDigest, error) {
	return f.agents, nil
}

func (f *fakeStore) TasksPushDigest(context.Context, string) (db.TasksPushDigest, error) {
	return f.tasks, nil
}

func (f *fakeStore) PushBadge(context.Context, string, string) (int, error) { return 1, nil }

func (f *fakeStore) PushShown(_ context.Context, target, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = append(f.shown, target)
	return nil
}

func (f *fakeStore) ClaimDuePushes(context.Context, int) ([]db.DuePush, error) {
	due := f.due
	f.due = nil
	return due, nil
}

func (f *fakeStore) PushSent(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, id)
	return nil
}

func (f *fakeStore) PushRetry(_ context.Context, id int64, after time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retried == nil {
		f.retried = map[int64]time.Duration{}
	}
	f.retried[id] = after
	return nil
}

func (f *fakeStore) RemovePushTarget(_ context.Context, target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, target)
	return nil
}

type scriptedSender struct {
	mu       sync.Mutex
	outcomes map[int64]Outcome
	seen     []int64
}

func (s *scriptedSender) Send(_ context.Context, due db.DuePush, _ Notice) Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, due.ID)
	return s.outcomes[due.ID]
}

func TestDeliveryFollowsEachOutcome(t *testing.T) {
	notice := mentionNotice(t)
	body, _ := json.Marshal(notice)
	row := func(id int64, kind string, attempts int) db.DuePush {
		return db.DuePush{ID: id, TargetID: "spt_" + string(rune('a'+id)), Kind: kind, Code: string(notice.Code), Attempts: attempts, Body: body}
	}
	store := &fakeStore{chat: db.ChatPushDigest{Space: "Harbor", Chat: "general", Audience: "space", Messages: 1, From: []string{"Ana"}}, due: []db.DuePush{
		row(1, db.PushKindWebPush, 1), row(2, db.PushKindWebPush, 1), row(3, db.PushKindWebPush, 3), row(4, db.PushKindWebPush, 1),
		row(5, db.PushKindAPNs, 1), row(6, db.PushKindWebPush, db.MaxPushAttempts),
		{ID: 7, TargetID: "spt_x", Kind: db.PushKindWebPush, Code: "chat", Body: json.RawMessage(`{"v":1,"code":"chat","text":"secret"}`)},
		{ID: 8, TargetID: "spt_y", Kind: db.PushKindWebPush, Code: "sync", Body: body},
	}}
	web := &scriptedSender{outcomes: map[int64]Outcome{
		1: {Kind: Sent}, 2: {Kind: Gone}, 3: {Kind: Retry}, 4: {Kind: Dropped}, 6: {Kind: Retry},
	}}
	count, err := Deliver(context.Background(), store, Senders{WebPush: web})
	if err != nil || count != 8 {
		t.Fatalf("%d %v", count, err)
	}
	sent := map[int64]bool{}
	for _, id := range store.sent {
		sent[id] = true
	}
	for _, id := range []int64{1, 4, 5, 6, 7, 8} {
		if !sent[id] {
			t.Errorf("row %d stayed in the outbox", id)
		}
	}
	if len(store.removed) != 1 || store.removed[0] != row(2, "", 0).TargetID {
		t.Errorf("removed %v", store.removed)
	}
	if store.retried[3] != 2*time.Minute || len(store.retried) != 1 {
		t.Errorf("retried %v", store.retried)
	}
	if len(store.shown) != 1 || store.shown[0] != row(1, "", 0).TargetID {
		t.Errorf("remembered as shown: %v", store.shown)
	}
	for _, id := range web.seen {
		if id == 5 || id == 7 || id == 8 {
			t.Errorf("row %d reached a sender it should not have", id)
		}
	}
}

func TestBackoffDoublesToAnHour(t *testing.T) {
	for attempts, want := range map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 8: time.Hour} {
		if got := Backoff(attempts, 0); got != min(want, time.Hour) {
			t.Errorf("attempt %d waits %v", attempts, got)
		}
	}
	if Backoff(1, 10*time.Minute) != 10*time.Minute || Backoff(1, 3*time.Hour) != time.Hour {
		t.Fatal("Retry-After is not honored within the hour")
	}
}

func TestTaskNoticesNeverSayWhatATaskIsCalled(t *testing.T) {
	for _, given := range []struct {
		digest      db.TasksPushDigest
		title, body string
	}{
		{db.TasksPushDigest{Assigned: 1, Task: "space_task_1", Space: "space_1"}, "A task was assigned to you", ""},
		{db.TasksPushDigest{Mentions: 1}, "You were mentioned in a task", ""},
		{db.TasksPushDigest{Comments: 1}, "New comment on your task", ""},
		{db.TasksPushDigest{Due: 1}, "A task is due", ""},
		{db.TasksPushDigest{Assigned: 2, Due: 1, Mentions: 1, Comments: 3}, "Your tasks", "2 assigned to you, 1 due, 1 mention, 3 new comments"},
	} {
		waiting, err := New(Tasks, Fields{})
		if err != nil {
			t.Fatal(err)
		}
		notice, worth, err := tell(context.Background(), &fakeStore{tasks: given.digest}, "spt_a", waiting)
		if err != nil || !worth {
			t.Fatalf("%v %v", worth, err)
		}
		if title, body := notice.alert(); title != given.title || body != given.body {
			t.Errorf("%+v says %q, %q", given.digest, title, body)
		}
		if notice.Task != given.digest.Task || notice.Badge != 1 {
			t.Errorf("%+v", notice)
		}
	}
	waiting, _ := New(Tasks, Fields{})
	if _, worth, err := tell(context.Background(), &fakeStore{}, "spt_a", waiting); worth || err != nil {
		t.Fatalf("a notice with nothing to say goes out: %v", err)
	}
}
