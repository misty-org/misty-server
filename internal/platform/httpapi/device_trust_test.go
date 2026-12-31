package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllowedUnconfirmed(t *testing.T) {
	const get, post, put, patch, del = http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete
	allowed := [][2]string{
		{post, "/v1/logout"}, {post, "/logout"}, {post, "/v1/auth/refresh"},
		{get, "/v1/me/device-confirmations/current"}, {post, "/v1/me/device-confirmations/current"},
		{post, "/v1/me/recovery"}, {post, "/v1/me/recovery/rec_abc123/complete"},
		{get, "/v1/me"}, {get, "/v1/spaces"}, {post, "/v1/spaces"}, {get, "/v1/spaces/s1"},
		{get, "/v1/spaces/s1/conversations"}, {post, "/v1/spaces/s1/conversations/c1/messages"},
		{put, "/v1/spaces/s1/messages/m1/reactions/%F0%9F%91%8D"},
		{patch, "/v1/spaces/s1/tasks/t1"}, {get, "/v1/spaces/s1/artifacts/a1/content"},
		{post, "/v1/realtime/tickets"}, {get, "/v1/search"},
	}
	for _, ask := range allowed {
		if !AllowedUnconfirmed(httptest.NewRequest(ask[0], ask[1], nil)) {
			t.Errorf("%s %s is refused, want allowed", ask[0], ask[1])
		}
	}

	blocked := [][2]string{
		// Computers, agents and what they know.
		{get, "/v1/me/devices"}, {get, "/v1/me/devices/confirmations"}, {post, "/v1/me/devices/confirmations/dc_123/confirm"},
		{post, "/v1/me/devices/d1/revoke"}, {get, "/v1/me/bots"}, {get, "/v1/me/waiting"}, {post, "/v1/me/runs"},
		{post, "/v1/me/queued-messages"}, {get, "/v1/me/agent-sessions"}, {get, "/v1/me/memory-files"}, {get, "/v1/me/drafts"},
		{get, "/v1/spaces/s1/shared-workspaces"}, {get, "/v1/spaces/s1/team-env/skills"},
		{get, "/v1/spaces/s1/permission-documents"}, {get, "/v1/spaces/s1/memory-graph"},
		{post, "/v1/spaces/s1/messages/m1/bot-mentions"}, {get, "/v1/spaces/s1/projects/p1/workflows"},
		// How the account is protected.
		{put, "/v1/me/password"}, {post, "/v1/me/second-factor"}, {post, "/v1/me/export"}, {post, "/v1/me/deletion"},
		{get, "/v1/me/sessions"}, {del, "/v1/me/sessions/x"}, {post, "/v1/auth/device/approve"}, {post, "/v1/auth/device/pair"},
		{get, "/v1/auth/device/lookup"}, {put, "/v1/me/sessions/current/push"},
		// Who is in a Space, and removing much at once.
		{del, "/v1/spaces/s1"}, {post, "/v1/spaces/s1/transfer"}, {post, "/v1/spaces/s1/invite-links"},
		{put, "/v1/spaces/s1/members/u1/roles"}, {del, "/v1/spaces/s1/members/u1"}, {put, "/v1/spaces/s1/security"},
		{put, "/v1/spaces/s1/conversations/c1/overwrites"}, {post, "/v1/spaces/s1/messages/bulk-delete"},
		// Paths that could be read in two ways, and routes nobody listed.
		{get, "/v1/me/recovery/../devices"}, {get, "/v1/spaces/s1/messages/../team-env"}, {get, "/v1/spaces/s1%2Fmessages/team-env"},
		{get, "/v1/me/something-new"}, {get, "/v1/spaces/s1/something-new"},
	}
	for _, ask := range blocked {
		if AllowedUnconfirmed(httptest.NewRequest(ask[0], ask[1], nil)) {
			t.Errorf("%s %s is allowed, want refused", ask[0], ask[1])
		}
	}
}

func TestWhatAnUnconfirmedDeviceHears(t *testing.T) {
	heard := []string{
		`{"type":"event","event":{"type":"message.created"}}`, `{"type":"typing"}`, `{"type":"control","action":"library.changed"}`,
		`{"type":"host.answer","request_id":"r"}`,
	}
	for _, frame := range heard {
		if !forUnconfirmed([]byte(frame)) {
			t.Errorf("%s is held back", frame)
		}
	}
	kept := []string{
		`{"type":"event","event":{"type":"shared_workspace.changed"}}`, `{"type":"event"}`, `{"type":"device.presence"}`,
		`{"type":"host.request"}`, `{"type":"host.stream"}`, `{"type":"control","action":"personal_agent.changed"}`, `not json`,
	}
	for _, frame := range kept {
		if forUnconfirmed([]byte(frame)) {
			t.Errorf("%s is passed on", frame)
		}
	}
}
