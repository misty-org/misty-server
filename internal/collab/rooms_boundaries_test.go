package collab

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/wire"
)

func opened(t *testing.T, w *testWorld, id, token, key string, options any) (*fakeConn, *Session) {
	t.Helper()
	conn, session := w.join(t, id, token, key, options)
	conn.text(t, "opened")
	return conn, session
}

func TestAPurgedRoomClosesEveryoneAndOnlyThatRoom(t *testing.T) {
	w := newWorld(t)
	gone, goneSession := opened(t, w, "gone", "person-ana", "purged", nil)
	kept, _ := opened(t, w, "kept", "person-sam", "other", nil)
	rec, _ := w.store.FindRoom(context.Background(), "sp_one", "purged")
	w.rooms.Control([]byte(`{"type":"collab.purged","room_id":""}`))
	w.rooms.Control([]byte(`not json`))
	w.rooms.Control([]byte(`{"type":"collab.purged","room_id":"` + rec.ID + `"}`))
	if code := gone.waitClosed(t); code != wire.CloseGone {
		t.Fatalf("a purged room closed with %d", code)
	}
	goneSession.Receive(syncUpdate(textUpdate(t, "late")))
	w.rooms.Control([]byte(`{"type":"space.deleted","space_id":"sp_other"}`))
	select {
	case <-kept.closed:
		t.Fatal("deleting another Space closed this one's room")
	case <-time.After(100 * time.Millisecond):
	}
	w.rooms.Control([]byte(`{"type":"space.deleted","space_id":"sp_one"}`))
	if code := kept.waitClosed(t); code != wire.CloseGone {
		t.Fatalf("a deleted Space's room closed with %d", code)
	}
}

func TestARecheckClosesOnlyWhoeverLostAccess(t *testing.T) {
	w := newWorld(t)
	leaving, _ := opened(t, w, "leaving", "person-sam", "shared", nil)
	staying, _ := opened(t, w, "staying", "person-ana", "shared", nil)
	w.members["sam"] = false
	w.rooms.Control([]byte(`{"type":"collab.access_recheck"}`))
	if code := leaving.waitClosed(t); code != wire.CloseAccessChanged {
		t.Fatalf("a removed member closed with %d", code)
	}
	select {
	case <-staying.closed:
		t.Fatal("a member whose access held was closed")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestFramesARoomCannotReadCloseOnlyTheirSender(t *testing.T) {
	w := newWorld(t)
	other, _ := opened(t, w, "other", "person-sam", "frames", nil)
	cases := []struct {
		frame wire.Frame
		want  int
	}{
		{wire.Frame{Text: true, Data: []byte("{not json")}, wire.CloseBadFrame},
		{wire.BinaryFrame([]byte{99}), wire.CloseBadFrame},
		{wire.BinaryFrame([]byte{0, 9}), wire.CloseBadFrame},
		{wire.BinaryFrame(append([]byte{1}, 5, 1, 2)), wire.CloseBadFrame},
		{wire.UpdateFrame([]byte{1, 2, 3}), wire.CloseBadFrame},
		{wire.BinaryFrame(bytes.Repeat([]byte{0}, wire.MaxFrameBytes+1)), wire.CloseTooLarge},
	}
	for i, c := range cases {
		conn, session := opened(t, w, "bad"+string(rune('a'+i)), "person-ana", "frames", nil)
		session.Receive(c.frame)
		if code := conn.waitClosed(t); code != c.want {
			t.Errorf("case %d closed with %d, want %d", i, code, c.want)
		}
	}
	select {
	case <-other.closed:
		t.Fatal("another connection was closed for someone else's frame")
	default:
	}
}

func TestATextFrameReachesOnlyItsOption(t *testing.T) {
	w := newWorld(t)
	conn, session := opened(t, w, "texts", "person-ana", "texts", nil)
	session.Receive(wire.TextFrame(map[string]any{"type": "hello"}))
	session.Receive(wire.TextFrame(map[string]any{"option": "files", "type": "file_saved", "request": 7}))
	reply := conn.text(t, "error")
	if reply["code"] != "unknown_option" || reply["option"] != "files" || reply["request"] != float64(7) {
		t.Fatalf("an unknown option was answered %v", reply)
	}
}

func TestSyncStepOneIsAnsweredWithWhatTheAskerLacks(t *testing.T) {
	w := newWorld(t)
	_, writer := opened(t, w, "writer", "person-ana", "sync", nil)
	writer.Receive(syncUpdate(textUpdate(t, "shared")))
	reader, session := opened(t, w, "reader", "person-sam", "sync", nil)
	session.Receive(wire.SyncStep1Frame([]byte{0}))
	session.Receive(wire.BinaryFrame([]byte{wire.MessageAwarenessQuery}))
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame := <-reader.frames:
			if frame.Text {
				continue
			}
			kind, payload, err := wire.Kind(frame.Data)
			if err != nil || kind != wire.MessageSync {
				continue
			}
			if step, update, err := wire.Sync(payload); err == nil && step == wire.SyncStep2 && len(update) > 2 {
				return
			}
		case <-deadline:
			t.Fatal("sync step one was never answered with the room's content")
		}
	}
}

