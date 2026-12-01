package file_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab"
	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/file"
	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
)

const space = "sp_one"

type roomStore struct {
	mu    sync.Mutex
	rooms map[string]collab.Record
	docs  map[string]collab.Document
	next  int
}

func (s *roomStore) FindRoom(_ context.Context, spaceID, key string) (collab.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.rooms {
		if rec.SpaceID == spaceID && rec.Key == key {
			return rec, nil
		}
	}
	return collab.Record{}, collab.ErrNoRoom
}

func (s *roomStore) CreateRoom(ctx context.Context, spaceID, key string, options collab.Options) (collab.Record, error) {
	if rec, err := s.FindRoom(ctx, spaceID, key); err == nil {
		return rec, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	rec := collab.Record{ID: "rm_" + strings.Repeat("f", 25) + string(rune('a'+s.next%26)), SpaceID: spaceID, Key: key, Options: options}
	s.rooms[rec.ID] = rec
	return rec, nil
}

func (s *roomStore) RoomByID(_ context.Context, roomID string) (collab.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.rooms[roomID]
	if !ok {
		return collab.Record{}, collab.ErrNoRoom
	}
	return rec, nil
}

func (s *roomStore) ClaimRoom(context.Context, string) (bool, error) { return true, nil }

func (s *roomStore) ReleaseRoom(context.Context, string) error { return nil }

func (s *roomStore) SetRoomOwner(context.Context, string, string) error { return nil }

func (s *roomStore) LoadDocument(_ context.Context, roomID string) (collab.Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, ok := s.docs[roomID]
	if !ok {
		return collab.Document{}, collab.ErrNoDocument
	}
	return doc, nil
}

func (s *roomStore) SaveDocument(_ context.Context, roomID string, state []byte, checksum string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.docs[roomID] = collab.Document{State: append([]byte(nil), state...), Checksum: checksum, SavedAt: time.Now()}
	return nil
}

func (s *roomStore) DeleteDocument(_ context.Context, roomID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, roomID)
	return nil
}

func (s *roomStore) hasDocument(key string) bool {
	rec, err := s.FindRoom(context.Background(), space, key)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.docs[rec.ID]
	return ok
}

type stateStore struct {
	mu     sync.Mutex
	states map[string]file.State
}

func (s *stateStore) LoadFileState(_ context.Context, roomID string) (file.State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[roomID]
	return state, ok, nil
}

func (s *stateStore) SaveFileState(_ context.Context, roomID string, state file.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[roomID] = state
	return nil
}

func (s *stateStore) DeleteFileState(_ context.Context, roomID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, roomID)
	return nil
}

func (s *stateStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.states)
}

type savedText struct {
	user, text string
	base       int64
}

type artifact struct {
	mu       sync.Mutex
	versions file.Versions
	refuse   map[string]bool
	stale    bool
	saves    []savedText
	kept     []savedText
	failSave error
}

func (a *artifact) content() file.Content {
	return file.Content{
		Versions: func(_ context.Context, _, _, userID string) (file.Versions, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.refuse[userID] {
				return file.Versions{}, file.ErrRefused
			}
			return a.versions, nil
		},
		SaveText: func(_ context.Context, _, _, userID, text string, base int64) (int64, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.failSave != nil {
				return 0, a.failSave
			}
			if a.stale {
				return 0, &file.Stale{Version: a.versions.Version}
			}
			a.saves = append(a.saves, savedText{user: userID, text: text, base: base})
			a.versions.Version++
			a.versions.ContentVersion = a.versions.Version
			a.versions.ModifiedBy = userID
			return a.versions.Version, nil
		},
		KeepCopy: func(_ context.Context, _, _, userID, text string) (string, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.refuse[userID] {
				return "", file.ErrRefused
			}
			a.kept = append(a.kept, savedText{user: userID, text: text})
			return "notes (kept)", nil
		},
	}
}

func (a *artifact) set(fn func(a *artifact)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

func (a *artifact) savesNow() []savedText {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]savedText(nil), a.saves...)
}

func (a *artifact) keptNow() []savedText {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]savedText(nil), a.kept...)
}

type world struct {
	rooms  *collab.Rooms
	store  *roomStore
	states *stateStore
	item   *artifact
	access map[string]admit.FileAccess
}

func (w *world) logf(t *testing.T) func(string, ...any) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() {
		mu.Lock()
		done = true
		mu.Unlock()
	})
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

func newWorld(t *testing.T, version int64) *world {
	t.Helper()
	w := &world{store: &roomStore{rooms: map[string]collab.Record{}, docs: map[string]collab.Document{}},
		states: &stateStore{states: map[string]file.State{}},
		item:   &artifact{versions: file.Versions{Version: version, ContentVersion: version}, refuse: map[string]bool{}},
		access: map[string]admit.FileAccess{"ana": {Read: true, Write: true}, "sam": {Read: true, Write: true}, "viv": {Read: true}}}
	gate := admit.Gate{
		VerifyPerson: func(token string) (admit.PersonToken, error) {
			user, ok := strings.CutPrefix(token, "person-")
			if !ok {
				return admit.PersonToken{}, admit.ErrUnauthorized
			}
			return admit.PersonToken{UserID: user, SessionID: "ses_" + user}, nil
		},
		Member: func(_ context.Context, spaceID, userID string) (admit.Member, error) {
			if _, ok := w.access[userID]; !ok || spaceID != space {
				return admit.Member{}, admit.ErrNotMember
			}
			return admit.Member{Name: userID}, nil
		},
		File: func(_ context.Context, _, itemID, userID string) (admit.FileAccess, error) {
			if itemID != "drv_notes" {
				return admit.FileAccess{}, admit.ErrFileMissing
			}
			return w.access[userID], nil
		},
	}
	w.rooms = collab.New(collab.Config{Store: w.store, Gate: gate, Bindings: []collab.BindingFactory{file.Factory(w.item.content(), w.states)},
		SelfURL: "https://self.example", PublicURL: "https://public.example", Logf: w.logf(t)})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		w.rooms.Shutdown(ctx)
	})
	return w
}

