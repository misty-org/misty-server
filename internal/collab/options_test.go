package collab

import "testing"

func TestOptions(t *testing.T) {
	plain, err := ParseRequested([]byte(`{"history":true,"gc":false}`))
	if err != nil {
		t.Fatal(err)
	}
	options := plain.New()
	if options.File != "" || options.Sealed || options.GC || !options.History {
		t.Fatalf("plain %+v", options)
	}
	if stored := ParseStoredOptions(options.JSON()); stored != options {
		t.Fatalf("plain round trip %+v", stored)
	}
	sealed, err := ParseRequested([]byte(`{"file":"art_a","project":"prj_a","sealed":true}`))
	if err != nil {
		t.Fatal(err)
	}
	room := sealed.New()
	if room.File != "art_a" || room.Project != "prj_a" || !room.Sealed || !room.GC || room.History {
		t.Fatalf("sealed %+v", room)
	}
	if stored := ParseStoredOptions(room.JSON()); stored != room {
		t.Fatalf("sealed round trip %+v", stored)
	}
	if sealed.Fits(options) {
		t.Fatal("a sealed open fits a plain room")
	}
	empty, _ := ParseRequested(nil)
	if !empty.Fits(options) || !empty.Fits(room) {
		t.Fatal("leaving options out does not take the room's")
	}
	if stored := ParseStoredOptions([]byte(`{"file":"drv_a","text":"text","history":false,"gc":true}`)); stored.File != "" || stored.Sealed {
		t.Fatalf("a stored plain file room came back as one: %+v", stored)
	}
	for _, bad := range []string{
		`[]`, `{"history":"yes"}`, `{"file":""}`,
		`{"file":"art_a"}`, `{"file":"art_a","text":null}`, `{"project":"prj_a"}`,
		`{"file":"art_a","project":"prj_a"}`, `{"sealed":true,"project":"prj_a"}`,
		`{"file":"art_a","project":"prj_a","sealed":true,"history":true}`,
	} {
		if _, err := ParseRequested([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
