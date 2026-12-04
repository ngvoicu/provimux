package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// Answer headers in the shape Anthropic sends them (claude_executor_fable_ratelimit_test.go has real ones).
var (
	// The plan's quota is spent and the answer is served from usage credits.
	claudeCreditsHeadersOnCredits = map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "rejected",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "seven_day",
		"Anthropic-Ratelimit-Unified-5h-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-5h-Utilization":       "0.41",
		"Anthropic-Ratelimit-Unified-7d-Status":            "rejected",
		"Anthropic-Ratelimit-Unified-7d-Utilization":       "1.0",
		"Anthropic-Ratelimit-Unified-Overage-Status":       "allowed",
		"Anthropic-Ratelimit-Unified-Overage-Utilization":  "0.07",
		"Anthropic-Ratelimit-Unified-Fallback-Percentage":  "0.5",
	}
	// Within the plan; credits would be allowed, but are not drawn on.
	claudeCreditsHeadersWithinPlan = map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "allowed",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "five_hour",
		"Anthropic-Ratelimit-Unified-5h-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-5h-Utilization":       "0.12",
		"Anthropic-Ratelimit-Unified-7d-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-7d-Utilization":       "0.69",
		"Anthropic-Ratelimit-Unified-Overage-Status":       "allowed",
		"Anthropic-Ratelimit-Unified-Overage-Utilization":  "0.0",
	}
	// The exact headers of Issue #5915 (claude_executor_fable_ratelimit_test.go,
	// TestClassifyClaudeUpstreamError_OverageRejectionIsModelScoped_Issue5915): unified rejected, overage rejected
	// with the org's spend cap reached. Nothing was served, from the plan or from credits.
	claudeCreditsHeadersIssue5915 = map[string]string{
		"Anthropic-Ratelimit-Unified-Status":                  "rejected",
		"Anthropic-Ratelimit-Unified-Representative-Claim":    "seven_day_overage_included",
		"Anthropic-Ratelimit-Unified-7d-Status":               "allowed",
		"Anthropic-Ratelimit-Unified-7d-Utilization":          "0.69",
		"Anthropic-Ratelimit-Unified-5h-Utilization":          "0.00",
		"Anthropic-Ratelimit-Unified-7d_oi-Status":            "rejected",
		"Anthropic-Ratelimit-Unified-7d_oi-Utilization":       "1.02",
		"Anthropic-Ratelimit-Unified-Overage-Status":          "rejected",
		"Anthropic-Ratelimit-Unified-Overage-Disabled-Reason": "org_spend_cap_reached",
		"Retry-After": "121180",
	}
)

func claudeCreditsHeader(values map[string]string) http.Header {
	h := http.Header{}
	for k, v := range values {
		h.Set(k, v)
	}
	return h
}

func forgetClaudeCredits(bearers ...string) {
	for _, bearer := range bearers {
		claudeAccountsOnCredits.Delete(claudeCreditsAccountKey(bearer))
	}
}

func TestClaudeCacheDefault(t *testing.T) {
	const token = "sk-ant-oat01-cache-default-test"
	t.Cleanup(func() { forgetClaudeCredits(token) })
	login := &cliproxyauth.Auth{Metadata: map[string]any{"access_token": token}}
	if got := ClaudeCacheDefault(nil, login); got != "1h" {
		t.Fatalf("ordinary login default = %q, want 1h", got)
	}
	recordClaudeAccountCredits(login, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
	for _, tt := range []struct {
		name, mode, configured, want string
	}{
		{"credits default", "", "", "5m"},
		{"explicit hour on credits", "", "1h", "1h"},
		{"explicit five minutes", "", "5m", "5m"},
		{"uncloaked", "never", "1h", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{ClaudeKey: []config.ClaudeKey{{
				APIKey: token,
				Cloak:  &config.CloakConfig{Mode: tt.mode, CacheTTL: tt.configured},
			}}}
			if got := ClaudeCacheDefault(cfg, login); got != tt.want {
				t.Fatalf("default = %q, want %q", got, tt.want)
			}
		})
	}
	for _, auth := range []*cliproxyauth.Auth{nil, {Attributes: map[string]string{"api_key": "test-key"}}} {
		if got := ClaudeCacheDefault(nil, auth); got != "" {
			t.Fatalf("ineligible default = %q, want empty", got)
		}
	}
}

