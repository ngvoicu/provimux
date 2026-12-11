package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const provimuxSRModel = "provimux-sr-model"

// provimuxSRCall is one call of the stand-in executor: it may hold the call until the test lets it go.
type provimuxSRCall func(ctx context.Context, auth *Auth, req cliproxyexecutor.Request) error

// provimuxSRExecutor answers every call with success unless call says otherwise.
type provimuxSRExecutor struct {
	provider string
	call     provimuxSRCall
}

func (e provimuxSRExecutor) Identifier() string { return e.provider }

func (e provimuxSRExecutor) run(ctx context.Context, auth *Auth, req cliproxyexecutor.Request) error {
	cliproxyexecutor.MarkUpstreamAttempt(ctx)
	if e.call != nil {
		return e.call(ctx, auth, req)
	}
	return nil
}

func (e provimuxSRExecutor) Execute(ctx context.Context, auth *Auth, req cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	if err := e.run(ctx, auth, req); err != nil {
		return cliproxyexecutor.Response{}, err
	}
	return cliproxyexecutor.Response{Payload: []byte(`{"id":"sr","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)}, nil
}

func (e provimuxSRExecutor) ExecuteStream(ctx context.Context, auth *Auth, req cliproxyexecutor.Request, _ cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	if err := e.run(ctx, auth, req); err != nil {
		return nil, err
	}
	chunks := make(chan cliproxyexecutor.StreamChunk, 1)
	chunks <- cliproxyexecutor.StreamChunk{Payload: []byte(`{"id":"sr","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)}
	close(chunks)
	return &cliproxyexecutor.StreamResult{Chunks: chunks}, nil
}

func (e provimuxSRExecutor) CountTokens(ctx context.Context, auth *Auth, req cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	if err := e.run(ctx, auth, req); err != nil {
		return cliproxyexecutor.Response{}, err
	}
	return cliproxyexecutor.Response{Payload: []byte(`{"total_tokens":1}`)}, nil
}

func (provimuxSRExecutor) Refresh(_ context.Context, auth *Auth) (*Auth, error) { return auth, nil }

func (provimuxSRExecutor) HttpRequest(context.Context, *Auth, *http.Request) (*http.Response, error) {
	return nil, &Error{Code: "not_supported", Message: "stand-in"}
}

// provimuxSRFixture is a manager with session affinity and two accounts that serve one name: high (priority 10) and
// low (priority 5), of one provider or, mixed, of two.
type provimuxSRFixture struct {
	t         *testing.T
	m         *Manager
	affinity  *SessionAffinitySelector
	book      *ProvimuxSessionBook
	providers []string
	high, low string
}

func newProvimuxSRFixture(t *testing.T, strategy string, mixed bool, call provimuxSRCall) *provimuxSRFixture {
	t.Helper()
	var fallback Selector
	switch strategy {
	case "fill-first":
		fallback = &FillFirstSelector{}
	case "weighted-round-robin":
		fallback = &WeightedRoundRobinSelector{}
	default:
		fallback = &RoundRobinSelector{}
	}
	m := NewManager(nil, nil, nil)
	affinity := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{Fallback: fallback, TTL: time.Hour})
	t.Cleanup(affinity.Stop)
	m.SetSelector(affinity)
	tag := strings.ReplaceAll(t.Name(), "/", "-")
	f := &provimuxSRFixture{t: t, m: m, affinity: affinity}
	providerHigh, providerLow := "provimux-sr-a-"+tag, "provimux-sr-a-"+tag
	if mixed {
		providerLow = "provimux-sr-b-" + tag
	}
	f.providers = []string{providerHigh}
	if mixed {
		f.providers = append(f.providers, providerLow)
	}
	for _, provider := range f.providers {
		m.RegisterExecutor(provimuxSRExecutor{provider: provider, call: call})
	}
	f.high, f.low = "sr-high-"+tag, "sr-low-"+tag
	for _, auth := range []*Auth{
		{ID: f.high, Provider: providerHigh, Status: StatusActive, Attributes: map[string]string{"priority": "10", "api_key": "sk-sr-high", "base_url": "https://high.example.test/v1"}},
		{ID: f.low, Provider: providerLow, Status: StatusActive, Attributes: map[string]string{"priority": "5", "api_key": "sk-sr-low", "base_url": "https://low.example.test/v1"}},
	} {
		if _, errRegister := m.Register(WithSkipPersist(context.Background()), auth); errRegister != nil {
			t.Fatalf("register %s: %v", auth.ID, errRegister)
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: provimuxSRModel}})
		id := auth.ID
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}
	f.book = NewProvimuxSessionBook(m)
	f.book.Subscribe()
	t.Cleanup(f.book.Unsubscribe)
	return f
}

