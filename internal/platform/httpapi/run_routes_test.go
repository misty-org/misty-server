package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// spaceSaidElsewhere are the tools whose Space is in the body, or is looked up from the ID of a scheduled message.
var spaceSaidElsewhere = []string{"pages.add_to_library", "me.saved_add", "me.reminder_add",
	"me.scheduled_create", "me.scheduled_update", "me.scheduled_delete", "me.scheduled_send_now"}

func TestEveryOpenRouteNamesARealTool(t *testing.T) {
	for pattern, route := range runRoutes {
		if route.tool == "" {
			if route.rule != "" || route.audience != "" || route.not != "" {
				t.Errorf("%s has a rule but no tool", pattern)
			}
			continue
		}
		tool, known := agentrules.FindTool(route.tool)
		page, hasPage := agentrules.FindPage(tool.Page)
		if !known || tool.Never || route.job {
			t.Errorf("%s = %+v, tool %+v", pattern, route, tool)
		}
		if route.rule != "" && !page.HasRule(route.rule) {
			t.Errorf("%s needs %q, which %s doesn't have", pattern, route.rule, tool.Page)
		}
		method, path, _ := strings.Cut(pattern, " ")
		if hasPage && page.Space && !strings.HasPrefix(path, "/spaces/{spaceID}") && !slices.Contains(spaceSaidElsewhere, route.tool) {
			t.Errorf("%s is on a Space's page but its path names no Space", pattern)
		}
		// Only what reads may be a GET, so nothing changes without counting as a change.
		if method == http.MethodGet && (tool.Rule != agentrules.Read && tool.Page != "" || tool.Speaks) {
			t.Errorf("%s changes something: %+v", pattern, tool)
		}
	}
}

func TestEveryHostActionReachesARouteOrIsMarkedLocal(t *testing.T) {
	routed := map[string]bool{}
	for _, route := range runRoutes {
		routed[route.tool], routed[route.trashes] = true, true
	}
	checked := 0
	for _, name := range agentrules.ToolNames() {
		tool, ok := agentrules.FindTool(name)
		if !ok {
			t.Fatalf("ToolNames returned unknown tool %s", name)
		}
		if tool.Never || tool.PolicyOnly {
			if routed[name] {
				t.Errorf("%s is Never or PolicyOnly in agentrules but has a route in runRoutes", name)
			}
			continue
		}
		checked++
		if tool.Local {
			if routed[name] {
				t.Errorf("%s is marked Local in agentrules but also has a route in runRoutes", name)
			}
			continue
		}
		if !routed[name] {
			t.Errorf("host action %s reaches no route in runRoutes and is not marked Local", name)
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one host or local tool in agentrules")
	}
}

// askRunRoute sends a request the way a run does, and answers what the table makes of it.
func askRunRoute(t *testing.T, pattern, method, target, body string) (db.RunRequest, bool, error) {
	t.Helper()
	var (
		request db.RunRequest
		known   bool
		err     error
	)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, found, ok := findRunRoute(r)
			if known = ok; !ok {
				return
			}
			request, err = runRequestOf(w, r, route, found)
			if err == nil && r.Body != nil {
				if left, _ := io.ReadAll(r.Body); string(left) != body {
					t.Errorf("the handler gets %q, want the whole body %q", left, body)
				}
			}
		})
	})
	router.MethodFunc(method, pattern, func(http.ResponseWriter, *http.Request) {})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, target, strings.NewReader(body)))
	return request, known, err
}

