package file_test

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
)

func TestARoomWithNoFileHasNoFileState(t *testing.T) {
	w := newWorld(t, 1)
	a := w.open(t, "ana", "board", nil)
	a.send(map[string]any{"type": "file_reload", "version": 9})
	if reply := a.hear("error"); reply["code"] != "unknown_option" {
		t.Fatalf("a room with no file answered %v", reply)
	}
	if w.states.count() != 0 {
		t.Fatal("a room with no file kept file state")
	}
}

func TestTheFirstEditorWritesAndTheWriterIsHandedOverAsPeopleLeave(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	first := a.writer(func(said map[string]any) bool { return said["writer"] == true })
	if first["loaded"] != false || first["read_only"] != false || first["generation"] == "" {
		t.Fatalf("the first writer was told %v", first)
	}
	s := w.open(t, "sam", "drv_notes", appRoom)
	second := s.writer(func(map[string]any) bool { return true })
	if second["writer"] != false || second["has_writer"] != true || second["generation"] != first["generation"] {
		t.Fatalf("the second editor was told %v", second)
	}
	v := w.open(t, "viv", "drv_notes", appRoom)
	viewer := v.writer(func(map[string]any) bool { return true })
	if viewer["writer"] != false || viewer["read_only"] != true {
		t.Fatalf("a viewer was told %v", viewer)
	}
	a.leave()
	handed := s.writer(func(said map[string]any) bool { return said["writer"] == true })
	if handed["generation"] != first["generation"] {
		t.Fatalf("the hand-over changed the generation: %v", handed)
	}
	s.leave()
	if said := v.writer(func(said map[string]any) bool { return said["has_writer"] == false }); said["writer"] != false {
		t.Fatalf("a viewer became the writer: %v", said)
	}
}

func TestTheWriterMovesToTheSamePersonsNewerConnection(t *testing.T) {
	w := newWorld(t, 4)
	older := w.open(t, "ana", "drv_notes", appRoom)
	older.writer(func(said map[string]any) bool { return said["writer"] == true })
	newer := w.open(t, "ana", "drv_notes", appRoom)
	newer.writer(func(said map[string]any) bool { return said["writer"] == true })
	older.writer(func(said map[string]any) bool { return said["writer"] == false })
}

func TestTheWriterMovesOnReleaseAndOnlyTheWriterTellsOthersOfAnOutsideChange(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", appRoom)
	s.writer(func(map[string]any) bool { return true })
	s.send(map[string]any{"type": "file_outside"})
	a.silent("file_outside", 200*time.Millisecond)
	a.send(map[string]any{"type": "file_outside"})
	s.hear("file_outside")
	s.send(map[string]any{"type": "file_writer_release"})
	a.send(map[string]any{"type": "file_writer_release"})
	s.writer(func(said map[string]any) bool { return said["writer"] == true })
}

func TestTheRoomIsCleanOnlyWhileItHoldsWhatWasSaved(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", appRoom)
	a.loadApp(1, 4)
	a.writer(func(said map[string]any) bool { return said["loaded"] == true && said["dirty"] == true })
	s.send(map[string]any{"type": "file_saved", "fingerprint": "not-this-document"})
	a.silent("file_writer", 400*time.Millisecond)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 4})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false && said["base"] == float64(4) })
	a.change(func(tx *ydoc.Tx) { tx.Map("content").Set(tx, "value", int64(2)) })
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	s.catchUp()
	s.send(map[string]any{"type": "file_saved", "fingerprint": s.fingerprint()})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false })
	if state, _ := w.state(t, "drv_notes"); state.SavedFingerprint != a.fingerprint() || state.BaseVersion != 4 {
		t.Fatalf("the saved state is %+v", state)
	}
}

func TestTheBaseRisesOnlyToARevisionTheArtifactConfirms(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", appRoom)
	a.loadApp(1, 4)
	a.writer(func(said map[string]any) bool { return said["loaded"] == true })
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 9})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false })
	a.silent("file_writer", 400*time.Millisecond)
	if state, _ := w.state(t, "drv_notes"); state.BaseVersion != 0 {
		t.Fatalf("a revision the artifact never reached became the base: %+v", state)
	}
	w.item.set(func(a *artifact) { a.versions.Version, a.versions.ContentVersion, a.versions.ModifiedBy = 6, 6, "sam" })
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 6})
	a.silent("file_writer", 400*time.Millisecond)
	s.catchUp()
	s.send(map[string]any{"type": "file_saved", "fingerprint": s.fingerprint(), "version": 6})
	a.writer(func(said map[string]any) bool { return said["base"] == float64(6) })
	w.item.set(func(a *artifact) { a.refuse["ana"] = true; a.versions.Version, a.versions.ContentVersion = 7, 7 })
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 7})
	a.silent("file_writer", 400*time.Millisecond)
	if state, _ := w.state(t, "drv_notes"); state.BaseVersion != 6 {
		t.Fatalf("a refused artifact still moved the base: %+v", state)
	}
}

