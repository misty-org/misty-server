package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

type turnPage struct {
	Turns []struct {
		ID       string          `json:"id"`
		State    string          `json:"state"`
		Document json.RawMessage `json:"document"`
		Change   int64           `json:"change"`
	} `json:"turns"`
	HasMore bool `json:"has_more"`
}

func (p turnPage) ids() string {
	ids := []string{}
	for _, turn := range p.Turns {
		ids = append(ids, turn.ID)
	}
	return strings.Join(ids, " ")
}

func TestOwnerAgentTurns(t *testing.T) {
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUserWithUsername("turn_owner", "turn_owner@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	other, err := database.CreateUserWithUsername("turn_other", "turn_other@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	owner, stranger := mintBoundSession(t, database, user.ID), mintBoundSession(t, database, other.ID)
	router := chi.NewRouter()
	router.Use(accounts.SessionMiddleware)
	router.Get("/v1/me/agent-sessions/{sessionID}/turns", ListOwnerAgentTurns(database))
	router.Put("/v1/me/agent-sessions/{sessionID}/turns", PutOwnerAgentTurns(database))

	const path = "/v1/me/agent-sessions/workspace:w1:pty-1/turns"
	started := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	turn := func(n int, state, text string) map[string]any {
		return map[string]any{
			"id": fmt.Sprintf("run_%02d", n), "state": state, "document": map[string]any{"text": text},
			"started_at": started.Add(time.Duration(n) * time.Minute),
		}
	}
	put := func(turns ...map[string]any) map[string]any { return map[string]any{"turns": turns} }
	read := func(query string) turnPage {
		t.Helper()
		rec := doOwnerJSON(t, router, owner, "", http.MethodGet, path+query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d (%s)", query, rec.Code, rec.Body.String())
		}
		var page turnPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}

	if rec := doOwnerJSON(t, router, owner, "", http.MethodPut, path, put(turn(1, "running", "hi"))); rec.Code != http.StatusNotFound {
		t.Fatalf("a turn of a conversation that does not exist = %d", rec.Code)
	}
	if _, err := database.UpsertOwnerAgentSession(t.Context(), user.ID, db.PutOwnerAgentSessionInput{
		ID: "workspace:w1:pty-1", WorkspaceID: "w1", DeviceID: "dev_1", EngineID: "claude", Title: "Fix the tests",
	}); err != nil {
		t.Fatal(err)
	}
	if page := read(""); len(page.Turns) != 0 || page.HasMore {
		t.Fatalf("a new conversation has %+v", page)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, unsubscribe, err := database.SubscribeAccountEvents(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	for first := 1; first <= 31; first += 16 {
		batch := []map[string]any{}
		for n := first; n < first+16 && n <= 32; n++ {
			batch = append(batch, turn(n, "completed", "done"))
		}
		if rec := doOwnerJSON(t, router, owner, "", http.MethodPut, path, put(batch...)); rec.Code != http.StatusNoContent {
			t.Fatalf("PUT = %d (%s)", rec.Code, rec.Body.String())
		}
	}
	deadline := time.After(10 * time.Second)
	for heard := false; !heard; {
		select {
		case event := <-events:
			heard = event.Topic == db.AccountTopicConversation && event.ID == "workspace:w1:pty-1"
		case <-deadline:
			t.Fatal("the owner's other devices were not told")
		}
	}

	page := read("")
	if len(page.Turns) != 30 || !page.HasMore || page.Turns[0].ID != "run_03" || page.Turns[29].ID != "run_32" {
		t.Fatalf("newest page = %s, more %v", page.ids(), page.HasMore)
	}
	if older := read("?before=run_03"); older.ids() != "run_01 run_02" || older.HasMore {
		t.Fatalf("older page = %s, more %v", older.ids(), older.HasMore)
	}

	seen := page.Turns[29].Change
	if rec := doOwnerJSON(t, router, owner, "", http.MethodPut, path, put(turn(2, "failed", "again"))); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT = %d (%s)", rec.Code, rec.Body.String())
	}
	changed := read(fmt.Sprintf("?after=%d", seen))
	if changed.ids() != "run_02" || changed.Turns[0].State != "failed" || !strings.Contains(string(changed.Turns[0].Document), "again") {
		t.Fatalf("changes = %+v", changed)
	}

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		var body any
		if method == http.MethodPut {
			body = put(turn(1, "completed", "mine now"))
		}
		if rec := doOwnerJSON(t, router, stranger, "", method, path, body); rec.Code != http.StatusNotFound {
			t.Fatalf("someone else's %s = %d", method, rec.Code)
		}
	}
	for name, body := range map[string]map[string]any{
		"no turns":     put(),
		"wrong state":  put(turn(1, "paused", "x")),
		"not a record": put(map[string]any{"id": "run_01", "state": "completed", "document": "text", "started_at": started}),
		"too large":    put(turn(1, "completed", strings.Repeat("x", db.MaxOwnerAgentTurnBytes))),
		"no start":     put(map[string]any{"id": "run_01", "state": "completed", "document": map[string]any{}}),
	} {
		if rec := doOwnerJSON(t, router, owner, "", http.MethodPut, path, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d (%s)", name, rec.Code, rec.Body.String())
		}
	}

	export, err := database.AccountPortableExport(t.Context(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Conversations) != 1 || export.Conversations[0].Title != "Fix the tests" || len(export.Conversations[0].Turns) != 32 {
		t.Fatalf("export has %d conversations", len(export.Conversations))
	}
	if err := database.DeleteOwnerAgentSession(t.Context(), user.ID, "workspace:w1:pty-1"); err != nil {
		t.Fatal(err)
	}
	if rec := doOwnerJSON(t, router, owner, "", http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("a deleted conversation = %d", rec.Code)
	}
}