func TestClaudeAnswerBillingMode(t *testing.T) {
	const token = "sk-ant-oat01-billing-mode-test"
	t.Cleanup(func() { forgetClaudeCredits(token) })
	login := &cliproxyauth.Auth{Metadata: map[string]any{"access_token": token}}
	override := &cliproxyauth.Auth{Metadata: login.Metadata, Attributes: map[string]string{"header:Authorization": "Bearer other"}}
	recordClaudeAccountCredits(login, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
	for _, tt := range []struct {
		name                   string
		auth                   *cliproxyauth.Auth
		unified, overage, want string
	}{
		{"included despite latest credits state", login, " Allowed ", "", "included"},
		{"included warning", login, "ALLOWED_WARNING", "allowed", "included"},
		{"credits", login, "rejected", "allowed", "usage_credits"},
		{"credits warning", login, "rejected", "allowed_warning", "usage_credits"},
		{"overage rejected", login, "rejected", "rejected", ""},
		{"missing overage", login, "rejected", "", ""},
		{"missing unified", login, "", "allowed", ""},
		{"unknown unified", login, "unknown", "allowed", ""},
		{"unknown overage", login, "rejected", "unknown", ""},
		{"credential header override", override, "allowed", "", ""},
		{"missing credential", &cliproxyauth.Auth{}, "allowed", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mode, ok := ClaudeAnswerBillingMode(tt.auth, tt.unified, tt.overage)
			if mode != tt.want || ok != (tt.want != "") {
				t.Fatalf("billing = (%q, %t), want (%q, %t)", mode, ok, tt.want, tt.want != "")
			}
		})
	}
	if got := ClaudeCacheDefault(nil, login); got != "5m" {
		t.Fatalf("classifying answers changed latest credits default to %q", got)
	}
}

