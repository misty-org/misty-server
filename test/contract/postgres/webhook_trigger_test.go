package db

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestPrivateEventTrigger(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, space, user := f.ctx, f.database, f.space.ID, f.bob.ID
	host := testDevice(2)
	if _, err := d.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	consent := func(enable bool) {
		if _, err := d.SetDeviceRemoteControl(ctx, user, host.ID, enable); err != nil {
			t.Fatal(err)
		}
	}
	consent(true)
	channel, _, err := d.CreateSpaceChannel(ctx, user, space, NewSpaceChannel{Kind: "agent", Title: "Private review", AgentID: bobAgentID, Audience: "single"})
	if err != nil {
		t.Fatal(err)
	}
	in := SpaceWebhookInput{Name: "Changes", ConversationID: f.channel.ID, EventTypes: []string{"pull_request"}, BranchFilter: "main", PromptTemplate: "Review {{body.number}}", Enabled: true, Target: host.ID,
		Filters: []WebhookFilter{{Path: "body.labels[].name", Op: "equals", Value: json.RawMessage(`"ready"`)}}}
	save := func() (SpaceWebhook, error) { return d.SavePrivateTrigger(ctx, user, space, in) }
	if _, err := save(); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("accepted public destination: %v", err)
	}
	in.ConversationID = channel.ID
	in.Target = ""
	if _, err := save(); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("enabled without explicit computer: %v", err)
	}
	in.Target = host.ID
	saved, err := save()
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Secret) != 64 || len(saved.Filters) != 1 || saved.ConfigVersion == "" {
		t.Fatal("creation did not return a key and version")
	}
	in.ID = saved.ID
	in.IfVersion = saved.ConfigVersion
	key := saved.Secret
	if rows, err := d.PrivateTriggers(ctx, user, space); err != nil || len(rows) != 1 || rows[0].Secret != "" {
		t.Fatal("private inventory", err)
	}
	if rows, err := d.PrivateTriggers(ctx, f.alice.ID, space); err != nil || len(rows) != 0 {
		t.Fatal("other member saw triggers", err)
	}
	if rows, err := d.ListSpaceWebhooks(ctx, user, space); err != nil || len(rows) != 0 {
		t.Fatal("legacy view", err)
	}
	if err := d.DeleteSpaceWebhook(ctx, user, space, saved.ID); !errors.Is(err, ErrWebhookNotFound) {
		t.Fatalf("legacy delete: %v", err)
	}
	in.Filters = nil
	in.Name = "PR ready"
	updated, err := save()
	if err != nil || len(updated.Filters) != 1 || updated.Secret != "" || updated.ConfigVersion == saved.ConfigVersion {
		t.Fatal("edit or filter preservation", err)
	}
	if _, err := save(); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("stale write: %v", err)
	}
	fire := func(secret, body string) (string, bool, error) {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		return d.TriggerSpaceWebhook(ctx, saved.ID, "pull_request", "main", "sha256="+hex.EncodeToString(mac.Sum(nil)), []byte(body))
	}
	body := `{"number":81,"labels":[{"name":"ready"}]}`
	if _, ok, err := fire(key, `{"number":88,"labels":[{"name":"private"}]}`); ok || err != nil {
		t.Fatal("miss", err)
	}
	if _, _, err := fire("bad", body); !errors.Is(err, ErrWebhookSignature) {
		t.Fatalf("wrong secret: %v", err)
	}
	consent(false)
	if _, _, err := fire(key, body); !errors.Is(err, ErrRemoteControlOff) {
		t.Fatalf("detached host: %v", err)
	}
	consent(true)
	type delivery struct {
		thread string
		ok     bool
		err    error
	}
	results := make(chan delivery, 2)
	for range 2 {
		go func() { id, ok, err := fire(key, body); results <- delivery{id, ok, err} }()
	}
	a, b := <-results, <-results
	if !a.ok {
		a, b = b, a
	}
	if a.err != nil || b.err != nil || !a.ok || b.ok || b.thread != "" {
		t.Fatalf("duplicate delivery: %+v / %+v", a, b)
	}
	queue, err := d.AgentThreadQueue(ctx, user, space, channel.ID, a.thread)
	if err != nil || len(queue) != 1 || !queue[0].HostOnly || queue[0].Target == nil || *queue[0].Target != host.ID || !strings.Contains(string(queue[0].Body), "81") {
		t.Fatal("queue was not restricted", err)
	}
	in.IfVersion = updated.ConfigVersion
	in.Rotate = true
	rotated, err := save()
	if err != nil || rotated.Secret == "" || rotated.Secret == key {
		t.Fatal("rotation", err)
	}
	if _, _, err := fire(key, body); !errors.Is(err, ErrWebhookSignature) {
		t.Fatalf("old key: %v", err)
	}
	in.Rotate = false
	in.IfVersion = rotated.ConfigVersion
	in.Enabled = false
	in.Filters = []WebhookFilter{}
	paused, err := save()
	if err != nil || len(paused.Filters) != 0 {
		t.Fatal("pause and clear", err)
	}
	if _, _, err := fire(rotated.Secret, body); !errors.Is(err, ErrWebhookDisabled) {
		t.Fatalf("paused: %v", err)
	}
	if err := d.DeletePrivateTrigger(ctx, user, space, saved.ID, updated.ConfigVersion); !errors.Is(err, ErrScheduleChanged) {
		t.Fatal("stale removal", err)
	}
	if err := d.DeletePrivateTrigger(ctx, user, space, saved.ID, paused.ConfigVersion); err != nil {
		t.Fatal(err)
	}
}
