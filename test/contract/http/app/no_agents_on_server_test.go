package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

var removedRoutePrefixes = []string{
	"/internal/agent-runtime", "/ai", "/misty", "/integrations",
	"/agent-runs", "/agent-mentions", "/agent-requests", "/agent-conversations", "/agents", "/mika",
	"/me/agent-", "/me/conversations", "/me/app-requests", "/me/memory",
	"/stripe/webhook", "/billing", "/me/referral", "/internal/voice/live/settle", "/apps", "/me/apps",
	"/app-runtime", "/me/routines", "/me/routine-runs", "/automations", "/waitlist", "/activepieces",
	"/capabilities", "/me/sdk-targets", "/me/sdk-runs", "/me/capability-approvals", "/studio", "/self-host",
	"/internal/self-host", "/sync", "/devices", "/auth/handoff", "/instance", "/me/device", "/me/telemetry",
	"/internal/journal", "/me/voice", "/settings", "/provider-sources", "/webhooks/provider-sources",
	"/spaces/{spaceID}/calendar", "/spaces/{spaceID}/drawings", "/spaces/{spaceID}/decks",
	"/spaces/{spaceID}/workbooks", "/spaces/{spaceID}/code-sessions", "/spaces/{spaceID}/library/items",
	"/spaces/{spaceID}/library/facets", "/spaces/{spaceID}/attachments/{attachmentID}/promote",
	"/spaces/{spaceID}/agent-artifacts", "/spaces/{spaceID}/apps", "/spaces/{spaceID}/drive",
	"/spaces/{spaceID}/chat-agents", "/spaces/{spaceID}/agents/{agentID}/runs", "/spaces/{spaceID}/sources",
	"/spaces/{spaceID}/provider-resources", "/spaces/{spaceID}/integrations/{integrationID}/resources",
	"/spaces/{spaceID}/conversations/direct", "/projects/{projectID}/repo",
	"/projects/{projectID}/keys", "/me/recovery-key", "/me/sealed-project-keys", "/me/devices/confirm",
	"/me/devices/key-packages", "/projects/{projectID}/memory",
}

var removedRoutePaths = []string{"/spaces/{spaceID}/library"}

var removedRouteParts = []string{
	"/agent-runtime", "/embeddings", "/workflow-node-jobs", "/agent-execution",
	"/routine-agent", "/routine-wait", "/automation-rules",
}

var forbiddenRouteWord = regexp.MustCompile(`(?i)(^|[-_])(prompt|prompts|completion|completions|invocation|invocations|toolbox|tool-result|tool-results|tool-output|model-output)($|[-_])`)

var forbiddenRequestField = regexp.MustCompile(`^(systemprompt|prompt|prompts|toolresult|toolresults|tooloutput|toolcall|toolcalls|modeloutput|modelresponse|modelturn|completion|assistantmessage|assistanttext|runtimeevent|agentrunkey|runkey|apikey|apikeys|secretkey|secret|credential|credentials|connectedapps|memory|memories|enginememory|enginesignin)$`)

var agentDefinitionFields = map[string]bool{
	"owner_kind": true, "created_by_user_id": true, "created_by_name": true,
	"space_id": true, "space_name": true, "project_id": true, "agent_id": true, "agent_name": true, "owner_user_id": true, "owner_name": true,
	"added_at": true, "visibility": true, "name": true, "role": true, "description": true, "instructions": true,
	"icon": true, "avatar": true, "engine_id": true, "engine_model": true, "reasoning_effort": true,
	"origin": true, "revision": true, "updated_at": true, "updated_by_user_id": true, "can_edit": true,
	"skills": true, "plugins": true, "mcp_servers": true, "connectors": true, "allow_wake": true, "project_member": true, "main": true,
}

func routeProblem(path string) string {
	normalized := strings.TrimPrefix(strings.TrimPrefix(path, "/api/"), "/v1/")
	normalized = "/" + strings.TrimLeft(normalized, "/")
	for _, prefix := range removedRoutePrefixes {
		trimmed := strings.TrimSuffix(prefix, "-")
		if normalized == trimmed || strings.HasPrefix(normalized, trimmed+"/") || (prefix != trimmed && strings.HasPrefix(normalized, prefix)) {
			return "removed prefix " + prefix
		}
	}
	for _, removed := range removedRoutePaths {
		if normalized == removed {
			return "removed path " + removed
		}
	}
	for _, part := range removedRouteParts {
		if strings.Contains(normalized, part+"/") || strings.HasSuffix(normalized, part) {
			return "removed path " + part
		}
	}
	for _, segment := range strings.Split(normalized, "/") {
		if !strings.HasPrefix(segment, "{") && forbiddenRouteWord.MatchString(segment) {
			return "takes a model's work: " + segment
		}
	}
	return ""
}