// Only an affirmative answer is known: credits (rejected + overage allowed/allowed_warning) or within the plan
// (allowed/allowed_warning). Everything else changes nothing.
func TestClaudeCreditsStateFromHeaders(t *testing.T) {
	for _, c := range []struct {
		name             string
		headers          map[string]string
		onCredits, known bool
	}{
		{"served from credits", claudeCreditsHeadersOnCredits, true, true},
		{"credits with a warning", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed_warning"}, true, true},
		{"within the plan, credits allowed", claudeCreditsHeadersWithinPlan, false, true},
		{"within the plan with a warning", map[string]string{"Anthropic-Ratelimit-Unified-Status": "allowed_warning", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed"}, false, true},
		{"within the plan, no overage status", map[string]string{"Anthropic-Ratelimit-Unified-Status": "allowed"}, false, true},
		{"Issue #5915: rejected, overage rejected, org_spend_cap_reached", claudeCreditsHeadersIssue5915, false, false},
		{"rejected without an overage status", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected"}, false, false},
		{"rejected/rejected", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "rejected"}, false, false},
		{"rejected, overage unknown", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "paused"}, false, false},
		{"org_spend_cap_reached alone", map[string]string{"Anthropic-Ratelimit-Unified-Overage-Disabled-Reason": "org_spend_cap_reached"}, false, false},
		{"unknown unified status", map[string]string{"Anthropic-Ratelimit-Unified-Status": "throttled", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed"}, false, false},
		{"no unified status", map[string]string{"Anthropic-Ratelimit-Unified-Overage-Status": "allowed"}, false, false},
		{"empty headers", map[string]string{}, false, false},
		{"no headers", nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var h http.Header
			if c.headers != nil {
				h = claudeCreditsHeader(c.headers)
			}
			onCredits, known := claudeCreditsStateFromHeaders(h)
			if onCredits != c.onCredits || known != c.known {
				t.Fatalf("got onCredits=%v known=%v, want %v %v", onCredits, known, c.onCredits, c.known)
			}
		})
	}
}

// An answer that states nothing affirmatively leaves the state alone, from credits and from within the plan.
func TestClaudeAccountCreditsStateAndLog(t *testing.T) {
	hook := logtest.NewGlobal()
	defer hook.Reset()
	previousLevel := log.GetLevel()
	log.SetLevel(log.InfoLevel)
	defer log.SetLevel(previousLevel)

	const bearer = "sk-ant-oat01-credits-state-and-log"
	auth := &cliproxyauth.Auth{ID: "claude-credits-state-and-log", Metadata: map[string]any{"access_token": bearer}}
	defer forgetClaudeCredits(bearer)
	fp := claudeFingerprintPolicy{ProfileClaudeCodeCLI: true}
	lines := func() int {
		n := 0
		for _, e := range hook.AllEntries() {
			if strings.Contains(e.Message, auth.ID) {
				n++
			}
			if strings.Contains(e.Message, bearer) {
				t.Fatalf("a log line names the bearer: %s", e.Message)
			}
		}
		return n
	}
	unchanged := []map[string]string{
		claudeCreditsHeadersIssue5915,
		{"Anthropic-Ratelimit-Unified-Status": "rejected"},
		{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "rejected"},
		{"Anthropic-Ratelimit-Unified-Status": "throttled"},
		{},
	}

	if !claudeAdds1hCacheTTL(fp, true, auth, "") {
		t.Fatal("unknown state: want the 1-hour cache, as before")
	}
	for _, h := range unchanged {
		recordClaudeAccountCredits(auth, claudeCreditsHeader(h))
		if !claudeAdds1hCacheTTL(fp, true, auth, "") {
			t.Fatalf("unknown state after %v: want the 1-hour cache", h)
		}
	}
	recordClaudeAccountCredits(auth, claudeCreditsHeader(claudeCreditsHeadersWithinPlan))
	if !claudeAdds1hCacheTTL(fp, true, auth, "") || lines() != 0 {
		t.Fatalf("within the plan from unknown: want 1h and no line, got %v and %d", claudeAdds1hCacheTTL(fp, true, auth, ""), lines())
	}
	for _, h := range unchanged {
		recordClaudeAccountCredits(auth, claudeCreditsHeader(h))
		if !claudeAdds1hCacheTTL(fp, true, auth, "") {
			t.Fatalf("within the plan, then %v: want the 1-hour cache still", h)
		}
	}
	recordClaudeAccountCredits(auth, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
	recordClaudeAccountCredits(auth, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
	if claudeAdds1hCacheTTL(fp, true, auth, "") || lines() != 1 {
		t.Fatalf("on credits: want no 1h and one line, got %v and %d", claudeAdds1hCacheTTL(fp, true, auth, ""), lines())
	}
	for _, h := range unchanged {
		recordClaudeAccountCredits(auth, claudeCreditsHeader(h))
		if claudeAdds1hCacheTTL(fp, true, auth, "") {
			t.Fatalf("on credits, then %v: the state changed", h)
		}
	}
	recordClaudeAccountCredits(auth, claudeCreditsHeader(claudeCreditsHeadersWithinPlan))
	if !claudeAdds1hCacheTTL(fp, true, auth, "") || lines() != 2 {
		t.Fatalf("back within the plan: want 1h and a second line, got %v and %d", claudeAdds1hCacheTTL(fp, true, auth, ""), lines())
	}
	if claudeAdds1hCacheTTL(claudeFingerprintPolicy{}, true, auth, "") {
		t.Fatal("without the Claude Code fingerprint there is never a 1h")
	}
}

// The state belongs to the account the bearer bills to, keyed by a one-way fingerprint of the bearer: a login and a
// configured key with the same bearer share it; another bearer, or a replaced token under the same auth ID, does not.
func TestClaudeCreditsStateIsPerBearer(t *testing.T) {
	const shared, other, replaced = "sk-ant-oat01-credits-shared", "sk-ant-oat01-credits-other", "sk-ant-oat01-credits-replaced"
	defer forgetClaudeCredits(shared, other, replaced)
	fp := claudeFingerprintPolicy{ProfileClaudeCodeCLI: true}

	if key := claudeCreditsAccountKey(shared); key == "" || strings.Contains(key, shared) || key != claudeCreditsAccountKey(" "+shared+" ") {
		t.Fatalf("key %q: want a fingerprint of the bearer, not the bearer", key)
	}
	if claudeCreditsAccountKey("") != "" {
		t.Fatal("no bearer: want no key")
	}

	login := &cliproxyauth.Auth{ID: "claude-login.json", Provider: "claude", Metadata: map[string]any{"access_token": shared}}
	key := &cliproxyauth.Auth{ID: "claude:apikey:shared", Provider: "claude", Attributes: map[string]string{"api_key": shared}}
	otherLogin := &cliproxyauth.Auth{ID: "claude-other.json", Provider: "claude", Metadata: map[string]any{"access_token": other}}

	recordClaudeAccountCredits(login, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
	if claudeAdds1hCacheTTL(fp, true, login, "") || claudeAdds1hCacheTTL(fp, true, key, "") {
		t.Fatal("same bearer as a login and as a configured key: want both on credits")
	}
	if !claudeAdds1hCacheTTL(fp, true, otherLogin, "") {
		t.Fatal("one account's credits changed another's decision")
	}
	// The key's answer within the plan brings the login back too: one account.
	recordClaudeAccountCredits(key, claudeCreditsHeader(claudeCreditsHeadersWithinPlan))
	if !claudeAdds1hCacheTTL(fp, true, login, "") {
		t.Fatal("the configured key's answer within the plan did not reach the login with the same bearer")
	}
	recordClaudeAccountCredits(login, claudeCreditsHeader(claudeCreditsHeadersOnCredits))

	// A replaced token under the same auth filename starts unknown: the hour, until its own answer.
	login.Metadata["access_token"] = replaced
	if !claudeAdds1hCacheTTL(fp, true, login, "") {
		t.Fatal("a replaced token under the same auth ID inherited the old token's credits")
	}
	recordClaudeAccountCredits(login, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
	if claudeAdds1hCacheTTL(fp, true, login, "") {
		t.Fatal("the replaced token's own answer on credits was not kept")
	}
}

// claudeCreditsServer answers like Anthropic with the headers set for the next answer, and keeps the last body.
type claudeCreditsServer struct {
	mu     sync.Mutex
	answer map[string]string
	status int
	seen   string
	*httptest.Server
}

func newClaudeCreditsServer(t *testing.T) *claudeCreditsServer {
	s := &claudeCreditsServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.seen = string(body)
		for k, v := range s.answer {
			w.Header().Set(k, v)
		}
		status := s.status
		s.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		case status != 0:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"Fable usage window rejected."}}`))
		case strings.Contains(r.Header.Get("Accept"), "text/event-stream") || strings.Contains(string(body), `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-5\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","model":"claude-sonnet-5","role":"assistant","content":[{"type":"text","text":"ok"}]}`))
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *claudeCreditsServer) next(answer map[string]string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer, s.status, s.seen = answer, status, ""
}

func (s *claudeCreditsServer) body() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen
}

// With no configured TTL, a credits answer switches ordinary turns to 5m until an answer within the plan.
// An inconclusive answer keeps the current state. Configured TTLs take precedence on both request paths.
func TestClaudeExecutor_NoOneHourCacheWhileOnCredits(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "execute"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			server := newClaudeCreditsServer(t)
			token := "sk-ant-oat-credits-cache-" + name
			defer forgetClaudeCredits(token)
			auth := &cliproxyauth.Auth{
				ID:         "auth-credits-cache-" + name,
				Metadata:   claudeOAuthTestMetadata(),
				Attributes: map[string]string{"api_key": token, "base_url": server.URL},
			}
			executor := NewClaudeExecutor(&config.Config{ClaudeKey: []config.ClaudeKey{{APIKey: token}}})

			turn := func(answer map[string]string, status int, model, payload string) (string, error) {
				t.Helper()
				server.next(answer, status)
				req := cliproxyexecutor.Request{Model: model, Payload: []byte(payload)}
				opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Headers: http.Header{}}
				var err error
				if stream {
					var result *cliproxyexecutor.StreamResult
					result, err = executor.ExecuteStream(context.Background(), auth, req, opts)
					if err == nil {
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								err = chunk.Err
							}
						}
					}
				} else {
					_, err = executor.Execute(context.Background(), auth, req, opts)
				}
				return server.body(), err
			}
			ok := func(answer map[string]string, payload string) string {
				t.Helper()
				wire, err := turn(answer, 0, "claude-sonnet-5", payload)
				if err != nil {
					t.Fatalf("turn: %v", err)
				}
				return wire
			}
			plain := `{"model":"claude-sonnet-5","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`
			withSystem := `{"model":"claude-sonnet-5","max_tokens":20,"system":"be brief","tools":[{"name":"t","description":"d","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"again"}]}`

			// Unknown until the first answer: as today, the hour.
			if wire := ok(claudeCreditsHeadersOnCredits, plain); !strings.Contains(wire, `"ttl":"1h"`) {
				t.Fatalf("first turn, state unknown: want the 1-hour ttl, sent %s", wire)
			}
			// That answer said credits: the next normal turns have breakpoints, none with a ttl anywhere.
			for _, payload := range []string{plain, withSystem} {
				wire := ok(claudeCreditsHeadersOnCredits, payload)
				if strings.Contains(wire, `"ttl"`) || !strings.Contains(wire, `"cache_control"`) {
					t.Fatalf("turn after an answer on credits: want breakpoints without a ttl, sent %s", wire)
				}
			}
			// Issue #5915's refusal on another model of the same account: an error, and it states nothing about
			// credits, so the account stays on credits.
			fable := strings.Replace(plain, "claude-sonnet-5", "claude-fable-5-1", 1)
			if _, err := turn(claudeCreditsHeadersIssue5915, http.StatusTooManyRequests, "claude-fable-5-1", fable); err == nil {
				t.Fatal("the #5915 refusal: want an error")
			}
			if wire := ok(claudeCreditsHeadersWithinPlan, plain); strings.Contains(wire, `"ttl"`) {
				t.Fatalf("turn after the #5915 refusal while on credits: want no ttl, sent %s", wire)
			}
			// That answer was within the plan: the hour again.
			if wire := ok(claudeCreditsHeadersWithinPlan, withSystem); !strings.Contains(wire, `"ttl":"1h"`) {
				t.Fatalf("turn after an answer within the plan: want the 1-hour ttl, sent %s", wire)
			}

			ok(claudeCreditsHeadersOnCredits, plain)
			for _, cacheTTL := range []string{config.ClaudeCloakCacheTTL1h, config.ClaudeCloakCacheTTL5m} {
				executor = NewClaudeExecutor(&config.Config{ClaudeKey: []config.ClaudeKey{{
					APIKey: token,
					Cloak:  &config.CloakConfig{CacheTTL: cacheTTL},
				}}})
				wire := ok(claudeCreditsHeadersOnCredits, withSystem)
				if !strings.Contains(wire, `"cache_control"`) {
					t.Fatalf("configured %s on credits: no cache breakpoints, sent %s", cacheTTL, wire)
				}
				if cacheTTL == config.ClaudeCloakCacheTTL1h && !strings.Contains(wire, `"ttl":"1h"`) ||
					cacheTTL == config.ClaudeCloakCacheTTL5m && strings.Contains(wire, `"ttl"`) {
					t.Fatalf("configured %s on credits: unexpected cache TTL, sent %s", cacheTTL, wire)
				}
			}
		})
	}
}

