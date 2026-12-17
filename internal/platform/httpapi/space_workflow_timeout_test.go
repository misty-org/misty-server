package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestWorkflowTimeoutHTTPDecode(t *testing.T) {
	for _, field := range []string{
		`"timeout_ms":null`, `"timeout_ms":0`, `"timeout_ms":-1000`, `"timeout_ms":999`, `"timeout_ms":86400001`,
		`"timeout_ms":1e3`, `"timeout_ms":1000.1`, `"timeout_ms":"1000"`, `"timeout_ms":"1 minute"`, `"timeout_ms":true`,
		`"timeout_ms":[]`, `"timeout_ms":{}`, `"timeout_ms":1000,"timeout_ms":5000`, `"timeout":1000`, `"workflow_timeout_ms":1000`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"steps":[{"message":"private input",`+field+`}]}`))
		w := httptest.NewRecorder()
		var input db.SpaceWorkflowRunInput
		if err := decodeJSON(w, req, &input); err == nil || w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "private input") {
			t.Fatalf("malformed timeout %s", field)
		}
	}
	for _, field := range []string{`"timeout_ms":1000`, `"timeout_ms":86400000`, `"needs_review":true`} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"steps":[{"message":"review",`+field+`}]}`))
		var input db.SpaceWorkflowRunInput
		if err := decodeJSON(httptest.NewRecorder(), req, &input); err != nil {
			t.Fatalf("rejected %s: %v", field, err)
		}
	}
}