func jsonFieldProblem(name string) bool {
	normalized := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(name))
	return forbiddenRequestField.MatchString(normalized)
}

func TestNoAgentsChecksCatchWhatTheyClaimTo(t *testing.T) {
	for _, path := range []string{
		"/internal/agent-runtime/runs/{runID}/events", "/api/ai/invocations", "/ai/status",
		"/misty/conversations", "/me/agent-grants", "/v1/me/memory/tree", "/integrations/apps",
		"/agent-runs/{runID}", "/devices/{deviceID}/agent-runtime/deliveries/claim", "/devices/{deviceID}/embeddings/claim",
		"/devices/{deviceID}/workflow-node-jobs/claim", "/spaces/{spaceID}/prompts", "/runs/{id}/tool-results",
		"/v1/spaces/{spaceID}/library", "/v1/me/apps/inbox/personal-connections", "/spaces/{spaceID}/automation-rules",
		"/v1/projects/{projectID}/repo/packs/{packID}", "/v1/projects/{projectID}/repo/log",
		"/v1/projects/{projectID}/keys", "/v1/projects/{projectID}/keys/commits", "/v1/me/recovery-key",
		"/v1/me/sealed-project-keys", "/v1/me/devices/confirm", "/v1/me/devices/key-packages",
		"/v1/projects/{projectID}/memory/{agentID}", "/v1/projects/{projectID}/memory/{agentID}/{person}/{name}",
		"/v1/core/completions", "/v1/core/chat/completions/{id}", "/v1/spaces/{spaceID}/core/chat/completions",
		"/v1/core/prompts", "/v1/core/invocations",
	} {
		if routeProblem(path) == "" {
			t.Errorf("%s passed the route check", path)
		}
	}
	for _, path := range []string{
		"/spaces/{spaceID}/agents/{agentID}", "/me/space-agents", "/me/settings", "/spaces/{spaceID}/messages/agent-replies",
		"/spaces/{spaceID}/library/usage", "/me/devices", "/projects/{projectID}/mailbox",
		"/spaces/{spaceID}/conversations/{conversationID}/memory",
		"/api/spaces/{spaceID}/messages", "/server/alerts", "/auth/google",
	} {
		if problem := routeProblem(path); problem != "" {
			t.Errorf("%s failed the route check: %s", path, problem)
		}
	}
	for _, field := range []string{
		"prompt", "system_prompt", "toolResults", "tool_output", "model-output", "toolCalls", "completion",
		"api_key", "apiKey", "connected_apps", "memory", "engine_memory", "credentials",
	} {
		if !jsonFieldProblem(field) {
			t.Errorf("%s passed the field check", field)
		}
	}
	for _, field := range []string{
		"name", "text", "result", "content", "agent_id", "agent_name",
		"instructions", "engine_id", "engine_model", "reasoning_effort", "avatar", "revision",
		"skills", "plugins", "mcp_servers", "connectors", "steps", "model", "person", "version",
	} {
		if jsonFieldProblem(field) {
			t.Errorf("%s failed the field check", field)
		}
	}
}