// A count_tokens answer states the account's credits like any other answer.
func TestClaudeExecutor_CountTokensAnswerUpdatesCredits(t *testing.T) {
	server := newClaudeCreditsServer(t)
	const token = "sk-ant-oat-credits-count-tokens"
	defer forgetClaudeCredits(token)
	auth := &cliproxyauth.Auth{
		ID:         "auth-credits-count-tokens",
		Metadata:   claudeOAuthTestMetadata(),
		Attributes: map[string]string{"api_key": token, "base_url": server.URL},
	}
	executor := NewClaudeExecutor(&config.Config{ClaudeKey: []config.ClaudeKey{{APIKey: token}}})
	fp := claudeFingerprintPolicy{ProfileClaudeCodeCLI: true}
	count := func(answer map[string]string) {
		t.Helper()
		server.next(answer, 0)
		_, err := executor.countTokensUpstream(context.Background(), auth, cliproxyexecutor.Request{
			Model:   "claude-sonnet-5",
			Payload: []byte(`{"model":"claude-sonnet-5","messages":[{"role":"user","content":"hello"}]}`),
		}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Headers: http.Header{}})
		if err != nil {
			t.Fatalf("countTokensUpstream: %v", err)
		}
		if !strings.Contains(server.body(), "hello") {
			t.Fatal("count_tokens did not reach the server")
		}
	}

	count(claudeCreditsHeadersOnCredits)
	if claudeAdds1hCacheTTL(fp, true, auth, "") {
		t.Fatal("count_tokens answer on credits: the account still gets the 1-hour cache")
	}
	server.next(claudeCreditsHeadersOnCredits, 0)
	if _, err := executor.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "claude-sonnet-5", Payload: []byte(`{"model":"claude-sonnet-5","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`)}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Headers: http.Header{}}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if wire := server.body(); strings.Contains(wire, `"ttl"`) {
		t.Fatalf("turn after a count_tokens answer on credits: want no ttl, sent %s", wire)
	}
	count(claudeCreditsHeadersWithinPlan)
	if !claudeAdds1hCacheTTL(fp, true, auth, "") {
		t.Fatal("count_tokens answer within the plan: want the 1-hour cache back")
	}
}

