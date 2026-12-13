package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func TestSpaceVoiceRefusesBeforeItEverReachesElevenLabs(t *testing.T) {
	database := openPresenceTestDatabase(t)
	ctx := context.Background()
	spaces, err := NewSpacesService(database, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	inCall := false
	spaces.GateVoiceOnCall(func(string, string) bool { return inCall })
	router := chi.NewRouter()
	router.Put("/spaces/{spaceID}/core/voice-key", spaces.SpaceVoiceKey())
	router.Post("/spaces/{spaceID}/core/voice-token", spaces.SpaceVoiceToken())

	owner, err := database.CreateUser(uniqueTestEmail("voice-owner"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := database.CreateUser(uniqueTestEmail("voice-outsider"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	space, err := database.TestingCreateSpace(ctx, owner.ID, "Voice")
	if err != nil {
		t.Fatal(err)
	}
	ownerToken := newConversationTestBearerToken(t, database, owner.ID)
	outsiderToken := newConversationTestBearerToken(t, database, outsider.ID)
	key := "/spaces/" + space.ID + "/core/voice-key"
	token := "/spaces/" + space.ID + "/core/voice-token"
	expect := func(name, method, path, bearer string, body any, status int, code string) {
		t.Helper()
		got := performConversationRequest(t, router, method, path, bearer, body)
		if got.Code != status || !strings.Contains(got.Body.String(), code) {
			t.Fatalf("%s = %d %s, want %d %s", name, got.Code, got.Body.String(), status, code)
		}
	}
	scribe := map[string]string{"kind": "realtime_scribe"}

	expect("an empty key", http.MethodPut, key, ownerToken, map[string]string{"key": " "}, http.StatusBadRequest, "invalid_request")
	expect("a stranger's key", http.MethodPut, key, outsiderToken, map[string]string{"key": "sk_x"}, http.StatusForbidden, "forbidden")
	expect("an unknown kind", http.MethodPost, token, ownerToken, map[string]string{"kind": "other"}, http.StatusBadRequest, "invalid_request")
	expect("outside a call", http.MethodPost, token, ownerToken, scribe, http.StatusForbidden, "voice_not_in_call")
	inCall = true
	expect("no key", http.MethodPost, token, ownerToken, scribe, http.StatusConflict, "voice_key_missing")
	if err := database.SetSpaceVoiceKey(ctx, owner.ID, space.ID, "sk_test"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Conn.ExecContext(ctx, `UPDATE space_orchestrators SET voice_turns_per_day=0 WHERE space_id=$1`, space.ID); err != nil {
		t.Fatal(err)
	}
	expect("past the limit", http.MethodPost, token, ownerToken, scribe, http.StatusTooManyRequests, "voice_limit_reached")
}