func TestServerMountsNoRouteForAModelsWork(t *testing.T) {
	t.Setenv("MISTY_ENVIRONMENT", "")
	t.Setenv("MISTY_OPERATOR_TOKEN", "no-agents")
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	if err := chi.Walk(server.Router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if problem := routeProblem(path); problem != "" {
			t.Errorf("%s %s: %s", method, path, problem)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRouteGoldenHasNoRemovedRoutes(t *testing.T) {
	raw, err := os.ReadFile("routes.golden")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n")), "\n") {
		_, path, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("malformed line %q", line)
		}
		if problem := routeProblem(path); problem != "" {
			t.Errorf("routes.golden has %s: %s", line, problem)
		}
		// Only the guest page shell, sandboxed public artifact view, and OAuth
		// discovery documents use these unversioned GETs.
		switch line {
		case "GET /guest", "GET /public/p/{slug}",
			"GET /.well-known/oauth-protected-resource/mcp",
			"GET /.well-known/oauth-protected-resource/spaces/{spaceID}/mcp":
			continue
		}
		if !strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/operator/v1/") && path != "/health" && path != "/metrics" &&
			path != "/.well-known/misty-push-key" &&
			path != "/.well-known/oauth-protected-resource" &&
			path != "/.well-known/oauth-authorization-server" &&
			!strings.HasPrefix(path, "/oauth/") &&
			path != "/mcp" &&
			path != "/spaces/{spaceID}/mcp" {
			t.Errorf("routes.golden has a route outside /v1: %s", line)
		}
	}
}

func TestServerHandlersDeclareNoFieldForAModelsWork(t *testing.T) {
	for _, dir := range []string{"../../../../internal/platform/httpapi", "../../../../internal/platform/db"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources in %s: %v", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				field, ok := node.(*ast.Field)
				if !ok || field.Tag == nil {
					return true
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					t.Fatalf("%s: tag %s: %v", file, field.Tag.Value, err)
				}
				name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
				if name != "" && jsonFieldProblem(name) {
					t.Errorf("%s declares the JSON field %q", filepath.Base(file), name)
				}
				return true
			})
		}
	}
}

var sealedPackages = []string{
	"github.com/misty-org/misty-server/internal/seals",
	"github.com/misty-org/misty-server/internal/devicetrust",
}

var sealedJSONField = map[string]bool{"sealed": true, "epoch": true, "min_epoch": true, "meta_epoch": true}

var callKeyFiles = map[string]bool{"realtime_voice.go": true, "social_calls.go": true}

func sealingProblems(file string, parsed *ast.File) []string {
	problems := []string{}
	for _, imported := range parsed.Imports {
		path, _ := strconv.Unquote(imported.Path.Value)
		for _, sealed := range sealedPackages {
			if path == sealed || strings.HasPrefix(path, sealed+"/") {
				problems = append(problems, "imports "+path)
			}
		}
	}
	if strings.HasSuffix(file, "_test.go") || callKeyFiles[filepath.Base(file)] {
		return problems
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		field, ok := node.(*ast.Field)
		if !ok || field.Tag == nil {
			return true
		}
		tag, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			return true
		}
		if name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ","); sealedJSONField[name] {
			problems = append(problems, "declares the JSON field "+strconv.Quote(name))
		}
		return true
	})
	return problems
}

func TestNothingIsSealedOnTheServer(t *testing.T) {
	sample, err := parser.ParseFile(token.NewFileSet(), "sample.go", `package sample
import _ "github.com/misty-org/misty-server/internal/seals"
type message struct {
	Epoch  int64  `+"`json:\"epoch\"`"+`
	Sealed []byte `+"`json:\"sealed,omitempty\"`"+`
	Body   []byte `+"`json:\"body\"`"+`
}`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if problems := sealingProblems("sample.go", sample); len(problems) != 3 {
		t.Fatalf("the sealing check found %v in a sample with three problems", problems)
	}
	for root, nested := range map[string]bool{
		"../../../../internal/platform/db": false, "../../../../internal/platform/httpapi": false, "../../../../internal/collab": true,
	} {
		checked := 0
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != root && !nested {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			checked++
			for _, problem := range sealingProblems(path, parsed) {
				t.Errorf("%s %s", path, problem)
			}
			return nil
		})
		if err != nil || checked == 0 {
			t.Fatalf("no sources checked in %s: %v", root, err)
		}
	}
}

func TestAnAgentsDefinitionCarriesOnlyItsDefinition(t *testing.T) {
	for _, shape := range []reflect.Type{reflect.TypeOf(db.SpaceAgent{}), reflect.TypeOf(db.SpaceAgentDefinition{})} {
		for index := 0; index < shape.NumField(); index++ {
			name, _, _ := strings.Cut(shape.Field(index).Tag.Get("json"), ",")
			if name == "" || name == "-" {
				t.Errorf("%s.%s has no JSON name", shape.Name(), shape.Field(index).Name)
				continue
			}
			if !agentDefinitionFields[name] || jsonFieldProblem(name) {
				t.Errorf("%s declares %q, which isn't part of an agent's definition", shape.Name(), name)
			}
		}
	}
}