// A route whose configuration sets its own credential header takes no part: an answer through it records nothing,
// for its own token or the one the header carries, and its decision is as before this change (the hour), whatever the
// state of either token. Every credential header counts; another header does not.
func TestClaudeCreditsCredentialHeaderOverride(t *testing.T) {
	const own, other = "sk-ant-oat01-credits-override-own", "sk-ant-oat01-credits-override-other"
	defer forgetClaudeCredits(own, other)
	fp := claudeFingerprintPolicy{ProfileClaudeCodeCLI: true}
	direct := &cliproxyauth.Auth{ID: "claude-override-other.json", Metadata: map[string]any{"access_token": other}}

	for _, header := range []string{"Authorization", "authorization", "X-Api-Key", "Proxy-Authorization", "Api-Key", "X-Goog-Api-Key"} {
		overridden := &cliproxyauth.Auth{ID: "claude-override-own.json", Metadata: map[string]any{"access_token": own},
			Attributes: map[string]string{"header:" + header: "Bearer " + other}}
		if claudeCreditsBearer(overridden) != "" {
			t.Fatalf("header %s: the route still takes part", header)
		}
		recordClaudeAccountCredits(overridden, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
		if claudeAccountOnCredits(direct) || claudeAccountOnCredits(&cliproxyauth.Auth{Metadata: map[string]any{"access_token": own}}) {
			t.Fatalf("header %s: an answer through the overridden route changed a state", header)
		}
		// Either token on credits: the overridden route still adds the hour, as before.
		recordClaudeAccountCredits(direct, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
		recordClaudeAccountCredits(&cliproxyauth.Auth{Metadata: map[string]any{"access_token": own}}, claudeCreditsHeader(claudeCreditsHeadersOnCredits))
		if !claudeAdds1hCacheTTL(fp, true, overridden, "") {
			t.Fatalf("header %s: the overridden route follows a credits state", header)
		}
		forgetClaudeCredits(own, other)
	}
	// An empty value is not sent, and another header is no credential: the route takes part.
	for _, attrs := range []map[string]string{{"header:Authorization": " "}, {"header:X-Custom": "Bearer " + other}} {
		route := &cliproxyauth.Auth{ID: "claude-override-none.json", Metadata: map[string]any{"access_token": own}, Attributes: attrs}
		if claudeCreditsBearer(route) != own {
			t.Fatalf("%v: the route should sign with its own token", attrs)
		}
	}
}

// Through the executor: a route whose Authorization header carries another login's token sends that token, records
// nothing from the answer, and keeps the hour, streamed and not.
func TestClaudeExecutor_CredentialHeaderOverrideKeepsTheHour(t *testing.T) {
	for _, stream := range []bool{false, true} {
		server := newClaudeCreditsServer(t)
		own, other := "sk-ant-oat-credits-override-own-"+fmt.Sprint(stream), "sk-ant-oat-credits-override-other-"+fmt.Sprint(stream)
		defer forgetClaudeCredits(own, other)
		auth := &cliproxyauth.Auth{ID: "auth-credits-override", Metadata: claudeOAuthTestMetadata(),
			Attributes: map[string]string{"api_key": own, "base_url": server.URL, "header:Authorization": "Bearer " + other}}
		executor := NewClaudeExecutor(&config.Config{ClaudeKey: []config.ClaudeKey{{APIKey: own}}})
		for i := 0; i < 2; i++ {
			server.next(claudeCreditsHeadersOnCredits, 0)
			req := cliproxyexecutor.Request{Model: "claude-sonnet-5", Payload: []byte(`{"model":"claude-sonnet-5","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`)}
			opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Headers: http.Header{}}
			if stream {
				result, err := executor.ExecuteStream(context.Background(), auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for range result.Chunks {
				}
			} else if _, err := executor.Execute(context.Background(), auth, req, opts); err != nil {
				t.Fatal(err)
			}
			if wire := server.body(); !strings.Contains(wire, `"ttl":"1h"`) {
				t.Fatalf("stream %v, turn %d: the overridden route lost the hour: %s", stream, i, wire)
			}
		}
		for _, token := range []string{own, other} {
			if claudeAccountOnCredits(&cliproxyauth.Auth{Metadata: map[string]any{"access_token": token}}) {
				t.Fatalf("stream %v: an answer through the overridden route was recorded", stream)
			}
		}
	}
}

// The hour is part of Claude Code's disguise: with cloaking off for the account ("never", "uncloak") the executor adds
// no hour, whether the client placed a bare marker of its own or none; with the default cloaking it adds it in both
// cases. ClaudeAdds1hCacheTTL, which contract 2 reads, gives the same decision. Streamed and not.
func TestClaudeExecutor_NoHourWithoutCloaking(t *testing.T) {
	bare := `{"model":"claude-sonnet-5","max_tokens":20,"tools":[{"name":"colour","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"Which colour?"}]}`
	none := `{"model":"claude-sonnet-5","max_tokens":20,"tools":[{"name":"colour","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"Which colour?"}]}`
	for _, mode := range []string{"", "never", "uncloak"} {
		for _, stream := range []bool{false, true} {
			server := newClaudeCreditsServer(t)
			token := fmt.Sprintf("sk-ant-oat-credits-cloak-%s-%v", mode, stream)
			defer forgetClaudeCredits(token)
			attrs := map[string]string{"api_key": token, "base_url": server.URL}
			if mode != "" {
				attrs["cloak_mode"] = mode
			}
			auth := &cliproxyauth.Auth{ID: "auth-credits-cloak", Metadata: claudeOAuthTestMetadata(), Attributes: attrs}
			cfg := &config.Config{ClaudeKey: []config.ClaudeKey{{APIKey: token}}}
			executor := NewClaudeExecutor(cfg)
			wantHour := mode == ""
			if got := ClaudeAdds1hCacheTTL(cfg, auth); got != wantHour {
				t.Fatalf("cloak_mode %q: ClaudeAdds1hCacheTTL %v, want %v", mode, got, wantHour)
			}
			for name, payload := range map[string]string{"a bare client marker": bare, "no client marker": none} {
				server.next(claudeCreditsHeadersWithinPlan, 0)
				req := cliproxyexecutor.Request{Model: "claude-sonnet-5", Payload: []byte(payload)}
				opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, Headers: http.Header{}}
				if stream {
					result, err := executor.ExecuteStream(context.Background(), auth, req, opts)
					if err != nil {
						t.Fatal(err)
					}
					for range result.Chunks {
					}
				} else if _, err := executor.Execute(context.Background(), auth, req, opts); err != nil {
					t.Fatal(err)
				}
				wire := server.body()
				if hour := strings.Contains(wire, `"ttl":"1h"`); hour != wantHour {
					t.Fatalf("cloak_mode %q, stream %v, %s: the hour %v, want %v: %s", mode, stream, name, hour, wantHour, wire)
				}
			}
		}
	}
}
