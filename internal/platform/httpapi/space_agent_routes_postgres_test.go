package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

type spaceRouteFixture struct {
	t        *testing.T
	database *db.Database
	router   *chi.Mux
	space    *db.Space
	owner    string
	member   string
	other    string
	stranger string
}

func newSpaceRouteFixture(t *testing.T) *spaceRouteFixture {
	t.Helper()
	if os.Getenv("TEST_DB_NAME") == "" {
		t.Skip("requires a test database")
	}
	database := testkit.OpenDatabase(t)
	if os.Getenv("MISTY_TEST_HOST_BIN") != "" {
		dsn := testkit.DatabaseDSN(t, os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD"))
		conn, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		var restricted bool
		if err := conn.QueryRowContext(t.Context(), `SELECT NOT (rolsuper OR rolbypassrls) FROM pg_roles WHERE rolname=current_user`).Scan(&restricted); err != nil || !restricted {
			t.Fatalf("host fixture requires a restricted application role: %v", err)
		}
		database = &db.Database{Conn: conn, DSN: dsn}
	}
	ctx := t.Context()
	user := func(name string) string {
		created, err := database.CreateUser(name+"@example.test", "password123")
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	f := &spaceRouteFixture{t: t, database: database, owner: user("owner"), member: user("member"), other: user("other"), stranger: user("stranger")}
	space, err := database.TestingCreateSpace(ctx, f.owner, "Work")
	if err != nil {
		t.Fatal(err)
	}
	f.space = space
	if err := database.SpaceTx(ctx, func(tx *sql.Tx) error {
		for _, id := range []string{f.member, f.other} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, space.ID, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	service := &SpacesService{database: database}
	f.router = chi.NewRouter()
	f.router.Use(accounts.SessionMiddleware)
	f.router.Get("/search", service.Search())
	f.router.Get("/spaces/{spaceID}/messages/search", service.SearchMessages())
	return f
}

func (f *spaceRouteFixture) do(userID, method, path string, body any, headers ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	var payload io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		payload = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, path, payload)
	if userID != "" {
		signer, err := security.SessionSignerFromEnv()
		if err != nil {
			f.t.Fatal(err)
		}
		key := testkit.NewProofKey()
		token, err := signer.Mint(userID, "person@example.test", "access", key.Thumbprint(), time.Now().Add(time.Minute))
		if err != nil {
			f.t.Fatal(err)
		}
		request.Header.Set("Authorization", "DPoP "+token)
		request.Header.Set("DPoP", key.Proof(method, path, token))
	}
	for index := 0; index+1 < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])
	}
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func (f *spaceRouteFixture) ids(recorder *httptest.ResponseRecorder, field string) []string {
	f.t.Helper()
	if recorder.Code != http.StatusOK {
		f.t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		f.t.Fatal(err)
	}
	var items []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body[field], &items); err != nil {
		f.t.Fatal(err)
	}
	ids := []string{}
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func sameIDs(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, id := range want {
		found := false
		for _, candidate := range got {
			found = found || candidate == id
		}
		if !found {
			return false
		}
	}
	return true
}

func TestSpaceSearchRoutesShowOnlyWhatThePersonCanSeePostgres(t *testing.T) {
	f := newSpaceRouteFixture(t)
	ctx := t.Context()
	note := func(creator, title, body string) string {
		created, err := f.database.TestingSeedNote(ctx, creator, f.space.ID, title,
			db.SpaceResourceAudience{Kind: db.SpaceAudienceSpace}, body, db.VisibilityPublic)
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	public := note(f.owner, "Launch plan", "The budget review is on Friday")
	titled := note(f.member, "Budget ideas", "Nothing else here")
	secret := note(f.owner, "Private thoughts", "budget worries")
	note(f.owner, "Unrelated", "Lunch menu")
	if err := f.database.SetSpaceItemVisibility(ctx, f.owner, f.space.ID, "note", secret, db.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	send := func(sender, conversationID, text string) string {
		content := []db.MessageSpan{{Type: "text", Text: text}}
		if conversationID == "" {
			message, _, err := f.database.TestingCreateSpaceMessage(ctx, sender, f.space.ID, content, nil)
			if err != nil {
				t.Fatal(err)
			}
			return message.ID
		}
		message, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(ctx, sender, f.space.ID, conversationID, content, nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return message.ID
	}
	chat := send(f.owner, "", "Budget is due on Friday")
	roles, err := f.database.SpaceRoles(ctx, f.owner, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	everyoneID := ""
	for _, role := range roles {
		if role.IsDefault {
			everyoneID = role.ID
		}
	}
	pairName := "Pair"
	pair, err := f.database.CreateSpaceRole(ctx, f.owner, f.space.ID, db.SpaceRoleInput{Name: &pairName})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(ctx, f.owner, f.space.ID, f.member, []string{pair.ID}); err != nil {
		t.Fatal(err)
	}
	between, err := f.database.CreateSpaceConversationWithOverwrites(ctx, f.owner, f.space.ID, "Between us", nil, []db.SpaceConversationOverwrite{
		{RoleID: everyoneID, Deny: []string{db.PermissionMessagesRead}},
		{RoleID: pair.ID, Allow: []string{db.PermissionMessagesRead}},
	})
	if err != nil {
		t.Fatal(err)
	}
	private := send(f.owner, between.ID, "keep the budget between us")
	send(f.owner, "", "nothing to see")

	messages := "/spaces/" + f.space.ID + "/messages/search?q="
	if got := f.ids(f.do(f.member, "GET", messages+"budget", nil), "messages"); !sameIDs(got, chat, private) {
		t.Fatalf("member messages = %v", got)
	}
	if got := f.ids(f.do(f.other, "GET", messages+"budget", nil), "messages"); !sameIDs(got, chat) {
		t.Fatalf("a private channel must stay between its two people: %v", got)
	}
	if got := f.ids(f.do(f.other, "GET", messages+"text", nil), "messages"); len(got) != 0 {
		t.Fatalf("a span's type is not a word in the message: %v", got)
	}
	if got := f.do(f.stranger, "GET", messages+"budget", nil); got.Code == http.StatusOK {
		t.Fatalf("a stranger searched a Space's messages: %s", got.Body.String())
	}
	if got := f.do(f.other, "GET", messages, nil); got.Code != http.StatusBadRequest {
		t.Fatalf("an empty search = %d", got.Code)
	}

	if got := f.ids(f.do(f.other, "GET", "/search?q=budget", nil), "results"); !sameIDs(got, public, titled, chat) {
		t.Fatalf("search across Spaces = %v", got)
	}
	if got := f.ids(f.do(f.member, "GET", "/search?q=budget&kinds=message&space_id="+f.space.ID, nil), "results"); !sameIDs(got, chat, private) {
		t.Fatalf("search for messages = %v", got)
	}
	if got := f.ids(f.do(f.stranger, "GET", "/search?q=budget", nil), "results"); len(got) != 0 {
		t.Fatalf("a stranger found %v", got)
	}
	if got := f.do(f.stranger, "GET", "/search?q=budget&space_id="+f.space.ID, nil); got.Code == http.StatusOK {
		t.Fatalf("a stranger searched a named Space: %s", got.Body.String())
	}
	if got := f.do(f.other, "GET", "/search?q=budget&kinds=roadmap", nil); got.Code != http.StatusBadRequest {
		t.Fatalf("an unknown kind = %d", got.Code)
	}
	if got := f.do("", "GET", "/search?q=budget", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d", got.Code)
	}

	var hit struct {
		Results []map[string]string `json:"results"`
	}
	raw := f.do(f.other, "GET", "/search?q=budget&kinds=message", nil)
	if err := json.Unmarshal(raw.Body.Bytes(), &hit); err != nil || len(hit.Results) != 1 {
		t.Fatalf("hit = %s, %v", raw.Body.String(), err)
	}
	want := map[string]string{"kind": "message", "id": chat, "title": "Space chat", "excerpt": "Budget is due on Friday", "space_id": f.space.ID, "space": "Work"}
	for field, value := range want {
		if hit.Results[0][field] != value {
			t.Errorf("hit %s = %q, want %q", field, hit.Results[0][field], value)
		}
	}
}
