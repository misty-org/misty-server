package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestScheduleCancelVersion(t *testing.T) {
	version := strings.Repeat("c", 64)
	tag := "\"" + version + "\""
	for _, tt := range []struct {
		name, tag, body string
		code            int
	}{
		{"reviewed", tag, "{}", 200},
		{"no body", tag, "", 200},
		{"missing", "", "{}", 428},
		{"weak", "W/" + tag, "{}", 400},
		{"wildcard", "*", "{}", 400},
		{"injected target", tag, `{"attempt_id":"other"}`, 400},
		{"injected owner", tag, `{"user_id":"owner"}`, 400},
		{"null", tag, "null", 400},
		{"trailing", tag, "{}{}", 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
			if tt.tag != "" {
				req.Header.Set("If-Match", tt.tag)
			}
			w := httptest.NewRecorder()
			got, ok := scheduleCancelVersion(w, req)
			if (ok && got != version) || ok != (tt.code == 200) || w.Code != tt.code {
				t.Fatalf("version=%q ok=%v status=%d", got, ok, w.Code)
			}
		})
	}
	w := httptest.NewRecorder()
	writeAutomationError(w, db.ErrScheduleAttemptNotRunning)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "schedule_attempt_not_running") {
		t.Fatalf("race: %d %s", w.Code, w.Body.String())
	}
}