// provimuxSRScope is the caller scope of an invented client key, as the handlers compute it.
func provimuxSRScope(key string) string { return cliproxysession.CallerScope(key) }

// turn sends one request of the conversation, as the handlers would, with the client key's caller scope.
func (f *provimuxSRFixture) turn(headers http.Header, body string, scope string, extra map[string]any) error {
	f.t.Helper()
	payload := []byte(`{"model":"` + provimuxSRModel + `","messages":[{"role":"user","content":"hi"}]` + body + `}`)
	metadata := map[string]any{}
	if scope != "" {
		metadata[cliproxyexecutor.CallerScopeMetadataKey] = scope
	}
	for k, v := range extra {
		metadata[k] = v
	}
	opts := cliproxyexecutor.Options{Headers: headers.Clone(), OriginalRequest: payload, SourceFormat: sdktranslator.FormatOpenAI, Metadata: metadata}
	_, err := f.m.Execute(context.Background(), f.providers, cliproxyexecutor.Request{Model: provimuxSRModel, Payload: payload}, opts)
	return err
}

// coolHigh records a quota cooldown on the high account for the name, as a 429 with Retry-After does.
func (f *provimuxSRFixture) coolHigh(retryAfter time.Duration) time.Time {
	f.t.Helper()
	f.m.MarkResult(context.Background(), Result{AuthID: f.high, Provider: f.providers[0], Model: provimuxSRModel, Success: false,
		Error: &Error{HTTPStatus: http.StatusTooManyRequests, Message: "quota"}, RetryAfter: &retryAfter})
	auth, _ := f.m.GetByID(f.high)
	view, ok := f.m.ProvimuxRouteCooldowns(auth, []string{provimuxSRModel}, time.Now())[provimuxSRModel]
	if !ok {
		f.t.Fatal("no cooldown recorded on the high account")
	}
	return view.RetryAt
}

// binding is upstream's binding under key now.
func (f *provimuxSRFixture) binding(key string) (string, bool) {
	b, ok := provimuxSeamLookup(f.affinity, key)
	return b.AuthID, ok
}

// aliasesOf is every key of the group upstream's cache holds key in.
func (f *provimuxSRFixture) aliasesOf(key string) []string {
	f.affinity.cache.mu.RLock()
	defer f.affinity.cache.mu.RUnlock()
	return append([]string(nil), f.affinity.cache.entries[key].aliases...)
}

// held is the subset of keys upstream's cache holds now.
func (f *provimuxSRFixture) held(keys []string) []string {
	f.affinity.cache.mu.RLock()
	defer f.affinity.cache.mu.RUnlock()
	var out []string
	for _, key := range keys {
		if _, ok := f.affinity.cache.entries[key]; ok {
			out = append(out, key)
		}
	}
	return out
}

