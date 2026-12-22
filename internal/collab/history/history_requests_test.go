package history_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab"
	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/history"
	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
)

type unreliable struct {
	*store
	mu     sync.Mutex
	broken error
}

func (u *unreliable) breakWith(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.broken = err
}

func (u *unreliable) failure() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.broken
}

func (u *unreliable) Versions(ctx context.Context, roomID string) ([]history.Version, error) {
	if err := u.failure(); err != nil {
		return nil, err
	}
	return u.store.Versions(ctx, roomID)
}

func (u *unreliable) ReadVersion(ctx context.Context, roomID, id string) (history.Version, []byte, error) {
	if err := u.failure(); err != nil {
		return history.Version{}, nil, err
	}
	return u.store.ReadVersion(ctx, roomID, id)
}

type historyWorld struct {
	memory *unreliable
	rooms  *collab.Rooms
	days   int
}

func newHistoryWorld(t *testing.T, days int) *historyWorld {
	t.Helper()
	w := &historyWorld{memory: &unreliable{store: &store{versions: map[string]history.Version{}, states: map[string][]byte{}}}, days: days}
	gate := admit.Gate{
		VerifyPerson: func(token string) (admit.PersonToken, error) {
			if token != "person" && token != "reader" {
				return admit.PersonToken{}, admit.ErrUnauthorized
			}
			return admit.PersonToken{UserID: token, SessionID: "s"}, nil
		},
		File: func(_ context.Context, _, _, user string) (admit.FileAccess, error) {
			return admit.FileAccess{Read: true, Write: user != "reader"}, nil
		},
		Member: func(context.Context, string, string) (admit.Member, error) { return admit.Member{Name: "Ana"}, nil },
	}
	limits := func(context.Context, string) (int, error) { return w.days, nil }
	w.rooms = collab.New(collab.Config{Store: w.memory, Gate: gate, PublicURL: "https://p", Logf: func(string, ...any) {},
		Bindings: []collab.BindingFactory{history.Factory(w.memory, limits)}})
	return w
}

func (w *historyWorld) open(t *testing.T, token string) (*conn, *collab.Session) {
	t.Helper()
	client := &conn{frames: make(chan wire.Frame, 1024)}
	session := w.rooms.Open(client, admit.TokenCredential(token))
	key, options := "notes", map[string]any{"history": true}
	if token == "reader" {
		key = "file:art_read"
		options["file"] = "art_read"
	}
	session.Receive(wire.TextFrame(map[string]any{"type": "open", "v": 1, "space": "sp", "key": key, "options": options}))
	select {
	case <-session.Opened():
	case <-time.After(5 * time.Second):
		t.Fatal("the room never opened")
	}
	return client, session
}

func ask(session *collab.Session, kind string, request int, version string) {
	fields := map[string]any{"option": "history", "type": kind, "request": request}
	if version != "" {
		fields["version"] = version
	}
	session.Receive(wire.TextFrame(fields))
}

func (w *historyWorld) seed(at time.Time, id, text string) {
	doc := ydoc.New(true)
	_ = doc.Change(nil, func(tx *ydoc.Tx) { tx.Text("title").Replace(tx, text) })
	state, _ := doc.Update()
	_ = w.memory.AddVersion(context.Background(), "", history.Version{ID: id, At: at, Size: len(state), Checksum: id}, state)
}

func TestAViewerListsAndReadsVersionsButCannotRestoreThem(t *testing.T) {
	w := newHistoryWorld(t, 0)
	w.seed(time.Now().Add(-time.Hour), "v_old", "Old")
	viewer, session := w.open(t, "reader")
	ask(session, "list", 1, "")
	if listed := viewer.option(t, "list"); len(listed["versions"].([]any)) != 1 {
		t.Fatalf("a viewer listed %v", listed)
	}
	ask(session, "read", 2, "v_old")
	viewer.option(t, "read")
	ask(session, "restore", 3, "v_old")
	if failure := viewer.option(t, "error"); failure["code"] != "read_only" || failure["request"] != float64(3) {
		t.Fatalf("a viewer's restore was answered %v", failure)
	}
	ask(session, "rewrite", 4, "")
	if failure := viewer.option(t, "error"); failure["code"] != "unknown_type" {
		t.Fatalf("an unknown request was answered %v", failure)
	}
	session.Closed()
}

func TestVersionsPastTheSpacesHistoryWindowCannotBeSeen(t *testing.T) {
	w := newHistoryWorld(t, 2)
	w.seed(time.Now().Add(-72*time.Hour), "v_gone", "Gone")
	w.seed(time.Now().Add(-time.Hour), "v_kept", "Kept")
	client, session := w.open(t, "person")
	ask(session, "list", 1, "")
	listed := client.option(t, "list")
	versions := listed["versions"].([]any)
	if len(versions) != 1 || versions[0].(map[string]any)["id"] != "v_kept" {
		t.Fatalf("the list showed %v", versions)
	}
	for i, id := range []string{"v_gone", "../etc", ""} {
		ask(session, "read", 2+i, id)
		if failure := client.option(t, "error"); failure["code"] != "not_found" {
			t.Fatalf("reading %q was answered %v", id, failure)
		}
	}
	ask(session, "restore", 9, "v_gone")
	if failure := client.option(t, "error"); failure["code"] != "not_found" {
		t.Fatalf("restoring a version past the window was answered %v", failure)
	}
	session.Closed()
}

func TestAHistoryStoreFailureIsAnsweredAsAFailure(t *testing.T) {
	w := newHistoryWorld(t, 0)
	w.seed(time.Now().Add(-time.Hour), "v_one", "One")
	client, session := w.open(t, "person")
	w.memory.breakWith(errors.New("the database is down"))
	ask(session, "list", 1, "")
	if failure := client.option(t, "error"); failure["code"] != "history_failed" {
		t.Fatalf("a failed list was answered %v", failure)
	}
	ask(session, "read", 2, "v_one")
	if failure := client.option(t, "error"); failure["code"] != "history_failed" {
		t.Fatalf("a failed read was answered %v", failure)
	}
}

func TestRestoringKeepsTheCurrentDocumentAsAVersionFirst(t *testing.T) {
	w := newHistoryWorld(t, 0)
	w.seed(time.Now().Add(-time.Hour), "v_first", "First")
	client, session := w.open(t, "person")
	ctx := context.Background()
	if err := w.rooms.Change(ctx, admit.TokenCredential("person"), "sp", "notes", update(t, ydoc.New(true), "Now"), nil); err != nil {
		t.Fatal(err)
	}
	ask(session, "restore", 1, "v_first")
	client.option(t, "restored")
	versions, _ := w.memory.store.Versions(ctx, "")
	if len(versions) != 2 {
		t.Fatalf("restoring kept %d versions, want the restored one and the one it replaced", len(versions))
	}
	_, state, _ := w.memory.store.ReadVersion(ctx, "", versions[1].ID)
	doc, err := ydoc.Load(state, true)
	if err != nil {
		t.Fatal(err)
	}
	if title, _ := doc.Text("title"); title.String() != "Now" {
		t.Fatalf("the kept version holds %q", title.String())
	}
	content, err := w.rooms.Read(ctx, admit.TokenCredential("person"), "sp", "notes", true)
	if err != nil || content.JSON["title"] != "First" {
		t.Fatalf("after restore %v %v", content.JSON, err)
	}
	session.Closed()
}