var textRoom = map[string]any{"file": "drv_notes"}

var appRoom = map[string]any{"file": "drv_notes", "text": nil}

var conns atomic.Int64

type client struct {
	id      string
	t       *testing.T
	session *collab.Session
	mu      sync.Mutex
	doc     *ydoc.Doc
	said    chan map[string]any
	last    map[string]any
	code    int
	closed  chan struct{}
	once    sync.Once
}

func (w *world) open(t *testing.T, user, key string, options map[string]any) *client {
	t.Helper()
	c := &client{id: "conn-" + strconv.FormatInt(conns.Add(1), 10), t: t, doc: ydoc.New(true), said: make(chan map[string]any, 1024), closed: make(chan struct{})}
	c.session = w.rooms.Open(c, "")
	c.session.Receive(wire.TextFrame(map[string]any{"type": "open", "v": 1, "space": space, "key": key,
		"token": "person-" + user, "options": options}))
	c.hear("opened")
	return c
}

func (c *client) ID() string { return c.id }

func (c *client) Send(frame wire.Frame) error {
	if frame.Text {
		fields := map[string]any{}
		if json.Unmarshal(frame.Data, &fields) == nil {
			c.said <- fields
		}
		return nil
	}
	kind, payload, err := wire.Kind(frame.Data)
	if err != nil || kind != wire.MessageSync {
		return nil
	}
	step, data, err := wire.Sync(payload)
	if err != nil || step == wire.SyncStep1 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doc.Apply(data, "remote")
}

func (c *client) Close(code int, _ string) {
	c.once.Do(func() {
		c.mu.Lock()
		c.code = code
		c.mu.Unlock()
		close(c.closed)
	})
}

func (c *client) change(fn func(tx *ydoc.Tx)) {
	c.t.Helper()
	c.mu.Lock()
	before, _ := c.doc.StateVector()
	if err := c.doc.Change(nil, fn); err != nil {
		c.mu.Unlock()
		c.t.Fatal(err)
	}
	update, err := c.doc.UpdateSince(before)
	c.mu.Unlock()
	if err != nil {
		c.t.Fatal(err)
	}
	c.session.Receive(wire.UpdateFrame(update))
}

func (c *client) catchUp() {
	c.mu.Lock()
	vector, _ := c.doc.StateVector()
	c.mu.Unlock()
	c.session.Receive(wire.SyncStep1Frame(vector))
}

func (c *client) fingerprint() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	fingerprint, err := c.doc.Fingerprint()
	if err != nil {
		c.t.Fatal(err)
	}
	return fingerprint
}

func (c *client) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	text, _ := c.doc.Text("text")
	return text.String()
}

func (c *client) send(fields map[string]any) {
	fields["option"] = file.Option
	c.session.Receive(wire.TextFrame(fields))
}

func (c *client) loadText(text string, version int64) {
	c.change(func(tx *ydoc.Tx) {
		tx.Text("text").Insert(tx, 0, text, nil)
		tx.Map("misty:file").Set(tx, "loaded", version)
	})
}

func (c *client) loadApp(value, version int64) {
	c.change(func(tx *ydoc.Tx) {
		tx.Map("content").Set(tx, "value", value)
		tx.Map("misty:file").Set(tx, "loaded", version)
	})
}

func (c *client) hear(kind string) map[string]any {
	c.t.Helper()
	return c.until(kind, func(map[string]any) bool { return true })
}

func (c *client) until(kind string, check func(said map[string]any) bool) map[string]any {
	c.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case said := <-c.said:
			if said["type"] == "file_writer" {
				c.last = said
			}
			if said["type"] == kind && check(said) {
				return said
			}
		case <-deadline:
			c.t.Fatalf("no %s message arrived; the last state was %v", kind, c.last)
		}
	}
}

func (c *client) writer(check func(said map[string]any) bool) map[string]any {
	c.t.Helper()
	return c.until("file_writer", check)
}

func (c *client) silent(kind string, within time.Duration) {
	c.t.Helper()
	deadline := time.After(within)
	for {
		select {
		case said := <-c.said:
			if said["type"] == kind {
				c.t.Fatalf("unexpected %s: %v", kind, said)
			}
		case <-deadline:
			return
		}
	}
}

func (c *client) leave() { c.session.Closed() }

func (c *client) closedWith() int {
	c.t.Helper()
	select {
	case <-c.closed:
	case <-time.After(5 * time.Second):
		c.t.Fatal("the connection was not closed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.code
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (w *world) state(t *testing.T, key string) (file.State, bool) {
	t.Helper()
	rec, err := w.store.FindRoom(context.Background(), space, key)
	if err != nil {
		t.Fatal(err)
	}
	state, ok, _ := w.states.LoadFileState(context.Background(), rec.ID)
	return state, ok
}