func TestReadingARoomNobodyHoldsLoadsItsSavedDocument(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.rooms.Change(ctx, admit.TokenCredential("person-ana"), "sp_one", "stored", textUpdate(t, "kept"), nil); err != nil {
		t.Fatal(err)
	}
	rec, _ := w.store.FindRoom(ctx, "sp_one", "stored")
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		w.rooms.mu.Lock()
		held := w.rooms.rooms[rec.ID] != nil
		w.rooms.mu.Unlock()
		if !held {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("the room never unloaded")
		}
	}
	content, err := w.rooms.Read(ctx, admit.TokenCredential("person-sam"), "sp_one", "stored", false)
	if err != nil || len(content.Update) == 0 {
		t.Fatalf("read %d bytes, %v", len(content.Update), err)
	}
	if _, err := w.rooms.Read(ctx, admit.TokenCredential("person-eve"), "sp_one", "stored", true); admit.CodeOf(err) != wire.CloseForbidden {
		t.Fatalf("a stranger read the room: %v", err)
	}
	w.store.refuse = true
	_ = w.store.SetRoomOwner(ctx, rec.ID, "https://owner.example")
	var moved *Moved
	if _, err := w.rooms.Read(ctx, admit.TokenCredential("person-sam"), "sp_one", "stored", true); !errors.As(err, &moved) || moved.URL != "https://owner.example" {
		t.Fatalf("a room held elsewhere was read here: %v", err)
	}
}

func TestOnlyAnEditorChangesARoomAndOnlyWithinTheFrameLimit(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.rooms.Change(ctx, admit.TokenCredential("integration-reader"), "sp_one", "bot:view", textUpdate(t, "x"), nil); admit.CodeOf(err) != wire.CloseForbidden {
		t.Fatalf("a viewer changed a room: %v", err)
	}
	if err := w.rooms.Change(ctx, admit.TokenCredential("person-ana"), "sp_one", "file", textUpdate(t, "x"), []byte(`{"project":"prj_a"}`)); admit.CodeOf(err) != wire.CloseBadOpen {
		t.Fatalf("an invalid project room was changed: %v", err)
	}
	if err := w.rooms.Change(ctx, admit.TokenCredential("person-ana"), "sp_one", "big", make([]byte, wire.MaxFrameBytes+1), nil); admit.CodeOf(err) != wire.CloseTooLarge {
		t.Fatalf("an oversized change was taken: %v", err)
	}
	if err := w.rooms.Change(ctx, admit.TokenCredential("person-ana"), "sp_one", "garbled", []byte{1, 2, 3}, nil); admit.CodeOf(err) != wire.CloseBadFrame {
		t.Fatalf("a garbled change was taken: %v", err)
	}
}

func TestIdentifyNamesOnlyAKnownToken(t *testing.T) {
	w := newWorld(t)
	if who, err := w.rooms.Identify(admit.TokenCredential("person-ana")); err != nil || who != "person:ana" {
		t.Fatalf("identify %q %v", who, err)
	}
	if who, err := w.rooms.Identify(admit.TokenCredential("integration-one")); err != nil || who != "integration:one" {
		t.Fatalf("identify %q %v", who, err)
	}
	if _, err := w.rooms.Identify(admit.TokenCredential("forged")); admit.CodeOf(err) != wire.CloseUnauthorized {
		t.Fatalf("a forged token was identified: %v", err)
	}
}

func TestHandBackMovesEveryConnectionToThePublicAddress(t *testing.T) {
	w := newWorld(t)
	conn, _ := opened(t, w, "held", "person-ana", "handed", nil)
	w.rooms.HandBack()
	if code := conn.waitClosed(t); code != wire.CloseMoved {
		t.Fatalf("hand back closed with %d", code)
	}
	if moved := conn.text(t, "moved"); moved["url"] != "https://public.example" {
		t.Fatalf("moved %v", moved)
	}
}
