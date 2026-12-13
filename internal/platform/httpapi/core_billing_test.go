package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func parsedLimits(t *testing.T, text string, base db.AccountLimits) (db.AccountLimits, error) {
	t.Helper()
	var limits operatorLimits
	if err := json.Unmarshal([]byte(text), &limits); err != nil {
		t.Fatal(err)
	}
	return limits.apply(base)
}

func TestOperatorLimitsTakeCoreAndCallLimits(t *testing.T) {
	limits, err := parsedLimits(t, `{"core_allowance_cents":500,"core_models":"free","call_seconds":3600,"call_video_height":720}`, db.AccountLimits{})
	if err != nil || limits.CoreAllowanceCents == nil || *limits.CoreAllowanceCents != 500 || limits.CoreModels == nil || *limits.CoreModels != "free" ||
		limits.CallSeconds == nil || *limits.CallSeconds != 3600 || limits.CallVideoHeight == nil || *limits.CallVideoHeight != 720 {
		t.Fatalf("limits = %+v %v", limits, err)
	}
	cleared, err := parsedLimits(t, `{"core_allowance_cents":null,"core_models":null,"call_seconds":null,"call_video_height":null}`, limits)
	if err != nil || cleared.CoreAllowanceCents != nil || cleared.CoreModels != nil || cleared.CallSeconds != nil || cleared.CallVideoHeight != nil {
		t.Fatalf("null for unlimited = %+v %v", cleared, err)
	}
	kept, err := parsedLimits(t, `{"devices":2}`, limits)
	if err != nil || kept.CoreModels == nil || *kept.CoreModels != "free" || kept.CallVideoHeight == nil || *kept.Devices != 2 {
		t.Fatalf("a patch changed what it didn't name: %+v %v", kept, err)
	}
	full, err := parsedLimits(t, `{"core_models":"full","core_allowance_cents":0,"call_seconds":0}`, db.AccountLimits{})
	if err != nil || *full.CoreModels != "full" || *full.CoreAllowanceCents != 0 || *full.CallSeconds != 0 {
		t.Fatalf("zero allowances = %+v %v", full, err)
	}
	for _, bad := range []string{
		`{"core_models":"paid"}`, `{"core_models":1}`, `{"core_allowance_cents":-1}`, `{"core_allowance_cents":1.5}`,
		`{"call_seconds":-5}`, `{"call_video_height":0}`, `{"call_video_height":"720"}`,
	} {
		if _, err := parsedLimits(t, bad, db.AccountLimits{}); err == nil {
			t.Fatalf("%s was accepted", bad)
		}
	}
	_, err = parsedLimits(t, `{"wings":1}`, db.AccountLimits{})
	for _, name := range []string{"core_allowance_cents", "core_models", "call_seconds", "call_video_height", "tasks_per_space"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("unknown limit error %v doesn't list %s", err, name)
		}
	}
}

func TestSignupLimitsKeepCoreFreeUnlessTheyNameIt(t *testing.T) {
	t.Setenv("MISTY_SIGNUP_LIMITS", "unlimited")
	unlimited, err := signupLimits()
	if err != nil || unlimited.CoreAllowanceCents != nil || unlimited.CoreModels != nil || unlimited.CallSeconds != nil {
		t.Fatalf("unlimited = %+v %v", unlimited, err)
	}
	t.Setenv("MISTY_SIGNUP_LIMITS", "{}")
	closed, err := signupLimits()
	if err != nil || closed.CoreAllowanceCents == nil || *closed.CoreAllowanceCents != 0 || closed.CoreModels == nil || *closed.CoreModels != "free" ||
		closed.CallSeconds != nil || closed.CallVideoHeight != nil {
		t.Fatalf("an empty object = %+v %v", closed, err)
	}
	t.Setenv("MISTY_SIGNUP_LIMITS", `{"core_allowance_cents":200,"core_models":"full","call_seconds":1800,"call_video_height":720}`)
	named, err := signupLimits()
	if err != nil || *named.CoreAllowanceCents != 200 || *named.CoreModels != "full" || *named.CallSeconds != 1800 || *named.CallVideoHeight != 720 {
		t.Fatalf("named = %+v %v", named, err)
	}
}

func TestCoreChargesTheCostWithItsMarkupInWholeCents(t *testing.T) {
	for cost, want := range map[float64]int64{0: 0, -1: 0, 0.0001: 1, 0.008: 1, 0.0081: 2, 0.01: 2, 0.1: 13, 1: 125, 2.4: 300} {
		if got := CoreCents(cost); got != want {
			t.Fatalf("CoreCents(%v) = %d, want %d", cost, got, want)
		}
	}
	if CoreTranscriptionCents != 13 {
		t.Fatalf("a transcription token costs %d cents, want 13 (15 minutes at $0.39 an hour, plus 25%%)", CoreTranscriptionCents)
	}
}

