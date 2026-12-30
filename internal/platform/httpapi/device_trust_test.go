package api

import "testing"

func TestIsAllowedUnconfirmedPath(t *testing.T) {
	allowed := []string{
		"/v1/logout",
		"/logout",
		"/v1/auth/refresh",
		"/auth/refresh",
		"/v1/me/device-confirmations/current",
		"/v1/me/recovery",
		"/v1/me/recovery/rec_abc123/complete",
		"/v1/me/recovery/rec_abc123/cancel",
	}
	for _, path := range allowed {
		if !IsAllowedUnconfirmedPath(path) {
			t.Errorf("IsAllowedUnconfirmedPath(%q) = false, want true", path)
		}
	}

	blocked := []string{
		"/v1/me",
		"/v1/me/password",
		"/v1/me/devices",
		"/v1/me/devices/confirmations",
		"/v1/me/devices/confirmations/dc_123/confirm",
		"/v1/me/recovery/../spaces",
		"/v1/me/bots",
		"/v1/me/memory/files",
		"/v1/spaces",
		"/v1/me/second-factor",
	}
	for _, path := range blocked {
		if IsAllowedUnconfirmedPath(path) {
			t.Errorf("IsAllowedUnconfirmedPath(%q) = true, want false", path)
		}
	}

	if !IsAllowedUnconfirmedPath("/v1/me/device-confirmations/current") {
		t.Error("expected an unconfirmed device to be able to ask for confirmation")
	}
	if IsAllowedUnconfirmedPath("/v1/me/devices/confirmations") {
		t.Error("expected GET /v1/me/devices/confirmations to be blocked for unconfirmed device")
	}
	if IsAllowedUnconfirmedPath("/v1/me/recovery/../me/password") {
		t.Error("expected path-traversal bypass to be blocked for unconfirmed device")
	}
}
