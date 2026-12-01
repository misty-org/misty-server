package file_test

import (
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
)

func dirtyAppRoom(t *testing.T, w *world) (*client, *client, map[string]any) {
	t.Helper()
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", appRoom)
	a.loadApp(1, 4)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 4})
	clean := a.writer(func(said map[string]any) bool { return said["dirty"] == false && said["base"] == float64(4) })
	a.change(func(tx *ydoc.Tx) { tx.Map("content").Set(tx, "value", int64(2)) })
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	return a, s, clean
}

func TestWhileTheWriterKeepsADirtyAppRoomEveryCopyPausesThenTheRoomReloadsNamingTheKeptVersion(t *testing.T) {
	w := newWorld(t, 4)
	a, s, clean := dirtyAppRoom(t, w)
	s.send(map[string]any{"type": "file_resolve", "version": 8})
	if declined := s.hear("file_resolve_declined"); declined["version"] != float64(8) {
		t.Fatalf("a non-writer's resolve was answered %v", declined)
	}
	a.send(map[string]any{"type": "file_resolve", "version": 8})
	s.until("file_resolving", func(said map[string]any) bool { return said["version"] == float64(8) })
	a.hear("file_resolving")
	s.send(map[string]any{"type": "file_resolve", "version": 8})
	s.hear("file_resolving")
	s.catchUp()
	s.change(func(tx *ydoc.Tx) { tx.Map("content").Set(tx, "other", int64(3)) })
	a.send(map[string]any{"type": "file_kept", "version": 8, "kept_name": "notes (kept)", "fingerprint": a.fingerprint()})
	a.silent("file_writer", 400*time.Millisecond)
	w.item.set(func(a *artifact) { a.versions.Version, a.versions.ContentVersion = 8, 8 })
	a.send(map[string]any{"type": "file_kept", "version": 8, "kept_name": "notes (kept)", "fingerprint": a.fingerprint()})
	told := s.writer(func(said map[string]any) bool { return said["kept_name"] == "notes (kept)" })
	if told["resolving"] != float64(8) || told["kept_fingerprint"] != a.fingerprint() {
		t.Fatalf("the kept version was told as %v", told)
	}
	s.send(map[string]any{"type": "file_reload", "version": 8, "kept": true, "fingerprint": a.fingerprint(), "kept_name": "x"})
	s.silent("file_writer", 300*time.Millisecond)
	keptAs := a.fingerprint()
	a.send(map[string]any{"type": "file_reload", "version": 8, "kept": true, "fingerprint": keptAs, "kept_name": "notes (kept)"})
	reloaded := s.writer(func(said map[string]any) bool { return said["generation"] != clean["generation"] })
	if reloaded["kept"] != true || reloaded["kept_name"] != "notes (kept)" || reloaded["fingerprint"] != keptAs {
		t.Fatalf("the reload said %v", reloaded)
	}
	for _, c := range []*client{a, s} {
		if code := c.closedWith(); code != wire.CloseMoved {
			t.Fatalf("the reload closed a connection with %d", code)
		}
	}
	fresh := w.open(t, "sam", "drv_notes", appRoom)
	fresh.writer(func(said map[string]any) bool { return said["writer"] == true })
	fresh.catchUp()
	time.Sleep(100 * time.Millisecond)
	if fresh.fingerprint() == keptAs {
		t.Fatal("the reloaded room still held the kept content")
	}
}

func TestAPauseEndsWhenASaveCoversItsVersionOrTheWriterSaysTheFileChangedOutside(t *testing.T) {
	w := newWorld(t, 4)
	a, s, _ := dirtyAppRoom(t, w)
	a.send(map[string]any{"type": "file_resolve", "version": 3})
	a.hear("file_resolve_declined")
	a.send(map[string]any{"type": "file_resolve", "version": 6})
	s.hear("file_resolving")
	w.item.set(func(a *artifact) { a.versions.Version, a.versions.ContentVersion, a.versions.ModifiedBy = 6, 6, "ana" })
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 6})
	ended := s.writer(func(said map[string]any) bool { return said["base"] == float64(6) && said["resolving"] == nil })
	if ended["dirty"] != false {
		t.Fatalf("the pause ended as %v", ended)
	}
	a.change(func(tx *ydoc.Tx) { tx.Map("content").Set(tx, "value", int64(5)) })
	a.send(map[string]any{"type": "file_resolve", "version": 9})
	s.until("file_resolving", func(said map[string]any) bool { return said["version"] == float64(9) })
	a.send(map[string]any{"type": "file_outside"})
	s.hear("file_outside")
	s.writer(func(said map[string]any) bool { return said["resolving"] == nil })
	a.send(map[string]any{"type": "file_resolve", "version": 9})
	s.hear("file_resolving")
	a.send(map[string]any{"type": "file_outside"})
	a.send(map[string]any{"type": "file_resolve", "version": 9})
	if declined := a.hear("file_resolve_declined"); declined["version"] != float64(9) {
		t.Fatalf("a third try was answered %v", declined)
	}
}

func TestATextRoomsWriterKeepsItsTextAsAnEarlierVersionAndTheRoomReloadsNamingIt(t *testing.T) {
	w := newWorld(t, 3)
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", textRoom)
	a.loadText("hello", 3)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	clean := a.writer(func(said map[string]any) bool { return said["loaded"] == true && said["dirty"] == false })
	a.change(func(tx *ydoc.Tx) { tx.Text("text").Insert(tx, 5, " there", nil) })
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	w.item.set(func(a *artifact) { a.versions.Version, a.versions.ContentVersion = 8, 8 })
	a.send(map[string]any{"type": "file_resolve", "version": 8})
	s.hear("file_resolving")
	reloaded := s.writer(func(said map[string]any) bool { return said["generation"] != clean["generation"] })
	if reloaded["kept"] != true || reloaded["kept_name"] != "notes (kept)" {
		t.Fatalf("the reload said %v", reloaded)
	}
	if kept := w.item.keptNow(); len(kept) != 1 || kept[0].text != "hello there" || kept[0].user != "ana" {
		t.Fatalf("the room kept %+v", kept)
	}
	for _, c := range []*client{a, s} {
		if code := c.closedWith(); code != wire.CloseMoved {
			t.Fatalf("the reload closed a connection with %d", code)
		}
	}
	if saves := w.item.savesNow(); len(saves) != 0 {
		t.Fatalf("a resolved room still saved %+v", saves)
	}
}

func TestATextRoomWhoseCopyCannotBeKeptStopsSavingInstead(t *testing.T) {
	w := newWorld(t, 3)
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadText("hello", 3)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false })
	a.change(func(tx *ydoc.Tx) { tx.Text("text").Insert(tx, 5, "!", nil) })
	w.item.set(func(a *artifact) { a.versions.Version, a.versions.ContentVersion = 8, 8; a.refuse["ana"] = true })
	a.send(map[string]any{"type": "file_resolve", "version": 8})
	a.hear("file_resolving")
	stopped := a.writer(func(said map[string]any) bool { return said["outside"] == true })
	if stopped["drive_version"] != float64(8) || stopped["resolving"] != nil {
		t.Fatalf("the failed keep said %v", stopped)
	}
	if kept := w.item.keptNow(); len(kept) != 0 {
		t.Fatalf("a refused copy was kept: %+v", kept)
	}
}