func TestARenameCountsAsKnownUntilTheHostReportsContentVersions(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadApp(1, 4)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 4})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false && said["base"] == float64(4) })
	a.send(map[string]any{"type": "file_saved", "renamed": 5})
	said := a.writer(func(said map[string]any) bool { return said["renamed"] == float64(5) })
	if said["base"] != float64(4) || said["dirty"] != false {
		t.Fatalf("a rename moved the base or dirtied the room: %v", said)
	}
	generation := said["generation"]
	a.send(map[string]any{"type": "file_reload", "version": 5})
	a.silent("file_writer", 400*time.Millisecond)
	a.send(map[string]any{"type": "file_mode", "content": true})
	a.send(map[string]any{"type": "file_saved", "renamed": 6})
	a.send(map[string]any{"type": "file_reload", "version": 5})
	if reloaded := a.writer(func(said map[string]any) bool { return said["generation"] != generation }); reloaded["loaded"] != false {
		t.Fatalf("the reload said %v", reloaded)
	}
	if code := a.closedWith(); code != wire.CloseMoved {
		t.Fatalf("the reload closed the writer with %d", code)
	}
}

func TestOnlyACleanRoomReloadsAndEveryConnectionMoves(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	s := w.open(t, "sam", "drv_notes", appRoom)
	v := w.open(t, "viv", "drv_notes", appRoom)
	a.loadApp(1, 4)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint(), "version": 4})
	clean := a.writer(func(said map[string]any) bool { return said["dirty"] == false && said["base"] == float64(4) })
	a.change(func(tx *ydoc.Tx) { tx.Map("content").Set(tx, "value", int64(2)) })
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	a.send(map[string]any{"type": "file_reload", "version": 7})
	a.silent("file_writer", 400*time.Millisecond)
	a.send(map[string]any{"type": "file_saved", "fingerprint": a.fingerprint()})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false })
	a.send(map[string]any{"type": "file_reload", "version": 4})
	s.send(map[string]any{"type": "file_reload", "version": 7})
	v.send(map[string]any{"type": "file_reload", "version": 7})
	a.silent("file_writer", 400*time.Millisecond)
	a.send(map[string]any{"type": "file_reload", "version": 7})
	reloaded := s.writer(func(said map[string]any) bool { return said["generation"] != clean["generation"] })
	if reloaded["loaded"] != false || reloaded["kept"] != false || reloaded["has_writer"] != false {
		t.Fatalf("the reload said %v", reloaded)
	}
	for _, c := range []*client{a, s, v} {
		if code := c.closedWith(); code != wire.CloseMoved {
			t.Fatalf("a reload closed a connection with %d", code)
		}
	}
	eventually(t, "the room's document to be forgotten", func() bool { return !w.store.hasDocument("drv_notes") })
	state, found := w.state(t, "drv_notes")
	if !found || state.Generation != reloaded["generation"] || state.SavedFingerprint != "" || state.BaseVersion != 0 {
		t.Fatalf("the reloaded room kept %+v", state)
	}
	fresh := w.open(t, "ana", "drv_notes", appRoom)
	if said := fresh.writer(func(said map[string]any) bool { return said["writer"] == true }); said["loaded"] != false || said["generation"] != reloaded["generation"] {
		t.Fatalf("the reopened room said %v", said)
	}
}

func TestAnOlderWriterSavesByStateVectorAndOnlyTheRoomsOwnVectorCounts(t *testing.T) {
	w := newWorld(t, 4)
	a := w.open(t, "ana", "drv_notes", appRoom)
	a.writer(func(said map[string]any) bool { return said["writer"] == true })
	a.loadApp(1, 4)
	a.writer(func(said map[string]any) bool { return said["dirty"] == true })
	a.send(map[string]any{"type": "file_saved", "state_vector": base64.StdEncoding.EncodeToString([]byte{1, 2, 3})})
	a.silent("file_writer", 400*time.Millisecond)
	a.mu.Lock()
	vector, _ := a.doc.StateVector()
	a.mu.Unlock()
	a.send(map[string]any{"type": "file_saved", "state_vector": base64.StdEncoding.EncodeToString(vector)})
	a.writer(func(said map[string]any) bool { return said["dirty"] == false })
}
