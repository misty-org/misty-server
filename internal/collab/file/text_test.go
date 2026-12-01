package file_test

import (
	"errors"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
)

func TestATextRoomSavesItsTextAsANewVersionWhenItsLastEditorLeaves(t *testing.T) {
	w := newWorld(t, 3)
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadText("hello world", 3)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	a.writer(func(said map[string]any) bool { return said["loaded"] == true && said["dirty"] == false })
	a.change(func(tx *ydoc.Tx) { tx.Text("text").Delete(tx, 0, 6) })
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	a.leave()
	eventually(t, "the text to be saved", func() bool { return len(w.item.savesNow()) == 1 })
	if saved := w.item.savesNow()[0]; saved != (savedText{user: "ana", text: "world", base: 3}) {
		t.Fatalf("the room saved %+v", saved)
	}
	eventually(t, "the room to be forgotten", func() bool { return w.states.count() == 0 && !w.store.hasDocument("drv_notes") })
	if kept := w.item.keptNow(); len(kept) != 0 {
		t.Fatalf("a clean save kept a copy: %+v", kept)
	}
}

func TestATextRoomTheArtifactRefusesAsStaleStopsAndKeepsItsTextAsAnEarlierVersion(t *testing.T) {
	w := newWorld(t, 8)
	w.item.set(func(a *artifact) { a.stale = true })
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadText("hello", 3)
	stopped := a.until("file_writer", func(said map[string]any) bool { return said["outside"] == true })
	if stopped["drive_version"] != float64(8) {
		t.Fatalf("the stale save said %v", stopped)
	}
	a.change(func(tx *ydoc.Tx) { tx.Text("text").Insert(tx, 5, " there", nil) })
	a.leave()
	eventually(t, "the text to be kept", func() bool { return len(w.item.keptNow()) == 1 })
	if kept := w.item.keptNow()[0]; kept.text != "hello there" || kept.user != "ana" {
		t.Fatalf("the room kept %+v", kept)
	}
	if saves := w.item.savesNow(); len(saves) != 0 {
		t.Fatalf("a stale room still saved %+v", saves)
	}
}

func TestACopysWordStopsATextRoomsSavesOnlyOnceTheArtifactShowsAChange(t *testing.T) {
	w := newWorld(t, 3)
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	v := w.open(t, "viv", "drv_notes", textRoom)
	a.loadText("hello", 3)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	a.writer(func(said map[string]any) bool { return said["loaded"] == true && said["dirty"] == false })
	a.change(func(tx *ydoc.Tx) { tx.Text("text").Insert(tx, 5, " there", nil) })
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	a.send(map[string]any{"type": "file_outside", "version": 3})
	v.send(map[string]any{"type": "file_outside", "version": 9})
	a.send(map[string]any{"type": "file_outside", "version": 8})
	a.silent("file_writer", 400*time.Millisecond)
	w.item.set(func(a *artifact) { a.versions.Version, a.versions.ContentVersion = 8, 8 })
	a.send(map[string]any{"type": "file_outside", "version": 8})
	a.until("file_writer", func(said map[string]any) bool { return said["outside"] == true && said["drive_version"] == float64(8) })
	v.leave()
	a.leave()
	eventually(t, "the text to be kept", func() bool { return len(w.item.keptNow()) == 1 })
	if kept := w.item.keptNow()[0]; kept.text != "hello there" {
		t.Fatalf("the room kept %+v", kept)
	}
	if saves := w.item.savesNow(); len(saves) != 0 {
		t.Fatalf("a stopped room still saved %+v", saves)
	}
}

func TestAStoppedTextRoomKeepsItsTextAsAnotherRecentEditorWhenTheLastCantWrite(t *testing.T) {
	w := newWorld(t, 8)
	w.item.set(func(a *artifact) { a.stale = true })
	s := w.open(t, "sam", "drv_notes", textRoom)
	s.writer(func(said map[string]any) bool { return said["writer"] == true })
	a := w.open(t, "ana", "drv_notes", textRoom)
	s.leave()
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	w.item.set(func(a *artifact) { a.refuse["ana"] = true })
	a.loadText("draft", 3)
	a.until("file_writer", func(said map[string]any) bool { return said["outside"] == true })
	a.leave()
	eventually(t, "the text to be kept", func() bool { return len(w.item.keptNow()) == 1 })
	if kept := w.item.keptNow()[0]; kept.user != "sam" || kept.text != "draft" {
		t.Fatalf("the room kept %+v", kept)
	}
}

func TestATextRoomThatCannotSaveStaysLoadedUntilItCan(t *testing.T) {
	w := newWorld(t, 3)
	w.item.set(func(a *artifact) { a.failSave = errors.New("the store is down") })
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadText("hello", 3)
	a.leave()
	time.Sleep(300 * time.Millisecond)
	if _, found := w.state(t, "drv_notes"); !found || !w.store.hasDocument("drv_notes") {
		t.Fatal("a room whose text was never saved was forgotten")
	}
	w.item.set(func(a *artifact) { a.failSave = nil })
	again := w.open(t, "ana", "drv_notes", textRoom)
	if said := again.writer(func(map[string]any) bool { return true }); said["dirty"] != true || said["loaded"] != true {
		t.Fatalf("the reopened room said %v", said)
	}
	again.leave()
	eventually(t, "the text to be saved", func() bool { return len(w.item.savesNow()) == 1 })
	if saved := w.item.savesNow()[0]; saved.text != "hello" || saved.base != 3 {
		t.Fatalf("the room saved %+v", saved)
	}
}

func TestAnyEditorMayReloadACleanTextRoomButAViewerMayNot(t *testing.T) {
	w := newWorld(t, 3)
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", textRoom)
	v := w.open(t, "viv", "drv_notes", textRoom)
	a.loadText("hello", 3)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	clean := a.writer(func(said map[string]any) bool { return said["loaded"] == true && said["dirty"] == false })
	v.send(map[string]any{"type": "file_reload", "version": 5})
	a.silent("file_writer", 400*time.Millisecond)
	s.send(map[string]any{"type": "file_reload", "version": 5})
	a.writer(func(said map[string]any) bool { return said["generation"] != clean["generation"] })
	for _, c := range []*client{a, s, v} {
		if code := c.closedWith(); code != wire.CloseMoved {
			t.Fatalf("a reload closed a connection with %d", code)
		}
	}
	if saves := w.item.savesNow(); len(saves) != 0 {
		t.Fatalf("a clean reload saved %+v", saves)
	}
}

func TestARenameChangesNothingATextRoomHolds(t *testing.T) {
	w := newWorld(t, 3)
	a := w.open(t, "ana", "drv_notes", textRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadText("hello", 3)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false })
	w.item.set(func(a *artifact) { a.versions.Version = 4 })
	a.send(map[string]any{"type": "file_saved", "renamed": 4})
	a.writer(func(said map[string]any) bool { return said["renamed"] == float64(4) })
	a.change(func(tx *ydoc.Tx) { tx.Text("text").Insert(tx, 5, "!", nil) })
	a.leave()
	eventually(t, "the text to be saved", func() bool { return len(w.item.savesNow()) == 1 })
	if saved := w.item.savesNow()[0]; saved.text != "hello!" || saved.base != 3 {
		t.Fatalf("the renamed room saved %+v", saved)
	}
}
