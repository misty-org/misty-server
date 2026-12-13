package collab

import "testing"

func TestOptions(t *testing.T) {
	plain, err := ParseRequested([]byte(`{"history":true,"gc":false}`))
	if err != nil {
		t.Fatal(err)
	}
	options := plain.New()
	if options.File != "" || options.GC || !options.History {
		t.Fatalf("plain %+v", options)
	}
	if stored := ParseStoredOptions(options.JSON()); stored != options {
		t.Fatalf("plain round trip %+v", stored)
	}
	file, err := ParseRequested([]byte(`{"file":"art_a"}`))
	if err != nil {
		t.Fatal(err)
	}
	room := file.New()
	if room.File != "art_a" || room.Mode != "" || !room.GC || room.History {
		t.Fatalf("file %+v", room)
	}
	if stored := ParseStoredOptions(room.JSON()); stored != room {
		t.Fatalf("file round trip %+v", stored)
	}
	if file.Fits(options) {
		t.Fatal("a file open fits a room over no file")
	}
	if stored := ParseStoredOptions([]byte(`{"file":"art_a","project":"prj_a","sealed":true,"gc":true}`)); stored != room {
		t.Fatalf("a room stored as sealed reads as %+v", stored)
	}
	empty, _ := ParseRequested(nil)
	if !empty.Fits(options) || !empty.Fits(room) {
		t.Fatal("leaving options out does not take the room's")
	}
	fileRoom, err := ParseRequested([]byte(`{"file":"art_a","mode":"oplog"}`))
	if err != nil {
		t.Fatal(err)
	}
	oplog := fileRoom.New()
	if oplog.File != "art_a" || oplog.Mode != "oplog" {
		t.Fatalf("oplog %+v", oplog)
	}
	if stored := ParseStoredOptions(oplog.JSON()); stored != oplog {
		t.Fatalf("oplog round trip %+v", stored)
	}
	for _, bad := range []string{
		`[]`, `{"history":"yes"}`, `{"file":""}`,
		`{"project":"prj_a"}`, `{"mode":"unknown"}`,
		`{"file":"art_a","project":"prj_a"}`, `{"sealed":true,"project":"prj_a"}`,
		`{"file":"art_a","project":"prj_a","sealed":true}`, `{"file":"art_a","sealed":false}`,
	} {
		if _, err := ParseRequested([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
