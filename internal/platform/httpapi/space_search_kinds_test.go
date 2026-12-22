package api

import "testing"

func TestSpaceSearchKinds(t *testing.T) {
	for raw, want := range map[string]bool{"": true, "message": true, "messages": true, "notes": false, "note,message": false, "drawing": false} {
		if validSpaceSearchKinds(raw) != want {
			t.Errorf("unexpected search acceptance for %q", raw)
		}
	}
}