// provimuxSRKinds are the conversations of section 4.2: each session header upstream's affinity reads, and each body
// field, with what the turn carries and what the show request carries for it.
var provimuxSRKinds = []struct {
	name     string
	header   http.Header
	body     string // fields added to the turn's body
	identity string // the show's identity object, or ""
	subagent bool
	codex    bool
}{
	{name: "X-Claude-Code-Session-Id", header: http.Header{"X-Claude-Code-Session-Id": {"cc-0001"}}},
	{name: "X-Claude-Code-Session-Id with X-Claude-Code-Agent-Id", header: http.Header{"X-Claude-Code-Session-Id": {"cc-0002"}, "X-Claude-Code-Agent-Id": {"agent-7"}}, subagent: true},
	{name: "metadata.user_id of Claude Code", body: `,"metadata":{"user_id":"user_abc_account__session_0c9b1f0e-6a51-4c58-9b1e-2f6f3f1f7a10"}`, identity: `{"metadata":{"user_id":"user_abc_account__session_0c9b1f0e-6a51-4c58-9b1e-2f6f3f1f7a10"}}`},
	{name: "Session-Id", header: http.Header{"Session-Id": {"codex-0003"}}, codex: true},
	{name: "Thread-Id", header: http.Header{"Thread-Id": {"thread-0004"}}, codex: true},
	{name: "X-Http-Session-Id", header: http.Header{"X-Http-Session-Id": {"http-0005"}}},
	{name: "X-Session-ID", header: http.Header{"X-Session-Id": {"main"}}},
	{name: "X-Session-Affinity", header: http.Header{"X-Session-Affinity": {"pi-0006"}}},
	{name: "X-Slot-Session-Id", header: http.Header{"X-Slot-Session-Id": {"slot-0007"}}},
	{name: "X-Task-ID", header: http.Header{"X-Task-Id": {"task-0008"}}},
	{name: "X-Conversation-Id", header: http.Header{"X-Conversation-Id": {"conv-0009"}}},
	{name: "X-Thread-Id", header: http.Header{"X-Thread-Id": {"xthread-0010"}}},
	{name: "X-Client-Request-Id", header: http.Header{"X-Client-Request-Id": {"req-0011"}}},
	{name: "cachedContent", body: `,"cachedContent":"cachedContents/sr-0012"`, identity: `{"cachedContent":"cachedContents/sr-0012"}`},
	{name: "thread_id", body: `,"thread_id":"sr-0013"`, identity: `{"thread_id":"sr-0013"}`},
	{name: "session_id", body: `,"session_id":"sr-0014"`, identity: `{"session_id":"sr-0014"}`},
	{name: "prompt_cache_key", body: `,"prompt_cache_key":"project-a"`, identity: `{"prompt_cache_key":"project-a"}`},
	{name: "prompt_cache_key with conversation (two aliases)", body: `,"prompt_cache_key":"project-b","conversation":"conv-b"`, identity: `{"prompt_cache_key":"project-b","conversation":"conv-b"}`},
	{name: "conversation", body: `,"conversation":"sr-0016"`, identity: `{"conversation":"sr-0016"}`},
	{name: "metadata.user_id", body: `,"metadata":{"user_id":"sr-plain-0017"}`, identity: `{"metadata":{"user_id":"sr-plain-0017"}}`},
	{name: "conversation_id", body: `,"conversation_id":"sr-0018"`, identity: `{"conversation_id":"sr-0018"}`},
}

type provimuxSRScheduler struct{}

func (provimuxSRScheduler) PickAuth(context.Context, pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, error) {
	return pluginapi.SchedulerPickResponse{}, false, nil
}

type provimuxSRHook func(Result)

func (provimuxSRHook) OnAuthRegistered(context.Context, *Auth)  {}
func (provimuxSRHook) OnAuthUpdated(context.Context, *Auth)     {}
func (h provimuxSRHook) OnResult(_ context.Context, res Result) { h(res) }

func mustAuth(t *testing.T, m *Manager, id string) *Auth {
	t.Helper()
	auth, ok := m.GetByID(id)
	if !ok {
		t.Fatalf("no auth %q", id)
	}
	return auth
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
