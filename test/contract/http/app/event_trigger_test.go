package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestEventTriggerLifecycle(t *testing.T) {
	s := apitest.Start(t)
	ctx := context.Background()
	user := s.Person("hale")
	desktop := signInWithKey(t, s, user)
	anonymous := s.Anonymous()
	anonymous.Key = nil
	space := user.Space("Private reviews")
	name := "Source"
	project, err := s.Database.CreateSpaceProject(ctx, user.ID, space, db.SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	agent := "agent-on-" + uuid.NewString()
	if _, err := s.Database.PutSpaceAgent(ctx, user.ID, space, agent, db.SpaceAgentDefinition{ProjectID: project.ID, Name: "Review", EngineID: "claude", Instructions: "Draft locally."}); err != nil {
		t.Fatal(err)
	}
	channel, _, err := s.Database.CreateSpaceChannel(ctx, user.ID, space, db.NewSpaceChannel{Kind: "agent", Title: "Reviews", AgentID: agent, Audience: "single"})
	if err != nil {
		t.Fatal(err)
	}
	host := db.AccountDevice{ID: "dev_" + uuid.NewString(), Platform: "macos", Name: "Test"}
	if _, err := s.Database.HelloAccountDevice(ctx, user.ID, "", host); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Database.SetDeviceRemoteControl(ctx, user.ID, host.ID, true); err != nil {
		t.Fatal(err)
	}
	path := "/v1/spaces/" + space + "/event-triggers"
	anonymous.Do("GET", path, nil).Want(401)
	input := map[string]any{"channel_id": channel.ID, "target_device_id": host.ID, "name": "Tag review", "event_types": []string{"push"}, "branch_filter": "main", "prompt_template": "Review {{body.tag}}", "enabled": false,
		"filters": []map[string]any{{"path": "body.tag", "op": "startsWith", "value": "v"}}}
	add := desktop.Do("POST", path, input, desktopTransport).Want(201)
	if add.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("creation can be cached")
	}
	result := add.Map()
	id, key, version := result["id"].(string), result["signing_key"].(string), result["config_version"].(string)
	list := desktop.Do("GET", path, nil, desktopTransport).Want(200)
	if strings.Contains(list.Body.String(), key) || !strings.Contains(list.Body.String(), id) {
		t.Fatal("list exposed key or omitted trigger")
	}
	endpoint := "/v1/webhooks/" + id
	signed := func(tag string) apitest.Response {
		payload := `{"ref":"refs/heads/main","tag":"` + tag + `"}`
		sig := hmac.New(sha256.New, []byte(key))
		sig.Write([]byte(payload))
		return anonymous.Do("POST", endpoint, payload, apitest.Header{"Origin": "", "X-Misty-CSRF": "", "X-GitHub-Event": "push", "X-Hub-Signature-256": "sha256=" + hex.EncodeToString(sig.Sum(nil))})
	}
	signed("v1").Want(403)
	input["enabled"] = true
	item := path + "/" + id
	desktop.Do("PATCH", item, input, desktopTransport).Want(412)
	tag := func(v string) apitest.Header { return apitest.Header{"If-Match": "\"" + v + "\""} }
	enabled := desktop.Do("PATCH", item, input, desktopTransport, tag(version)).Want(200).Map()
	if enabled["signing_key"] != nil {
		t.Fatal("key returned on edit")
	}
	if signed("bad").Want(200).Map()["triggered"] != false {
		t.Fatal("miss fired")
	}
	idThread := signed("v1").Want(202).Map()["thread_id"].(string)
	if signed("v1").Want(200).Map()["triggered"] != false {
		t.Fatal("replay fired")
	}
	q, err := s.Database.AgentThreadQueue(ctx, user.ID, space, channel.ID, idThread)
	if err != nil || len(q) != 1 || !q[0].HostOnly || q[0].Target == nil || *q[0].Target != host.ID {
		t.Fatal("missing host-only request", err)
	}
	desktop.Do("DELETE", item, nil, desktopTransport, tag(version)).Want(412)
	desktop.Do("DELETE", item, nil, desktopTransport, tag(enabled["config_version"].(string))).Want(204)
	signed("v2").Want(404)
}
