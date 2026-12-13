package api

import (
	"net/http"
	"strings"
	"testing"
)

func operatorAccountID(t *testing.T, handler http.Handler, email, limits string) string {
	t.Helper()
	rec, body := call(t, handler, http.MethodPost, "/operator/v1/accounts", operatorToken, `{"email":"`+email+`","limits":`+limits+`}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %v", rec.Code, body)
	}
	id, _ := accountField(body, "id").(string)
	return id
}

func TestOperatorSetsCallLimits(t *testing.T) {
	handler := operatorServer(t)
	id := operatorAccountID(t, handler, "call-limits@example.com", `{"call_seconds":7200,"call_video_height":720}`)
	rec, body := call(t, handler, http.MethodGet, "/operator/v1/accounts/"+id, operatorToken, "")
	if rec.Code != http.StatusOK || accountField(body, "limits", "call_seconds") != float64(7200) || accountField(body, "limits", "call_video_height") != float64(720) ||
		accountField(body, "usage", "call_seconds") != float64(0) {
		t.Fatalf("account = %d %v", rec.Code, body["account"])
	}
	rec, body = call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, `{"limits":{"call_video_height":null}}`)
	if rec.Code != http.StatusOK || accountField(body, "limits", "call_video_height") != nil || accountField(body, "limits", "call_seconds") != float64(7200) {
		t.Fatalf("patch = %d %v", rec.Code, body["account"])
	}
	for _, bad := range []string{`{"limits":{"call_video_height":0}}`, `{"limits":{"core_minutes":5}}`} {
		if rec, body := call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, bad); rec.Code != http.StatusBadRequest || body["code"] != "invalid_request" {
			t.Fatalf("%s = %d %v", bad, rec.Code, body)
		}
	}
	_, body = call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, `{"limits":{"core_minutes":5}}`)
	if message, _ := body["message"].(string); !strings.Contains(message, "call_video_height") {
		t.Fatalf("unknown limit message = %v", body)
	}
}