func TestCoreModelRules(t *testing.T) {
	free := db.CoreAccess{}
	spent := db.CoreAccess{FullModels: true}
	paid := db.CoreAccess{FullModels: true, Paid: true}
	freeTier := db.CoreAccess{Paid: true}
	cases := []struct {
		model  string
		models []string
		extras bool
		access db.CoreAccess
		want   bool
	}{
		{"meta-llama/llama-3.3-70b-instruct:free", nil, false, free, true},
		{"openrouter/free", nil, false, free, true},
		{"anthropic/claude-sonnet-4", nil, false, free, false},
		{"anthropic/claude-sonnet-4", nil, false, spent, false},
		{"anthropic/claude-sonnet-4", nil, false, freeTier, false},
		{"anthropic/claude-sonnet-4", nil, false, paid, true},
		{"openrouter/auto", nil, false, free, false},
		{"meta-llama/llama-3.3-70b-instruct:free", []string{"openai/gpt-4o"}, false, free, false},
		{"meta-llama/llama-3.3-70b-instruct:free", []string{"qwen/qwen3:free"}, false, free, true},
		{"meta-llama/llama-3.3-70b-instruct:free", nil, true, free, false},
		{"meta-llama/llama-3.3-70b-instruct:free", nil, true, paid, true},
	}
	for _, c := range cases {
		if got := CoreChatAllowed(c.model, c.models, c.extras, c.access); got != c.want {
			t.Errorf("CoreChatAllowed(%q, %v, %v, %+v) = %v, want %v", c.model, c.models, c.extras, c.access, got, c.want)
		}
	}
}

func TestCoreReadsTheGenerationAndItsCostFromTheStream(t *testing.T) {
	var bill coreBill
	for _, line := range []string{
		": OPENROUTER PROCESSING\n",
		`data: {"id":"gen-1","choices":[{"delta":{"content":"Hi"}}]}` + "\n",
		"\n",
		`data: {"id":"gen-1","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"cost":0.0024}}` + "\n",
		"data: [DONE]\n",
	} {
		bill.readLine([]byte(line))
	}
	if bill.id != "gen-1" || !bill.known || bill.cost != 0.0024 {
		t.Fatalf("bill = %+v", bill)
	}
	var whole coreBill
	whole.readJSON([]byte(`{"id":"gen-2","usage":{"cost":0}}`))
	if whole.id != "gen-2" || !whole.known || CoreCents(whole.cost) != 0 {
		t.Fatalf("whole = %+v", whole)
	}
}

func TestCoreChargeKeysStayShort(t *testing.T) {
	key, err := coreChargeKey(db.CoreChargeChat, "gen-1")
	if err != nil || key != "chat:gen-1" {
		t.Fatalf("key = %q %v", key, err)
	}
	long, err := coreChargeKey(db.CoreChargeChat, strings.Repeat("x", 400))
	if err != nil || len(long) > coreChargeKeyMaxSize || !strings.HasPrefix(long, "chat:sha256:") {
		t.Fatalf("long key = %q %v", long, err)
	}
	first, _ := coreChargeKey(db.CoreChargeTranscribe, "")
	second, _ := coreChargeKey(db.CoreChargeTranscribe, "")
	if first == second || !strings.HasPrefix(first, "transcription:") {
		t.Fatalf("random keys = %q %q", first, second)
	}
}

func TestLiveKitSecondsReadStringsAndNumbers(t *testing.T) {
	var event liveKitEvent
	if err := json.Unmarshal([]byte(`{"event":"participant_left","createdAt":"1700000100","participant":{"sid":"PA_1","identity":"u","joinedAt":1700000000}}`), &event); err != nil {
		t.Fatal(err)
	}
	if event.CreatedAt != 1700000100 || event.Participant.JoinedAt != 1700000000 {
		t.Fatalf("event = %+v %+v", event, event.Participant)
	}
}

func TestCoreRoutesAreRateLimitedPerAccount(t *testing.T) {
	limiter := NewAPIRateLimiter()
	for path, limit := range map[string]int{"/v1/core/chat/completions": 120, "/v1/core/transcription-token": 10} {
		normalized := normalizeSignInRateLimitPath(NormalizeRateLimitPath(path))
		policy, ok := limiter.RoutePolicies["POST "+normalized]
		if !ok || policy.Limit != limit || !accountKeyedRoutes[normalized] {
			t.Fatalf("%s normalized to %q with policy %#v, keyed by account %v", path, normalized, policy, accountKeyedRoutes[normalized])
		}
	}
}
