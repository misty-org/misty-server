package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func startInternalCollabReplica(t *testing.T, s *apitest.Server) (*httptest.Server, *app.CollabService) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	internalURL := "http://" + srv.Listener.Addr().String()
	service, err := app.NewCollabServiceInternal(s.Database, s.LibraryStore, internalURL)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = service.Router
	srv.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		service.Stop(ctx)
		srv.Close()
		service.Close()
	})
	return srv, service
}

func waitUpdateContaining(t *testing.T, conn *websocket.Conn, doc *ydoc.Doc, want string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for update %q: %v", want, err)
		}
		if kind != websocket.BinaryMessage {
			continue
		}
		msgKind, payload, err := wire.Kind(data)
		if err != nil || msgKind != wire.MessageSync {
			continue
		}
		step, update, err := wire.Sync(payload)
		if err != nil || (step != wire.SyncStep2 && step != wire.SyncUpdate) {
			continue
		}
		if err := doc.Apply(update, nil); err != nil {
			t.Fatal(err)
		}
		text, err := doc.Text("content")
		if err != nil {
			t.Fatal(err)
		}
		if text.String() == want {
			return
		}
	}
}

func TestCollabProxiesWebSocketToOwningInternalReplica(t *testing.T) {
	s := apitest.Start(t)
	// Public origin is distinct from internal pod URLs, matching multi-replica Kubernetes.
	t.Setenv("MISTY_PUBLIC_API_URL", "https://api.example.com/v1")

	serverA, _ := startInternalCollabReplica(t, s)
	serverB, _ := startInternalCollabReplica(t, s)

	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)

	// Ana opens the room on replica A and writes initial text.
	connA := dialRoom(t, serverA, accessToken(t, ana))
	openRoom(t, connA, map[string]any{"space": space, "key": "board:proxied"})
	docA := ydoc.New(true)
	defer docA.Destroy()
	if err := docA.Change(nil, func(tx *ydoc.Tx) { tx.Text("content").Insert(tx, 0, "hello A", nil) }); err != nil {
		t.Fatal(err)
	}
	updateA, err := docA.Update()
	if err != nil {
		t.Fatal(err)
	}
	if err := connA.WriteMessage(websocket.BinaryMessage, wire.UpdateFrame(updateA).Data); err != nil {
		t.Fatal(err)
	}

	// Ben connects to replica B (non-owner): must transparently proxy to replica A instead of sending CloseMoved.
	connB := dialRoom(t, serverB, accessToken(t, ben))
	openedB := openRoom(t, connB, map[string]any{"space": space, "key": "board:proxied"})
	if openedB["role"] != "edit" {
		t.Fatalf("ben opened via replica B: %v", openedB)
	}
	if err := connB.WriteMessage(websocket.BinaryMessage, wire.SyncStep1Frame([]byte{0}).Data); err != nil {
		t.Fatal(err)
	}
	docB := ydoc.New(true)
	defer docB.Destroy()
	waitUpdateContaining(t, connB, docB, "hello A")

	// Ben edits via proxied connection on replica B; Ana receives the live update on replica A.
	if err := docB.Change(nil, func(tx *ydoc.Tx) { tx.Text("content").Insert(tx, 7, " + B", nil) }); err != nil {
		t.Fatal(err)
	}
	updateB, err := docB.Update()
	if err != nil {
		t.Fatal(err)
	}
	if err := connB.WriteMessage(websocket.BinaryMessage, wire.UpdateFrame(updateB).Data); err != nil {
		t.Fatal(err)
	}
	waitUpdateContaining(t, connA, docA, "hello A + B")

	// Hop guard: dialing replica B with X-Misty-Internal-Hop set must NOT loop or leak replica A's internal URL.
	hopHeader := http.Header{api.InternalHopHeader: []string{"1"}}
	hopped := dialRoomWith(t, serverB, accessToken(t, ben), hopHeader)
	code, said := refusedRoom(t, hopped, map[string]any{"space": space, "key": "board:proxied"})
	if code != wire.CloseMoved || said["url"] != "https://api.example.com" {
		t.Fatalf("hopped collab closed with code=%d said=%v, want CloseMoved to https://api.example.com", code, said)
	}

	closeRoom(connB)
	closeRoom(connA)
}
