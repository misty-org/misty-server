package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateWorkflowDefinitionRejectsSecretsAndOversizedPayloads(t *testing.T) {
	valid := json.RawMessage(`{"blocks":{"b1":{"type":"github_v3.list_commits","values":{"account":"","repo":"misty-org/misty","header":"Bearer {{GITHUB_TOKEN}}"}}},"edges":[],"variables":[],"requiredSecrets":["GITHUB_TOKEN"],"requiredAccounts":["github_v3"]}`)
	if got, err := validateWorkflowDefinition(valid); err != nil || len(got) == 0 {
		t.Fatalf("valid definition rejected: %s, %v", got, err)
	}

	if got, err := validateWorkflowDefinition(nil); err != nil || string(got) != `{}` {
		t.Fatalf("empty definition = %s, %v", got, err)
	}

	for _, bad := range []string{
		`{"blocks":{"b1":{"values":{"api_key":"sk-secret"}}}}`,
		`{"blocks":{"b1":{"values":{"nested":[{"accessToken":"tok_123"}]}}}}`,
		`{"password":"hunter2"}`,
		`not-json`,
		`["array-not-object"]`,
		`{"big":"` + strings.Repeat("a", maxProjectWorkflowBytes+10) + `"}`,
	} {
		if _, err := validateWorkflowDefinition(json.RawMessage(bad)); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("expected ErrSpaceInvalid for %q, got %v", bad[:min(len(bad), 60)], err)
		}
	}
}
