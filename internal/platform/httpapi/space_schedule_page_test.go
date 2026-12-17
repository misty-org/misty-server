package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpaceScheduleHistoryQuery(t *testing.T) {
	version := strings.Repeat("b", 64)
	for _, tc := range []struct {
		query, tag, before, attempt string
		code                        int
	}{
		{"limit=100", version, "", "", 200},
		{"limit=100&before=auto_1-a", version, "auto_1-a", "", 200},
		{"attempt=auto_1-a", version, "", "auto_1-a", 200},
		{"limit=100", "", "", "", 428},
		{"attempt=a", "", "", "", 428},
		{"limit=100&attempt=b", version, "", "", 400},
		{"limit=100&before=x&before=y", version, "", "", 400},
		{"before=other", version, "", "", 400},
		{"attempt=ax&attempt=ay", version, "", "", 400},
		{"attempt=abc%2Fxyz", version, "", "", 400},
		{"attempt=" + strings.Repeat("x", 129), version, "", "", 400},
		{"limit=100&before=", version, "", "", 400},
		{"limit=101", version, "", "", 400},
		{"limit=100&user=foreign", version, "", "", 400},
	} {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/runs?"+tc.query, nil)
			res := httptest.NewRecorder()
			before, attempt, ok := scheduleHistoryQuery(res, req, tc.tag)
			if res.Code != tc.code || ok != (tc.code == 200) || before != tc.before || attempt != tc.attempt {
				t.Fatalf("got %d before=%q attempt=%q ok=%v", res.Code, before, attempt, ok)
			}
		})
	}
}
