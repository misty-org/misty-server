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

func TestOperatorSetsCoreAndCallLimits(t *testing.T) {
	handler := operatorServer(t)
	id := operatorAccountID(t, handler, "core-limits@example.com", `{"core_allowance_cents":500,"core_models":"full","call_seconds":7200,"call_video_height":720}`)
	rec, body := call(t, handler, http.MethodGet, "/operator/v1/accounts/"+id, operatorToken, "")
	if rec.Code != http.StatusOK || accountField(body, "limits", "core_allowance_cents") != float64(500) || accountField(body, "limits", "core_models") != "full" ||
		accountField(body, "limits", "call_seconds") != float64(7200) || accountField(body, "limits", "call_video_height") != float64(720) {
		t.Fatalf("account = %d %v", rec.Code, body["account"])
	}
	if accountField(body, "usage", "core_spent_cents") != float64(0) || accountField(body, "usage", "core_allowance_left_cents") != float64(500) ||
		accountField(body, "usage", "core_credit_cents") != float64(0) || accountField(body, "usage", "call_seconds") != float64(0) {
		t.Fatalf("usage = %v", accountField(body, "usage"))
	}
	rec, body = call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, `{"limits":{"core_models":"free","call_video_height":null}}`)
	if rec.Code != http.StatusOK || accountField(body, "limits", "core_models") != "free" || accountField(body, "limits", "call_video_height") != nil ||
		accountField(body, "limits", "core_allowance_cents") != float64(500) || accountField(body, "limits", "call_seconds") != float64(7200) {
		t.Fatalf("patch = %d %v", rec.Code, body["account"])
	}
	rec, body = call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, `{"limits":{"core_allowance_cents":null}}`)
	if rec.Code != http.StatusOK || accountField(body, "limits", "core_allowance_cents") != nil || accountField(body, "usage", "core_allowance_left_cents") != nil {
		t.Fatalf("unlimited Core = %d %v", rec.Code, body["account"])
	}
	for _, bad := range []string{`{"limits":{"core_models":"paid"}}`, `{"limits":{"call_video_height":0}}`, `{"limits":{"core_minutes":5}}`} {
		if rec, body := call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, bad); rec.Code != http.StatusBadRequest || body["code"] != "invalid_request" {
			t.Fatalf("%s = %d %v", bad, rec.Code, body)
		}
	}
	_, body = call(t, handler, http.MethodPatch, "/operator/v1/accounts/"+id, operatorToken, `{"limits":{"core_minutes":5}}`)
	if message, _ := body["message"].(string); !strings.Contains(message, "call_video_height") {
		t.Fatalf("unknown limit message = %v", body)
	}
}

func TestOperatorCoreCreditsAreIdempotentByID(t *testing.T) {
	handler := operatorServer(t)
	id := operatorAccountID(t, handler, "core-credits@example.com", `{"core_allowance_cents":0}`)
	path := "/operator/v1/accounts/" + id + "/core-credits"
	rec, body := call(t, handler, http.MethodPost, path, operatorToken, `{"id":"pi_123","cents":1000}`)
	if rec.Code != http.StatusOK || accountField(body, "usage", "core_credit_cents") != float64(1000) {
		t.Fatalf("top-up = %d %v", rec.Code, body)
	}
	rec, body = call(t, handler, http.MethodPost, path, operatorToken, `{"id":"pi_123","cents":1000}`)
	if rec.Code != http.StatusOK || accountField(body, "usage", "core_credit_cents") != float64(1000) {
		t.Fatalf("the same top-up again = %d %v", rec.Code, body)
	}
	if rec, body := call(t, handler, http.MethodPost, path, operatorToken, `{"id":"pi_123","cents":2000}`); rec.Code != http.StatusConflict || body["code"] != "core_credit_conflict" {
		t.Fatalf("same id, other cents = %d %v", rec.Code, body)
	}
	if rec, body := call(t, handler, http.MethodPost, "/operator/v1/accounts/missing/core-credits", operatorToken, `{"id":"pi_9","cents":100}`); rec.Code != http.StatusNotFound || body["code"] != "account_not_found" {
		t.Fatalf("unknown account = %d %v", rec.Code, body)
	}
	for _, bad := range []string{`{"id":"","cents":100}`, `{"id":"` + strings.Repeat("x", 129) + `","cents":100}`, `{"id":"pi_1","cents":0}`,
		`{"id":"pi_1","cents":-5}`, `{"id":"pi_1","cents":1.5}`, `{"id":"pi_1"}`} {
		if rec, body := call(t, handler, http.MethodPost, path, operatorToken, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %v", bad, rec.Code, body)
		}
	}
	rec, body = call(t, handler, http.MethodGet, "/operator/v1/accounts/"+id+"/usage", operatorToken, "")
	usage, _ := body["usage"].(map[string]any)
	if rec.Code != http.StatusOK || usage["core_credit_cents"] != float64(1000) || usage["core_spent_cents"] != float64(0) ||
		usage["core_allowance_left_cents"] != float64(0) || usage["call_seconds"] != float64(0) || usage["period_start"] == nil {
		t.Fatalf("usage = %d %v", rec.Code, body)
	}
	if rec, body := call(t, handler, http.MethodGet, "/operator/v1/accounts/missing/usage", operatorToken, ""); rec.Code != http.StatusNotFound || body["code"] != "account_not_found" {
		t.Fatalf("unknown account usage = %d %v", rec.Code, body)
	}
	if rec, _ := call(t, handler, http.MethodPost, path, "", `{"id":"pi_5","cents":100}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without the operator token = %d", rec.Code)
	}
}