func TestARequestNamesEveryPlaceItIsAbout(t *testing.T) {
	request, known, err := askRunRoute(t, "/v1/spaces/{spaceID}/tasks", http.MethodPost, "/v1/spaces/spc_1/tasks?team_id=tem_q",
		`{"team_id":"tem_1","TEAM_ID":"tem_2","parent_task_id":"tsk_1","project_id":null,"title":"team_id"}`)
	if err != nil || !known {
		t.Fatalf("known = %v, %v", known, err)
	}
	slices.Sort(request.Places["team"])
	if request.Tool != "teams.task_create" || request.SpaceID != "spc_1" || !slices.Equal(request.Places["team"], []string{"tem_1", "tem_2", "tem_q"}) ||
		!slices.Equal(request.Places["task"], []string{"tsk_1"}) || len(request.Places["project"]) != 0 {
		t.Fatalf("request = %+v", request)
	}
	request, _, err = askRunRoute(t, "/v1/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/pin", http.MethodPut,
		"/v1/spaces/spc_1/conversations/con_1/messages/msg_1/pin", "")
	if err != nil || request.Tool != "spaces.pin" || !slices.Equal(request.Places["channel"], []string{"con_1"}) || !slices.Equal(request.Places["message"], []string{"msg_1"}) {
		t.Fatalf("request = %+v, %v", request, err)
	}
	request, _, err = askRunRoute(t, "/v1/spaces/{spaceID}/tasks", http.MethodGet, "/v1/spaces/spc_1/tasks?team=tem_1&project=prj_1", "")
	if err != nil || request.Tool != "teams.task_list" || !slices.Equal(request.Places["team"], []string{"tem_1"}) || !slices.Equal(request.Places["project"], []string{"prj_1"}) {
		t.Fatalf("tasks query request = %+v, %v", request, err)
	}
	request, _, err = askRunRoute(t, "/v1/spaces/{spaceID}/artifacts/uploads", http.MethodPost, "/v1/spaces/spc_1/artifacts/uploads", `{}`)
	if err != nil || request.Tool != "library.save" {
		t.Fatalf("artifact upload request = %+v, %v", request, err)
	}
	request, _, err = askRunRoute(t, "/v1/spaces/{spaceID}/artifacts/uploads/{uploadID}/complete", http.MethodPost, "/v1/spaces/spc_1/artifacts/uploads/upl_1/complete", `{}`)
	if err != nil || request.Tool != "library.save" {
		t.Fatalf("artifact upload complete request = %+v, %v", request, err)
	}
}

func TestWhatAnAgentMayNotSend(t *testing.T) {
	for _, body := range []string{`{"shared":true}`, `{"name":"x","Shared":false}`} {
		if _, _, err := askRunRoute(t, "/v1/spaces/{spaceID}/artifacts/{artifactID}", http.MethodPatch, "/v1/spaces/spc_1/artifacts/art_1", body); !errors.Is(err, errRunFieldRefused) {
			t.Errorf("%s = %v, want it refused", body, err)
		}
	}
	for path, body := range map[string]string{"": `{"trash_retention_days":1}`, "/bans": `{"user_id":"u","delete_message_hours":24}`} {
		method := map[string]string{"": http.MethodPatch, "/bans": http.MethodPost}[path]
		if _, _, err := askRunRoute(t, "/v1/spaces/{spaceID}"+path, method, "/v1/spaces/spc_1"+path, body); !errors.Is(err, errRunFieldRefused) {
			t.Errorf("%s = %v, want it refused", body, err)
		}
	}
	for body, tool := range map[string]string{`{"name":"x"}`: "library.rename", `{"name":"x","Trashed":true}`: "library.delete"} {
		request, _, err := askRunRoute(t, "/v1/spaces/{spaceID}/artifacts/{artifactID}", http.MethodPatch, "/v1/spaces/spc_1/artifacts/art_1", body)
		if err != nil || request.Tool != tool || !slices.Equal(request.Target, []string{"art_1"}) {
			t.Errorf("%s = %+v, %v, want %s", body, request, err, tool)
		}
	}
	for _, body := range []string{`[]`, `{"space_id":"spc_1","space_id":"spc_2"}`, `{"space_id":7}`, `{"title"`} {
		if _, _, err := askRunRoute(t, "/v1/me/pages/{pageID}/add-to-library", http.MethodPost, "/v1/me/pages/page_1/add-to-library", body); !errors.Is(err, errInvalidJSON) {
			t.Errorf("%s = %v, want it to be invalid", body, err)
		}
	}
	request, _, err := askRunRoute(t, "/v1/me/pages/{pageID}/add-to-library", http.MethodPost, "/v1/me/pages/page_1/add-to-library", `{"space_id":"spc_1"}`)
	if err != nil || request.SpaceID != "spc_1" {
		t.Fatalf("request = %+v, %v", request, err)
	}
}

