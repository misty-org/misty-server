package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit"
)

const (
	coreTestOpenRouterKey = "or-test-key"
	coreTestElevenLabsKey = "el-test-key"
)

type fakeCoreUpstream struct {
	mu       sync.Mutex
	bodies   []map[string]any
	scribes  int
	cost     float64
	streamID string
}

func (f *fakeCoreUpstream) serve(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat/completions":
			if r.Header.Get("Authorization") != "Bearer "+coreTestOpenRouterKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.bodies = append(f.bodies, body)
			cost, id := f.cost, f.streamID
			f.mu.Unlock()
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				for _, line := range []string{
					": OPENROUTER PROCESSING\n\n",
					`data: {"id":"` + id + `","choices":[{"delta":{"content":"Hel"}}]}` + "\n\n",
					`data: {"id":"` + id + `","choices":[{"delta":{"content":"lo"}}]}` + "\n\n",
					fmt.Sprintf(`data: {"id":"%s","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2,"cost":%v}}`, id, cost) + "\n\n",
					"data: [DONE]\n\n",
				} {
					_, _ = io.WriteString(w, line)
					flusher.Flush()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"gen-whole","choices":[{"message":{"role":"assistant","content":"Hello"}}],"usage":{"cost":%v}}`, cost)
		case r.Method == http.MethodPost && r.URL.Path == "/single-use-token/realtime_scribe":
			if r.Header.Get("xi-api-key") != coreTestElevenLabsKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			f.scribes++
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"token":"scribe-token"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (f *fakeCoreUpstream) set(cost float64, streamID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cost, f.streamID = cost, streamID
}

func (f *fakeCoreUpstream) scribeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scribes
}

func (f *fakeCoreUpstream) lastBody(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		t.Fatal("OpenRouter was never asked")
	}
	return f.bodies[len(f.bodies)-1]
}

type coreFixture struct {
	database *db.Database
	session  testkit.BoundSession
	upstream *fakeCoreUpstream
	relay    *CoreRelay
}

func newCoreFixture(t *testing.T, limits db.AccountLimits, keys bool) *coreFixture {
	t.Helper()
	database := testkit.OpenDatabase(t)
	user, _, err := database.CreateOperatorAccount(context.Background(), uniqueTestEmail("core"), limits)
	if err != nil {
		t.Fatal(err)
	}
	upstream := &fakeCoreUpstream{cost: 0.1, streamID: "gen-stream"}
	server := upstream.serve(t)
	config := CoreRelayConfig{OpenRouterURL: server.URL, ElevenLabsURL: server.URL}
	if keys {
		config.OpenRouterKey, config.ElevenLabsKey = coreTestOpenRouterKey, coreTestElevenLabsKey
	}
	return &coreFixture{database: database, session: testkit.NewBoundSession(t, database, user.ID, "core"),
		upstream: upstream, relay: NewCoreRelay(database, config)}
}

func (f *coreFixture) do(t *testing.T, handler http.HandlerFunc, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "DPoP "+f.session.Access)
	r.Header.Set("DPoP", f.session.Key.Proof(http.MethodPost, path, f.session.Access))
	rec := httptest.NewRecorder()
	accounts.SessionMiddleware(handler).ServeHTTP(rec, r)
	var decoded map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
	return rec, decoded
}

func (f *coreFixture) chat(t *testing.T, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	return f.do(t, f.relay.ChatCompletions(), "/v1/core/chat/completions", body)
}

func (f *coreFixture) usage(t *testing.T) db.AccountUse {
	t.Helper()
	usage, err := f.database.AccountUsage(context.Background(), f.session.UserID)
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func TestCoreAnswersUnavailableWithoutTheServersKeys(t *testing.T) {
	f := newCoreFixture(t, db.AccountLimits{}, false)
	if rec, body := f.chat(t, `{"model":"openai/gpt-4o","messages":[]}`); rec.Code != http.StatusServiceUnavailable || body["code"] != "core_unavailable" {
		t.Fatalf("chat without a key = %d %v", rec.Code, body)
	}
	if rec, body := f.do(t, f.relay.TranscriptionToken(), "/v1/core/transcription-token", ""); rec.Code != http.StatusServiceUnavailable || body["code"] != "core_unavailable" {
		t.Fatalf("transcription without a key = %d %v", rec.Code, body)
	}
}

func TestCoreKeepsFreeAccountsOnFreeModels(t *testing.T) {
	free := db.CoreModelsFree
	allowance := int64(1000)
	f := newCoreFixture(t, db.AccountLimits{CoreModels: &free, CoreAllowanceCents: &allowance}, true)
	for _, body := range []string{
		`{"model":"openai/gpt-4o","messages":[]}`,
		`{"model":"qwen/qwen3:free","models":["openai/gpt-4o"],"messages":[]}`,
		`{"model":"qwen/qwen3:free","plugins":[{"id":"web"}],"messages":[]}`,
	} {
		if rec, got := f.chat(t, body); rec.Code != http.StatusForbidden || got["code"] != "core_model_not_allowed" {
			t.Fatalf("%s = %d %v", body, rec.Code, got)
		}
	}
	if rec, got := f.do(t, f.relay.TranscriptionToken(), "/v1/core/transcription-token", ""); rec.Code != http.StatusForbidden || got["code"] != "core_model_not_allowed" {
		t.Fatalf("transcription on free models = %d %v", rec.Code, got)
	}
	f.upstream.set(0, "gen-stream")
	if rec, got := f.chat(t, `{"model":"qwen/qwen3:free","messages":[{"role":"user","content":"hi"}]}`); rec.Code != http.StatusOK || got["id"] != "gen-whole" {
		t.Fatalf("a free model = %d %v", rec.Code, got)
	}
	if usage := f.usage(t); usage.CoreSpentCents != 0 {
		t.Fatalf("a free call was charged: %+v", usage)
	}
	for _, bad := range []string{`{"messages":[]}`, `{"model":""}`, `{"model":"x","stream":"yes"}`, `not json`, `[]`} {
		if rec, got := f.chat(t, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %v", bad, rec.Code, got)
		}
	}
}

func TestCoreRelaysAWholeReplyAndChargesItsCost(t *testing.T) {
	allowance := int64(1000)
	f := newCoreFixture(t, db.AccountLimits{CoreAllowanceCents: &allowance}, true)
	f.upstream.set(0.01, "gen-stream")
	rec, got := f.chat(t, `{"model":"anthropic/claude-sonnet-4","messages":[{"role":"user","content":"hi"}],"temperature":0.2,"usage":{"include":false}}`)
	if rec.Code != http.StatusOK || got["id"] != "gen-whole" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("reply = %d %v", rec.Code, got)
	}
	sent := f.upstream.lastBody(t)
	usage, _ := sent["usage"].(map[string]any)
	if sent["model"] != "anthropic/claude-sonnet-4" || sent["temperature"] != 0.2 || usage["include"] != true || sent["messages"] == nil {
		t.Fatalf("OpenRouter got %v", sent)
	}
	if spent := f.usage(t); spent.CoreSpentCents != 2 || spent.CoreAllowanceLeftCents == nil || *spent.CoreAllowanceLeftCents != 998 {
		t.Fatalf("usage = %+v, want 2 cents from the allowance", spent)
	}
	f.chat(t, `{"model":"anthropic/claude-sonnet-4","messages":[]}`)
	if spent := f.usage(t); spent.CoreSpentCents != 2 {
		t.Fatalf("the same generation was charged twice: %+v", spent)
	}
}

func TestCoreStreamsAsItArrivesAndChargesOnce(t *testing.T) {
	allowance := int64(10)
	f := newCoreFixture(t, db.AccountLimits{CoreAllowanceCents: &allowance}, true)
	if err := f.database.AddCoreCredit(context.Background(), f.session.UserID, "pi_1", 100); err != nil {
		t.Fatal(err)
	}
	rec, _ := f.chat(t, `{"model":"openai/gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	text := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(text, `"content":"Hel"`) || !strings.Contains(text, `"cost":0.1`) || !strings.HasSuffix(text, "data: [DONE]\n\n") {
		t.Fatalf("stream = %d %q", rec.Code, text)
	}
	if !rec.Flushed {
		t.Fatal("the stream was never flushed")
	}
	if usage, _ := f.upstream.lastBody(t)["usage"].(map[string]any); usage["include"] != true {
		t.Fatalf("OpenRouter got %v", f.upstream.lastBody(t))
	}
	usage := f.usage(t)
	if usage.CoreSpentCents != 13 || *usage.CoreAllowanceLeftCents != 0 || usage.CoreCreditCents != 97 {
		t.Fatalf("usage = %+v, want 13 cents: 10 from the allowance, 3 from credit", usage)
	}
	f.chat(t, `{"model":"openai/gpt-4o","stream":true,"messages":[]}`)
	if again := f.usage(t); again.CoreSpentCents != 13 {
		t.Fatalf("the same generation was charged twice: %+v", again)
	}
	f.upstream.set(0.1, "gen-stream-2")
	f.chat(t, `{"model":"openai/gpt-4o","stream":true,"messages":[]}`)
	if next := f.usage(t); next.CoreSpentCents != 26 || next.CoreCreditCents != 84 {
		t.Fatalf("usage = %+v, want a second charge from credit", next)
	}
}

func TestCoreTranscriptionTokensArePaidUpFront(t *testing.T) {
	allowance := int64(100)
	f := newCoreFixture(t, db.AccountLimits{CoreAllowanceCents: &allowance}, true)
	rec, got := f.do(t, f.relay.TranscriptionToken(), "/v1/core/transcription-token", "")
	if rec.Code != http.StatusOK || got["token"] != "scribe-token" || got["seconds"] != float64(900) {
		t.Fatalf("token = %d %v", rec.Code, got)
	}
	f.do(t, f.relay.TranscriptionToken(), "/v1/core/transcription-token", "")
	if usage := f.usage(t); usage.CoreSpentCents != 2*CoreTranscriptionCents || f.upstream.scribeCount() != 2 {
		t.Fatalf("usage = %+v after %d tokens, want each charged %d cents", usage, f.upstream.scribeCount(), CoreTranscriptionCents)
	}
}
