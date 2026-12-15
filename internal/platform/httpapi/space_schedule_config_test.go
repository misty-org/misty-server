package api

import (
	"github.com/misty-org/misty-server/internal/platform/db"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScheduleIfMatch(t *testing.T) {
	version := strings.Repeat("a", 64)
	tag := "\"" + version + "\""
	for _, tc := range []struct {
		name string
		tags []string
		ok   bool
		want string
	}{
		{"legacy", nil, true, ""},
		{"reviewed", []string{tag}, true, version},
		{"empty", []string{""}, false, ""},
		{"wildcard", []string{"*"}, false, ""},
		{"unquoted", []string{version}, false, ""},
		{"invalid", []string{strings.ReplaceAll(tag, "a", "x")}, false, ""},
		{"weak", []string{"W/" + tag}, false, ""},
		{"duplicate", []string{tag, tag}, false, ""},
		{"multiple", []string{tag + ", " + tag}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPatch, "/", nil)
			for _, tag := range tc.tags {
				r.Header.Add("If-Match", tag)
			}
			w := httptest.NewRecorder()
			got, ok := scheduleIfMatch(w, r)
			if ok != tc.ok || got != tc.want || (!ok && w.Code != http.StatusBadRequest) {
				t.Fatalf("version=%q ok=%v status=%v", got, ok, w.Code)
			}
		})
	}
	w := httptest.NewRecorder()
	writeAutomationError(w, db.ErrScheduleChanged)
	if w.Code != http.StatusPreconditionFailed || !strings.Contains(w.Body.String(), "schedule_changed") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}