func TestWhatComesWithAnInviteOrAThreadIsForPeople(t *testing.T) {
	for _, test := range []struct{ path, body string }{
		{"/v1/spaces/{spaceID}/invite-links", `{"max_uses":1,"role_id":"rol_1"}`},
		{"/v1/spaces/{spaceID}/invite-links", `{"channel_ids":["con_1"]}`},
		{"/v1/spaces/{spaceID}/threads", `{"name":"x","is_private":true}`},
		{"/v1/spaces/{spaceID}/threads", `{"name":"x","Member_User_IDs":["u"]}`},
		{"/v1/spaces/{spaceID}/threads", `{"name":"x","attachment_ids":["att_1"]}`},
		{"/v1/me/scheduled-messages", `{"space_id":"spc_1","artifact_ids":["art_1"]}`},
		{"/v1/me/scheduled-messages", `{"space_id":"spc_1","attachment_ids":["att_1"]}`},
	} {
		target := strings.ReplaceAll(test.path, "{spaceID}", "spc_1")
		if _, known, err := askRunRoute(t, test.path, http.MethodPost, target, test.body); !known || !errors.Is(err, errRunFieldRefused) {
			t.Errorf("%s %s = %v, want it refused", test.path, test.body, err)
		}
	}
}

func TestEveryWayToNameAChannelOrAMessageCounts(t *testing.T) {
	for _, test := range []struct{ method, path, target, body, tool, kind, id string }{
		{http.MethodPost, "/v1/spaces/{spaceID}/messages/{messageID}/forward", "/v1/spaces/spc_1/messages/msg_1/forward",
			`{"target_conversation_id":"con_2"}`, "spaces.message_forward", "channel", "con_2"},
		{http.MethodPost, "/v1/spaces/{spaceID}/read-all", "/v1/spaces/spc_1/read-all",
			`{"conversation_ids":["con_2"]}`, "spaces.read_all", "channel", "con_2"},
		{http.MethodPost, "/v1/spaces/{spaceID}/automod-rules", "/v1/spaces/spc_1/automod-rules",
			`{"action_alert_conversation_id":"con_2"}`, "spaces.automod_save", "channel", "con_2"},
		{http.MethodPost, "/v1/spaces/{spaceID}/threads", "/v1/spaces/spc_1/threads",
			`{"root_message_id":"msg_2"}`, "spaces.thread_create", "message", "msg_2"},
		{http.MethodGet, "/v1/spaces/{spaceID}/shared-media", "/v1/spaces/spc_1/shared-media?conversation_id=con_2",
			"", "spaces.shared_media", "channel", "con_2"},
		{http.MethodPut, "/v1/me/saved-messages", "/v1/me/saved-messages",
			`{"space_id":"spc_1","message_id":"msg_2"}`, "me.saved_add", "message", "msg_2"},
		{http.MethodPost, "/v1/me/reminders", "/v1/me/reminders",
			`{"space_id":"spc_1","message_id":"msg_2"}`, "me.reminder_add", "message", "msg_2"},
		{http.MethodPost, "/v1/me/scheduled-messages", "/v1/me/scheduled-messages",
			`{"space_id":"spc_1","conversation_id":"con_2"}`, "me.scheduled_create", "channel", "con_2"},
	} {
		request, known, err := askRunRoute(t, test.path, test.method, test.target, test.body)
		if err != nil || !known || request.Tool != test.tool || request.SpaceID != "spc_1" || !slices.Contains(request.Places[test.kind], test.id) {
			t.Errorf("%s = %+v, %v", test.path, request, err)
		}
	}
}

