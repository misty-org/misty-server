package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func signInPhone(t *testing.T, s *apitest.Server, person *apitest.Person, platform string) *apitest.Person {
	t.Helper()
	device := s.Anonymous()
	signedIn := device.Do(http.MethodPost, "/v1/login", map[string]string{"email": person.Email, "password": apitest.Password},
		apitest.Header{"Origin": "", "X-Misty-Token-Transport": "bearer", "X-Misty-Platform": platform, "X-Misty-App-Version": "0.2.0",
			"X-Misty-Device-Name": "Phone"}).Want(http.StatusOK)
	device.ID, device.Email = person.ID, person.Email
	device.Token = signedIn.Header().Get("X-Misty-Access-Token")
	if device.Token == "" {
		t.Fatalf("no tokens: %v", signedIn.Header())
	}
	return device
}

func pushTargets(t *testing.T, s *apitest.Server, userID string) int {
	t.Helper()
	var n int
	if err := s.Database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT count(*) FROM session_push_targets WHERE user_id=$1`, userID).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPhonesRegisterPushForTheirOwnSessionOnly(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	iphone := signInPhone(t, s, ana, "ios")
	android := signInPhone(t, s, ana, "android")
	desktop := signInWithKey(t, s, ana)
	token := strings.Repeat("0f", 32)

	desktop.Do(http.MethodPut, "/v1/me/sessions/current/push", map[string]string{"kind": "apns", "environment": "sandbox", "token": token}).
		Want(http.StatusForbidden)
	s.Anonymous().Do(http.MethodPut, "/v1/me/sessions/current/push", map[string]string{"kind": "apns", "environment": "sandbox", "token": token}).
		Want(http.StatusUnauthorized)
	iphone.Do(http.MethodPut, "/v1/me/sessions/current/push", map[string]string{"kind": "apns", "environment": "sandbox", "token": token}).
		Want(http.StatusNoContent)
	iphone.Do(http.MethodPut, "/v1/me/sessions/current/push", map[string]string{"kind": "apns", "environment": "sandbox", "token": token, "text": "hi"}).
		Want(http.StatusBadRequest)
	iphone.Do(http.MethodPut, "/v1/me/sessions/current/push", map[string]string{"kind": "apns_activity", "environment": "sandbox", "token": token}).
		Want(http.StatusBadRequest)
	iphone.Do(http.MethodPut, "/v1/me/sessions/current/push/activities/thr_1", map[string]string{"environment": "sandbox", "token": token}).
		Want(http.StatusNoContent)

	keys := map[string]string{"kind": "webpush", "p256dh": "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4",
		"auth": base64.RawURLEncoding.EncodeToString(make([]byte, 16))}
	for _, endpoint := range []string{"http://ntfy.example.com/up", "https://127.0.0.1/up", "https://169.254.169.254/latest", "https://router.local/up"} {
		keys["endpoint"] = endpoint
		android.Do(http.MethodPut, "/v1/me/sessions/current/push", keys).Want(http.StatusBadRequest)
	}
	keys["endpoint"] = "https://ntfy.example.com/upAbc"
	android.Do(http.MethodPut, "/v1/me/sessions/current/push", keys).Want(http.StatusNoContent)
	iphone.Do(http.MethodPut, "/v1/me/sessions/current/push", keys).Want(http.StatusBadRequest)
	if n := pushTargets(t, s, ana.ID); n != 3 {
		t.Fatalf("%d push targets", n)
	}

	android.Do(http.MethodPut, "/v1/me/sessions/current/push/filter", map[string]any{"spaces": "all", "muted": []string{"spc_1"}}).
		Want(http.StatusNoContent)
	android.Do(http.MethodPut, "/v1/me/sessions/current/push/filter", map[string]any{"spaces": "loud", "muted": []string{}}).
		Want(http.StatusBadRequest)
	if filter, found, err := s.Database.SessionPushFilter(context.Background(), ""); err != nil || found || filter.Spaces != "mentions" {
		t.Fatalf("no session has a filter: %+v %v %v", filter, found, err)
	}

	iphone.Do(http.MethodDelete, "/v1/me/sessions/current/push/activities/thr_1", nil).Want(http.StatusNoContent)
	android.Do(http.MethodDelete, "/v1/me/sessions/current/push", nil).Want(http.StatusNoContent)
	if n := pushTargets(t, s, ana.ID); n != 1 {
		t.Fatalf("%d push targets after removing two", n)
	}

	var sessions struct {
		Sessions []db.AccountSession `json:"sessions"`
	}
	iphone.Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusOK).Decode(&sessions)
	for _, session := range sessions.Sessions {
		if session.Current {
			desktop.Do(http.MethodDelete, "/v1/me/sessions/"+session.ID, nil).Want(http.StatusNoContent)
		}
	}
	if n := pushTargets(t, s, ana.ID); n != 0 {
		t.Fatalf("a signed-out phone kept %d push targets", n)
	}
}

func TestTheVAPIDKeyIsPublic(t *testing.T) {
	s := apitest.Start(t)
	response := s.Anonymous().Do(http.MethodGet, "/v1/push/vapid", nil).Want(http.StatusOK)
	var body struct {
		Key string `json:"key"`
	}
	response.Decode(&body)
	raw, err := base64.RawURLEncoding.DecodeString(body.Key)
	if err != nil || len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("key %q %v", body.Key, err)
	}
	if !strings.Contains(response.Header().Get("Cache-Control"), "public") {
		t.Fatalf("cache %q", response.Header().Get("Cache-Control"))
	}
}
