package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPrivateTriggerFilters(t *testing.T) {
	body := []byte(`{"action":"opened","id":9007199254740993,"review":true,"items":[{"labels":[{"name":"ready"}]}, {"labels":[{"name":"draft"}]}],"none":null,"text":"@owner {{event}} /run"}`)
	for _, test := range []struct {
		expr  string
		op    string
		value string
		want  bool
	}{
		{"action", "equals", `"opened"`, true},
		{"action", "in", `["changed","opened"]`, true},
		{"action", "notEquals", `"opened"`, false},
		{"review", "equals", `"true"`, true},
		{"id", "equals", `"9007199254740993"`, true},
		{"items[].labels[].name", "startsWith", `"rea"`, true},
		{"items[].labels[].name", "notEquals", `"ready"`, false},
		{"items[].labels[].name", "notEquals", `"other"`, true},
		{"items[].labels[]", "exists", "", true},
		{"items.0.labels.0.name", "equals", `"ready"`, true},
		{"items", "notEquals", `"anything"`, false},
		{"none", "exists", "", false},
		{"unknown", "notEquals", `"anything"`, false},
		{"action[]", "notEquals", `"anything"`, false},
		{"none[]", "notEquals", `"anything"`, true},
		{"none[]", "exists", "", false},
	} {
		f := WebhookFilter{Path: "body." + test.expr, Op: test.op, Value: json.RawMessage(test.value)}
		_, ok := privateWebhookPrompt("Review {{body.action}}", "push", body, []WebhookFilter{f})
		if ok != test.want {
			t.Errorf("%s %s got %t", test.expr, test.op, ok)
		}
	}
	for _, bad := range []string{"Read {{headers.authorization}}", "{{query.key}}", "{{body.x", "{{body.missing}}", "{{body.none}}"} {
		if _, ok := privateWebhookPrompt(bad, "push", body, nil); ok {
			t.Errorf("accepted %s", bad)
		}
	}
	prompt, ok := privateWebhookPrompt("Review {{body.text}}", "push", body, nil)
	if !ok || strings.Contains(prompt, "@owner") || !strings.Contains(prompt, "{{event}}") || !strings.Contains(prompt, "untrusted data") {
		t.Fatalf("unsafe expansion: %s", prompt)
	}
	for _, f := range []WebhookFilter{
		{Path: "headers.authorization", Op: "exists"},
		{Path: "query.key", Op: "exists"},
		{Path: "body.x", Op: "equals", Value: json.RawMessage("null")},
		{Path: "body.x", Op: "in", Value: json.RawMessage(`["a,b"]`)},
		{Path: "body.x", Op: "unknown"},
	} {
		if validWebhookFilters([]WebhookFilter{f}) {
			t.Fatal("accepted invalid rule", f)
		}
	}
}