func TestOnlyTheListedPatternIsOpen(t *testing.T) {
	for _, test := range []struct{ pattern, method, target string }{
		{"/v2/spaces/{spaceID}/tasks", http.MethodGet, "/v2/spaces/spc_1/tasks"},
		{"/spaces/{spaceID}/tasks", http.MethodGet, "/spaces/spc_1/tasks"},
		{"/v1/spaces/{spaceID}/tasks", http.MethodGet, "/v1/spaces/spc_1/tasks/"},
		{"/v1/me/bots/questions/{questionID}/answer", http.MethodPost, "/v1/me/bots/questions/ask_1/answer"},
		{"/v1/me/permission-documents/{page}", http.MethodPut, "/v1/me/permission-documents/tasks"},
		{"/v1/spaces/{spaceID}/permission-documents/{page}", http.MethodPatch, "/v1/spaces/spc_1/permission-documents/tasks"},
		// People-only controls that must stay closed to run passes:
		{"/v1/me/devices/confirmations/{confirmationID}/confirm", http.MethodPost, "/v1/me/devices/confirmations/dcf_1/confirm"},
		{"/v1/me/password", http.MethodPut, "/v1/me/password"},
		{"/v1/spaces/{spaceID}/transfer", http.MethodPost, "/v1/spaces/spc_1/transfer"},
		{"/v1/spaces/{spaceID}/conversations/{conversationID}/members", http.MethodPost, "/v1/spaces/spc_1/conversations/con_1/members"},
		{"/v1/spaces/{spaceID}/conversations/{conversationID}/overwrites", http.MethodPut, "/v1/spaces/spc_1/conversations/con_1/overwrites"},
		{"/v1/spaces/{spaceID}/messages/bulk-delete", http.MethodPost, "/v1/spaces/spc_1/messages/bulk-delete"},
		{"/v1/spaces/{spaceID}/tasks/{taskID}/attachments/{attachmentID}", http.MethodDelete, "/v1/spaces/spc_1/tasks/tsk_1/attachments/att_1"},
		{"/v1/me/automations/{automationID}/approve-script", http.MethodPost, "/v1/me/automations/auto_1/approve-script"},
		{"/v1/me/bots/{botID}/card-versions/{version}/restore", http.MethodPost, "/v1/me/bots/bot_1/card-versions/1/restore"},
		{"/v1/me/memory-files/{fileID}/public", http.MethodPut, "/v1/me/memory-files/mf_1/public"},
		{"/v1/me/deletion", http.MethodPost, "/v1/me/deletion"},
		{"/v1/me/export", http.MethodPost, "/v1/me/export"},
	} {
		if _, known, _ := askRunRoute(t, test.pattern, test.method, test.target, ""); known {
			t.Errorf("%s %s is open", test.method, test.target)
		}
	}
}

