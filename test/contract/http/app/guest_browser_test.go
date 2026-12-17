package app

import (
	"context"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestBrowserGuestLifecycle(t *testing.T) {
	s := apitest.Start(t)
	ctx := context.Background()
	owner := s.Person("drew")
	desktop := signInWithKey(t, s, owner)
	browser := s.Anonymous()
	browser.Key = nil
	browserHeaders := apitest.Header{"Origin": "https://api.misty.test", "Sec-Fetch-Site": "same-origin", "X-Misty-CSRF": ""}
	r := browser.Do("GET", "/guest", nil, apitest.Header{"Origin": "", "X-Misty-CSRF": ""}).Want(200)
	if !strings.Contains(r.Body.String(), "Open shared thread") || !strings.Contains(r.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("incomplete guest page or missing browser protection")
	}
	if !strings.Contains(r.Body.String(), "Attach text files") || !strings.Contains(r.Body.String(), "Review the attached text") || strings.Contains(r.Body.String(), "ZgotmplZ") {
		t.Fatal("guest attachment controls missing from rendered page")
	}
	space := owner.Space("Design")
	name := "Design project"
	project, err := s.Database.CreateSpaceProject(ctx, owner.ID, space, db.SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	id := "agent-on-local-mac"
	_, err = s.Database.PutSpaceAgent(ctx, owner.ID, space, id, db.SpaceAgentDefinition{ProjectID: project.ID, Name: "Studio", EngineID: "claude", Instructions: "Run locally."})
	if err != nil {
		t.Fatal(err)
	}
	channel, err := s.Database.CreateSpaceChannelInCategory(ctx, owner.ID, space, "studio", nil, nil, "agent", id, "")
	if err != nil {
		t.Fatal(err)
	}
	threads, err := s.Database.AgentThreads(ctx, owner.ID, space, channel.ID)
	if err != nil || len(threads) == 0 {
		t.Fatal("thread", err)
	}
	root := "/v1/spaces/" + space
	path := root + "/conversations/" + channel.ID + "/agent-threads/" + threads[0].ID + "/guest-links"
	desktop.Do("PUT", root+"/guest-links/settings", map[string]bool{"enabled": true}, desktopTransport).Want(200)
	if desktop.Do("GET", path+"?browser_view=1", nil, desktopTransport).Want(200).Map()["browser_view"] != true {
		t.Fatal("no capability marker")
	}
	created := desktop.Do("POST", path, map[string]any{"browser_view": true, "expires_in_seconds": 3600, "scope": "comment", "max_uses": 1}, desktopTransport).Want(201).Map()
	token := created["token"].(string)
	if !strings.HasPrefix(token, "view_") {
		t.Fatal("wrong invitation type")
	}
	const endpoint = "/v1/guest/session"
	open := map[string]string{"token": token, "action": "open", "name": "Sam"}
	browser.Do("POST", endpoint, open, apitest.Header{"Sec-Fetch-Site": "cross-site"}).Want(403)
	session := browser.Do("POST", endpoint, open, browserHeaders).Want(200).Map()["session"].(string)
	browser.Do("POST", endpoint, open, browserHeaders).Want(410)
	comment := map[string]string{"action": "comment", "text": "Hello", "session": session, "request_id": "test-1234"}
	posted := browser.Do("POST", endpoint, comment, browserHeaders).Want(200)
	if strings.Contains(posted.Body.String(), session) || strings.Contains(posted.Body.String(), owner.ID) || !strings.Contains(posted.Body.String(), "Guest (Sam)") {
		t.Fatal("attribution or disclosure")
	}
	files := map[string]any{"action": "comment", "session": session, "request_id": "guest-file-a", "text": "See attachment", "files": []map[string]string{{"name": "notes.md", "text": "member-preview"}}}
	posted = browser.Do("POST", endpoint, files, browserHeaders).Want(200)
	if !strings.Contains(posted.Body.String(), "See attachment") || strings.Contains(posted.Body.String(), "member-preview") || strings.Contains(posted.Body.String(), "notes.md") {
		t.Fatal("guest file visibility")
	}
	files["request_id"] = "guest-file-b"
	files["files"] = []map[string]string{{"name": "../other.md", "text": "unsafe"}}
	browser.Do("POST", endpoint, files, browserHeaders).Want(400)
	files["files"] = []map[string]string{{"name": "notes.md", "text": "unsafe", "path": "ignored"}}
	browser.Do("POST", endpoint, files, browserHeaders).Want(400)
	desktop.Do("DELETE", path+"/"+created["link"].(map[string]any)["id"].(string), nil, desktopTransport).Want(204)
	browser.Do("POST", endpoint, comment, browserHeaders).Want(404)
}
