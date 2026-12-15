package api

import (
	"context"
	"encoding/base64"
)

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/test/testkit"

	. "github.com/misty-org/misty-server/internal/platform/httpapi"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

var conversationTestKeys sync.Map

func newConversationTestBearerToken(t *testing.T, database *db.Database, userID string) string {
	t.Helper()
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	key := testkit.NewProofKey()
	token, err := signer.Mint(userID, uniqueTestEmail("session"), "access", key.Thumbprint(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	conversationTestKeys.Store(token, key)
	return token

}

func performConversationRequest(t *testing.T, router *chi.Mux, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var payload strings.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		payload = *strings.NewReader(string(encoded))
	}
	req := httptest.NewRequest(method, path, &payload)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if signer, err := security.SessionSignerFromEnv(); err == nil {
		if _, err := signer.Verify(token, "access"); err == nil {
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
			if key, ok := conversationTestKeys.Load(token); ok {
				req.Header.Set("DPoP", key.(*testkit.ProofKey).Proof(method, path, ""))
			}
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	} else {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	accounts.SessionMiddleware(router).ServeHTTP(rec, req)
	return rec
}

func newConversationTestRouter(t *testing.T, spaces *SpacesService) *chi.Mux {
	t.Helper()
	router := chi.NewRouter()
	router.MethodFunc(http.MethodGet, "/spaces/{spaceID}/conversations", spaces.Conversations())
	router.MethodFunc(http.MethodPost, "/spaces/{spaceID}/conversations", spaces.Conversations())
	router.MethodFunc(http.MethodPatch, "/spaces/{spaceID}/conversations/{conversationID}", spaces.Conversation())
	router.MethodFunc(http.MethodGet, "/spaces/{spaceID}/conversations/{conversationID}/messages", spaces.ConversationMessages())
	return router
}

func TestConversationHTTPAccessControl(t *testing.T) {
	database := openPresenceTestDatabase(t)
	ctx := context.Background()

	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	spaces, err := NewSpacesService(database, key)
	if err != nil {
		t.Fatalf("NewSpacesService() error = %v", err)
	}
	router := newConversationTestRouter(t, spaces)

	owner, err := database.CreateUser(uniqueTestEmail("owner"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(owner) error = %v", err)
	}
	member, err := database.CreateUser(uniqueTestEmail("member"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(member) error = %v", err)
	}
	spacemate, err := database.CreateUser(uniqueTestEmail("spacemate"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(spacemate) error = %v", err)
	}
	outsider, err := database.CreateUser(uniqueTestEmail("outsider"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(outsider) error = %v", err)
	}

	space, err := database.TestingCreateSpace(ctx, owner.ID, "Conversations")
	if err != nil {
		t.Fatalf("CreateSpace(owner) error = %v", err)
	}

	for _, invited := range []*db.User{member, spacemate} {
		invite, inviteErr := database.TestingInviteToSpace(ctx, owner.ID, space.ID, invited.Email)
		if inviteErr != nil {
			t.Fatalf("InviteToSpace(%s) error = %v", invited.Email, inviteErr)
		}
		if _, inviteErr = database.RespondToSpaceInvite(ctx, invited.ID, invite.ID, true); inviteErr != nil {
			t.Fatalf("RespondToSpaceInvite(%s) error = %v", invited.Email, inviteErr)
		}
	}

	ownerToken := newConversationTestBearerToken(t, database, owner.ID)
	memberToken := newConversationTestBearerToken(t, database, member.ID)
	spacemateToken := newConversationTestBearerToken(t, database, spacemate.ID)
	outsiderToken := newConversationTestBearerToken(t, database, outsider.ID)

	listPath := "/spaces/" + space.ID + "/conversations"

	rec := performConversationRequest(t, router, http.MethodGet, listPath, memberToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET conversations (member) status = %d, body = %s", rec.Code, rec.Body)
	}
	rec = performConversationRequest(t, router, http.MethodGet, listPath, outsiderToken, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET conversations (outsider) status = %d, body = %s, want 403", rec.Code, rec.Body)
	}

	editBody := map[string]any{"title": "Hijacked"}
	rec = performConversationRequest(t, router, http.MethodPost, listPath, memberToken, map[string]any{"title": "Launch crew"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST group chat (member) status = %d, body = %s, want 403", rec.Code, rec.Body)
	}

	rec = performConversationRequest(t, router, http.MethodPost, listPath, ownerToken, map[string]any{"title": "Launch crew"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST group chat status = %d, body = %s", rec.Code, rec.Body)
	}
	var group db.SpaceConversation
	if err := json.Unmarshal(rec.Body.Bytes(), &group); err != nil || group.Kind != "text" || !group.VisibleToSpace || len(group.Participants) != 3 {
		t.Fatalf("group chat = %#v, %v", group, err)
	}
	groupMessages := "/spaces/" + space.ID + "/conversations/" + group.ID + "/messages"
	for _, token := range []string{ownerToken, memberToken, spacemateToken} {
		rec = performConversationRequest(t, router, http.MethodGet, groupMessages, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET group chat messages status = %d, body = %s", rec.Code, rec.Body)
		}
	}
	rec = performConversationRequest(t, router, http.MethodGet, groupMessages, outsiderToken, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET group chat messages (outsider) status = %d, want 403", rec.Code)
	}
	invite, err := database.TestingInviteToSpace(ctx, owner.ID, space.ID, outsider.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, outsider.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	rec = performConversationRequest(t, router, http.MethodGet, groupMessages, outsiderToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET group chat messages (after joining) status = %d, body = %s", rec.Code, rec.Body)
	}
	joined, err := database.SpaceConversations(ctx, outsider.ID, space.ID)
	if err != nil || len(joined) != 2 ||
		!(joined[0].ID == group.ID && joined[1].IsOrchestrator || joined[1].ID == group.ID && joined[0].IsOrchestrator) {
		t.Fatalf("someone who joined later sees %#v, %v, want the group chat and main", joined, err)
	}

	rec = performConversationRequest(t, router, http.MethodPatch, "/spaces/"+space.ID+"/conversations/"+group.ID, memberToken, editBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("PATCH group chat (member) status = %d, body = %s, want 403", rec.Code, rec.Body)
	}
	rec = performConversationRequest(t, router, http.MethodPatch, "/spaces/"+space.ID+"/conversations/"+group.ID, ownerToken, map[string]any{"title": "Launch crew v2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH group chat (owner) status = %d, body = %s", rec.Code, rec.Body)
	}
}