func TestTask4RoutesAndFieldGuards(t *testing.T) {
	// teams.comment_edit tracks commentID as a comment place and refuses "resolved".
	req, known, err := askRunRoute(t, "/v1/spaces/{spaceID}/task-comments/{commentID}", http.MethodPatch,
		"/v1/spaces/spc_1/task-comments/cmt_1", `{"body":"fixed typo"}`)
	if err != nil || !known || req.Tool != "teams.comment_edit" || !slices.Equal(req.Places["comment"], []string{"cmt_1"}) {
		t.Fatalf("comment_edit = %+v known=%v err=%v", req, known, err)
	}
	if _, _, err := askRunRoute(t, "/v1/spaces/{spaceID}/task-comments/{commentID}", http.MethodPatch,
		"/v1/spaces/spc_1/task-comments/cmt_1", `{"body":"x","resolved":true}`); !errors.Is(err, errRunFieldRefused) {
		t.Fatalf("comment_edit with resolved = %v, want refused", err)
	}

	// teams.task_attach opens attachment upload + attach, refusing conversation_id on uploads.
	req, known, err = askRunRoute(t, "/v1/spaces/{spaceID}/tasks/{taskID}/attachments", http.MethodPost,
		"/v1/spaces/spc_1/tasks/tsk_1/attachments", `{"attachment_ids":["att_1"]}`)
	if err != nil || !known || req.Tool != "teams.task_attach" || !slices.Equal(req.Places["task"], []string{"tsk_1"}) {
		t.Fatalf("task_attach = %+v known=%v err=%v", req, known, err)
	}
	if _, _, err := askRunRoute(t, "/v1/spaces/{spaceID}/library/uploads", http.MethodPost,
		"/v1/spaces/spc_1/library/uploads", `{"filename":"a.txt","conversation_id":"con_1"}`); !errors.Is(err, errRunFieldRefused) {
		t.Fatalf("library/uploads with conversation_id = %v, want refused", err)
	}
	for _, path := range []string{
		"/v1/spaces/{spaceID}/library/uploads",
		"/v1/spaces/{spaceID}/library/uploads/{uploadID}/finalize",
		"/v1/spaces/{spaceID}/library/uploads/{uploadID}/abort",
	} {
		target := strings.NewReplacer("{spaceID}", "spc_1", "{uploadID}", "upl_1").Replace(path)
		req, known, err := askRunRoute(t, path, http.MethodPost, target, `{}`)
		if err != nil || !known || req.Tool != "teams.task_attach" {
			t.Fatalf("%s = %+v known=%v err=%v", path, req, known, err)
		}
	}

	// spaces.category_create & spaces.category_update.
	req, known, err = askRunRoute(t, "/v1/spaces/{spaceID}/categories", http.MethodPost,
		"/v1/spaces/spc_1/categories", `{"name":"Engineering"}`)
	if err != nil || !known || req.Tool != "spaces.category_create" || req.SpaceID != "spc_1" {
		t.Fatalf("category_create = %+v known=%v err=%v", req, known, err)
	}
	req, known, err = askRunRoute(t, "/v1/spaces/{spaceID}/categories/{categoryID}", http.MethodPatch,
		"/v1/spaces/spc_1/categories/cat_1", `{"name":"Platform"}`)
	if err != nil || !known || req.Tool != "spaces.category_update" || req.SpaceID != "spc_1" {
		t.Fatalf("category_update = %+v known=%v err=%v", req, known, err)
	}

	// pages.restore.
	req, known, err = askRunRoute(t, "/v1/me/pages/{pageID}/restore", http.MethodPost,
		"/v1/me/pages/pg_1/restore", `{}`)
	if err != nil || !known || req.Tool != "pages.restore" {
		t.Fatalf("pages.restore = %+v known=%v err=%v", req, known, err)
	}

	// WithRunPassContext records RunID for ordinary chats too so own-comment checks distinguish them from humans.
	chatCtx := WithRunPassContext(t.Context(), &RunPassContext{
		Run: &db.OwnerRun{ID: "run_chat_42"},
	})
	chatActor := db.BotActorFromContext(chatCtx)
	if chatActor.BotID != "" || chatActor.RunID != "run_chat_42" {
		t.Fatalf("chat actor = %+v, want RunID=run_chat_42", chatActor)
	}
	botCtx := WithRunPassContext(t.Context(), &RunPassContext{
		Run:   &db.OwnerRun{ID: "run_bot_1"},
		BotID: "bot_1",
		JobID: "job_1",
	})
	botActor := db.BotActorFromContext(botCtx)
	if botActor.BotID != "bot_1" || botActor.RunID != "job_1" {
		t.Fatalf("bot actor = %+v, want BotID=bot_1 RunID=job_1", botActor)
	}
}
