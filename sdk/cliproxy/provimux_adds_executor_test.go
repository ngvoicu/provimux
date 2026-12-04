package cliproxy

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// The listing and the wire share the Claude executor's cache policy.
// The review's two cases: a Kimi login with the claude-code-cli fingerprint, asked in Claude's format; and a Claude
// login whose token is a configured Claude key's that has that fingerprint. Each lists {"cache.retention":"1h"} and
// sends the 1-hour ttl on an ordinary turn, streamed or not. Without the fingerprint, each lists {} and sends none.
// Then usage credits: after an answer that says the Claude login draws on credits, it lists {} and the next turns,
// streamed or not, carry no 1-hour ttl; after an answer within the plan, {"cache.retention":"1h"} and the hour again.
func TestProvimuxAddsFollowTheExecutor(t *testing.T) {
	t.Run("a fingerprinted Claude login on usage credits and back", provimuxAddsFollowCredits)
	for _, c := range []struct {
		name, login, model string
		fingerprint        bool
	}{
		{"a Kimi login with the fingerprint", "kimi", "provimux-test-kimi", true},
		{"a Kimi login without it", "kimi", "provimux-test-kimi", false},
		{"a Claude login whose token is a fingerprinted key's", "claude", "provimux-test-claude-login", true},
		{"a Claude login whose token is no key's", "claude", "provimux-test-claude-login", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := sentMatrixConfig
			if c.login == "claude" && c.fingerprint {
				cfg = strings.Replace(cfg, "api-key: sk-provimux-test-claude-key", "api-key: provimux-test-claude-token\n          fingerprint-profile: claude-code-cli", 1)
			}
			h := newSentHarness(t, cfg)
			account := sentLogins(t, h)[c.login]
			if c.login == "kimi" && c.fingerprint {
				account.Attributes["fingerprint_profile"] = "claude-code-cli"
				if _, err := h.service.coreManager.Update(t.Context(), account); err != nil {
					t.Fatal(err)
				}
			}
			var listed struct {
				Data []struct {
					ID       string `json:"id"`
					Accounts []struct {
						Provider string `json:"provider"`
						Forecast *struct {
							Adds map[string]string `json:"adds"`
						} `json:"forecast"`
					} `json:"accounts"`
				} `json:"data"`
			}
			request, _ := http.NewRequest(http.MethodGet, h.server.URL+"/v1/models", nil)
			request.Header.Set("Authorization", "Bearer "+sentClientKey)
			request.Header.Set(handlers.ProvimuxProtocolHeader, "3")
			response, err := h.server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || moejson.Unmarshal(body, &listed) != nil {
				t.Fatalf("protocol-3 models: %d %s", response.StatusCode, body)
			}
			var adds map[string]string
			found := false
			for _, model := range listed.Data {
				if model.ID != c.model {
					continue
				}
				for _, row := range model.Accounts {
					if row.Provider == c.login && row.Forecast != nil {
						adds, found = row.Forecast.Adds, true
					}
				}
			}
			if !found || adds == nil {
				t.Fatalf("no %s row with adds for %s", c.login, c.model)
			}
			if states := adds["cache.retention"] == "1h"; states != c.fingerprint || (!c.fingerprint && len(adds) != 0) {
				t.Fatalf("adds %v, want the 1-hour cache: %v", adds, c.fingerprint)
			}
			var wire string
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				wire = string(body)
				return h.stand.RoundTrip(r)
			}))
			for _, stream := range []bool{false, true} {
				wire = ""
				answer := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, c.model, stream), nil)
				if answer.status != http.StatusOK || wire == "" {
					t.Fatalf("stream %v: HTTP %d, sent %q", stream, answer.status, wire)
				}
				if sent := strings.Contains(wire, `"ttl":"1h"`); sent != c.fingerprint {
					t.Fatalf("stream %v: the wire carries the 1-hour ttl: %v, adds states %v", stream, sent, adds)
				}
			}
		})
	}
}

// Answer headers in the shape Anthropic sends them: the plan's quota spent, the answer served from credits; and within
// the plan, credits allowed but not drawn on.
var (
	provimuxOnCreditsHeaders = map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "rejected",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "seven_day",
		"Anthropic-Ratelimit-Unified-7d-Status":            "rejected",
		"Anthropic-Ratelimit-Unified-7d-Utilization":       "1.0",
		"Anthropic-Ratelimit-Unified-Overage-Status":       "allowed",
		"Anthropic-Ratelimit-Unified-Overage-Utilization":  "0.07",
	}
	provimuxWithinPlanHeaders = map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "allowed",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "five_hour",
		"Anthropic-Ratelimit-Unified-5h-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-7d-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-Overage-Status":       "allowed",
	}
)

func provimuxAddsFollowCredits(t *testing.T) {
	const model = "provimux-test-claude-login"
	cfg := strings.Replace(sentMatrixConfig, "api-key: sk-provimux-test-claude-key", "api-key: provimux-test-claude-token\n          fingerprint-profile: claude-code-cli", 1)
	h := newSentHarness(t, cfg)
	sentLogins(t, h)
	listedAdds := func() map[string]string {
		t.Helper()
		var listed struct {
			Data []struct {
				ID       string `json:"id"`
				Accounts []struct {
					Provider string `json:"provider"`
					Forecast *struct {
						Adds map[string]string `json:"adds"`
					} `json:"forecast"`
				} `json:"accounts"`
			} `json:"data"`
		}
		request, _ := http.NewRequest(http.MethodGet, h.server.URL+"/v1/models", nil)
		request.Header.Set("Authorization", "Bearer "+sentClientKey)
		request.Header.Set(handlers.ProvimuxProtocolHeader, "3")
		response, err := h.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || moejson.Unmarshal(body, &listed) != nil {
			t.Fatalf("protocol-3 models: %d %s", response.StatusCode, body)
		}
		for _, m := range listed.Data {
			if m.ID != model {
				continue
			}
			for _, row := range m.Accounts {
				if row.Provider == "claude" && row.Forecast != nil && row.Forecast.Adds != nil {
					return row.Forecast.Adds
				}
			}
		}
		t.Fatalf("no claude row with adds for %s", model)
		return nil
	}
	var answer map[string]string
	var wire string
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		wire = string(body)
		response, err := h.stand.RoundTrip(r)
		if err == nil && response != nil {
			for k, v := range answer {
				response.Header.Set(k, v)
			}
		}
		return response, err
	}))
	turn := func(stream bool) bool {
		t.Helper()
		wire = ""
		got := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, model, stream), nil)
		if got.status != http.StatusOK || wire == "" {
			t.Fatalf("stream %v: HTTP %d, sent %q", stream, got.status, wire)
		}
		return strings.Contains(wire, `"ttl":"1h"`)
	}

	// Unknown until an answer says: the hour, listed and sent. That answer says credits.
	answer = provimuxOnCreditsHeaders
	if adds := listedAdds(); adds["cache.retention"] != "1h" {
		t.Fatalf("before any answer: adds %v, want the 1-hour cache", adds)
	}
	if !turn(false) {
		t.Fatal("before any answer: the turn went out without the 1-hour ttl")
	}
	// On credits: {"cache.retention":"5m"} and no 1-hour ttl on the wire, streamed or not.
	if adds := listedAdds(); adds["cache.retention"] != "5m" || len(adds) != 1 {
		t.Fatalf("on credits: adds %v, want {\"cache.retention\":\"5m\"}", adds)
	}
	for _, stream := range []bool{false, true} {
		if turn(stream) {
			t.Fatalf("on credits, stream %v: the wire carries the 1-hour ttl while adds states 5m", stream)
		}
	}
	// One answer within the plan (the last turn's answer is still on credits; this turn's is within it).
	answer = provimuxWithinPlanHeaders
	if turn(true) {
		t.Fatal("the turn after an answer on credits carries the 1-hour ttl")
	}
	if adds := listedAdds(); adds["cache.retention"] != "1h" {
		t.Fatalf("back within the plan: adds %v, want the 1-hour cache", adds)
	}
	for _, stream := range []bool{false, true} {
		if !turn(stream) {
			t.Fatalf("back within the plan, stream %v: no 1-hour ttl on the wire while adds states it", stream)
		}
	}
}

// adds never claims what a payload rule can change: with a rule that can remove or change a cache_control or its ttl
// (the review's filter, an override of a ttl, of a whole cache_control or of a whole message, a filter of
// prompt_cache_options) that can apply to the login's requests, both lists state null (unknown) for the fingerprinted
// Claude login; with a rule beside the cache fields (temperature, metadata.throttle_group, whose name holds "ttl" but
// no cache field), or one limited to a protocol Claude's executor never passes, the hour, and the wire carries it on
// every breakpoint.
// Streamed and not.
func TestProvimuxAddsWithPayloadRules(t *testing.T) {
	const model = "provimux-test-claude-login"
	for _, c := range []struct {
		name, rules  string
		hour, noHour bool // noHour: the wire carries no 1-hour ttl at all
	}{
		{"the review's filter of the ttls", "payload:\n  filter:\n    - models:\n        - name: \"*\"\n      params:\n        - system.1.cache_control.ttl\n        - messages.0.content.1.cache_control.ttl\n", false, true},
		{"the review's filter of the ttls, colon-prefixed", "payload:\n  filter:\n    - models:\n        - name: \"*\"\n      params:\n        - \":system.1.cache_control.ttl\"\n        - \":messages.0.content.1.cache_control.ttl\"\n", false, true},
		{"an override of a ttl", "payload:\n  override:\n    - models:\n        - name: \"*\"\n      params:\n        \"system.0.cache_control.ttl\": 5m\n", false, false},
		{"an override of a whole message", "payload:\n  override-raw:\n    - models:\n        - name: \"provimux-test-claude-*\"\n      params:\n        \"messages.0\": '{\"role\":\"user\",\"content\":\"provimux-test\"}'\n", false, false},
		// The same rule on another protocol than Claude's: it cannot apply, and the hour is stated and sent.
		{"an override of a whole message on Codex's protocol", "payload:\n  override-raw:\n    - models:\n        - name: \"*\"\n          protocol: codex\n      params:\n        \"messages.0\": '{\"role\":\"user\",\"content\":\"provimux-test\"}'\n", true, false},
		{"a filter beside the breakpoints", "payload:\n  filter:\n    - models:\n        - name: \"*\"\n      params:\n        - temperature\n", true, false},
		{"an override of metadata.throttle_group (holds no ttl)", codexRule("override", `"metadata.throttle_group": low`), true, false},
		{"an override of temperature", codexRule("override", `temperature: 0.5`), true, false},
		{"an override-raw of a whole cache_control", codexRule("override-raw", `"system.0.cache_control": '{"type":"ephemeral","ttl":"5m"}'`), false, false},
		{"a filter of the client's prompt_cache_options", codexRule("filter", "- prompt_cache_options"), false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := strings.Replace(sentMatrixConfig, "api-key: sk-provimux-test-claude-key", "api-key: provimux-test-claude-token\n          fingerprint-profile: claude-code-cli", 1) + c.rules
			h := newSentHarness(t, cfg)
			sentLogins(t, h)
			var wire string
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				wire = string(body)
				return h.stand.RoundTrip(r)
			}))
			for _, stream := range []bool{false, true} {
				if got, want := provimuxListedAddsText(t, h, model, "claude"), map[bool]string{true: `{"cache.retention":"1h"}`, false: `null`}[c.hour]; got != want {
					t.Fatalf("stream %v: adds %s, want %s", stream, got, want)
				}
				wire = ""
				answer := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, model, stream), nil)
				if answer.status != http.StatusOK || wire == "" {
					t.Fatalf("stream %v: HTTP %d, sent %q", stream, answer.status, wire)
				}
				if c.noHour && strings.Contains(wire, `"ttl":"1h"`) {
					t.Fatalf("stream %v: the rule removes the hour, the wire carries it: %s", stream, wire)
				}
				if c.hour {
					points := creditsBreakpoints(t, wire)
					for i, point := range points {
						if point != "1h" {
							t.Fatalf("stream %v: adds states the hour, breakpoint %d of %d carries %q: %s", stream, i, len(points), point, wire)
						}
					}
					if len(points) == 0 {
						t.Fatalf("stream %v: adds states the hour, the wire has no breakpoint: %s", stream, wire)
					}
				}
			}
		})
	}
}

// provimuxListedClaudeAdds reads the adds of the Claude rows under model in protocol-3 GET /v1/models and in
// model-routes, and fails unless every one states the same.
func provimuxListedClaudeAdds(t *testing.T, h *sentHarness, model string) map[string]string {
	t.Helper()
	var entries struct {
		Data []struct {
			ID       string `json:"id"`
			Accounts []struct {
				Provider string `json:"provider"`
				Forecast *struct {
					Adds *map[string]string `json:"adds"`
				} `json:"forecast"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := moejson.Unmarshal(reviewGetV3(t, h, "/v1/models", sentClientKey), &entries); err != nil {
		t.Fatal(err)
	}
	var routes struct {
		Models []struct {
			ID     string `json:"id"`
			Routes []struct {
				Adds *map[string]string `json:"adds"`
			} `json:"routes"`
		} `json:"models"`
	}
	if err := moejson.Unmarshal(reviewGet(t, h, "/v8/management/provimux/model-routes", namesManagementKey), &routes); err != nil {
		t.Fatal(err)
	}
	var seen []string
	var adds map[string]string
	for _, m := range entries.Data {
		for _, row := range m.Accounts {
			if m.ID == model && row.Provider == "claude" && row.Forecast != nil && row.Forecast.Adds != nil {
				seen, adds = append(seen, "protocol-3 "+creditsAddsString(*row.Forecast.Adds)), *row.Forecast.Adds
			}
		}
	}
	routed := 0
	for _, m := range routes.Models {
		for _, row := range m.Routes {
			if m.ID == model && row.Adds != nil {
				seen = append(seen, "model-routes "+creditsAddsString(*row.Adds))
				routed++
			}
		}
	}
	if adds == nil || routed == 0 {
		t.Fatalf("%s: rows with adds missing from a list: %v", model, seen)
	}
	for _, s := range seen {
		if _, got, _ := strings.Cut(s, " "); got != creditsAddsString(adds) {
			t.Fatalf("%s: the lists state two adds: %v", model, seen)
		}
	}
	return adds
}

// provimuxListedAddsText reads the adds of the rows of provider under model in contract 2 (include=entries) and in
// model-routes, as written (null stays null), and fails unless every one states the same. Its result is null or adds
// in creditsAddsString's form.
func provimuxListedAddsText(t *testing.T, h *sentHarness, model, provider string) string {
	t.Helper()
	text := func(raw moejson.RawMessage) string {
		if strings.TrimSpace(string(raw)) == "null" {
			return "null"
		}
		var adds map[string]string
		if err := moejson.Unmarshal(raw, &adds); err != nil {
			t.Fatalf("adds %s: %v", raw, err)
		}
		return creditsAddsString(adds)
	}
	var entries struct {
		Data []struct {
			ID       string `json:"id"`
			Accounts []struct {
				Provider string `json:"provider"`
				Forecast *struct {
					Account string             `json:"account"`
					Adds    moejson.RawMessage `json:"adds"`
				} `json:"forecast"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := moejson.Unmarshal(reviewGetV3(t, h, "/v1/models", sentClientKey), &entries); err != nil {
		t.Fatal(err)
	}
	var routes struct {
		Models []struct {
			ID     string `json:"id"`
			Routes []struct {
				Provider string             `json:"provider"`
				Account  string             `json:"account"`
				Adds     moejson.RawMessage `json:"adds"`
			} `json:"routes"`
		} `json:"models"`
	}
	if err := moejson.Unmarshal(reviewGet(t, h, "/v8/management/provimux/model-routes", namesManagementKey), &routes); err != nil {
		t.Fatal(err)
	}
	var seen []string
	listed := 0
	for _, m := range entries.Data {
		for _, row := range m.Accounts {
			if m.ID == model && row.Provider == provider && row.Forecast != nil && row.Forecast.Account != "" {
				seen = append(seen, "protocol-3 "+text(row.Forecast.Adds))
				listed++
			}
		}
	}
	routed := 0
	for _, m := range routes.Models {
		for _, row := range m.Routes {
			if m.ID == model && row.Account != "" && len(row.Adds) > 0 {
				seen = append(seen, "model-routes "+text(row.Adds))
				routed++
			}
		}
	}
	if listed == 0 || routed == 0 {
		t.Fatalf("%s: rows with adds missing from a list: %v", model, seen)
	}
	_, first, _ := strings.Cut(seen[0], " ")
	for _, s := range seen {
		if _, got, _ := strings.Cut(s, " "); got != first {
			t.Fatalf("%s: the lists state two adds: %v", model, seen)
		}
	}
	return first
}

// A Codex key's adds: {} where the gateway adds nothing and the client's own prompt_cache_options.ttl goes out as
// written, also with a rule beside the cache fields (temperature, metadata.throttle_group: whole components, never a
// substring); null (unknown) where a payload rule can rewrite a cache field: the ttl, the mode, the options whole, the
// retention, a breakpoint marker. The rule here is the one of the executor's
// own test (TestCodexAPIKeyPromptCacheTTLPayloadRules): an override of prompt_cache_options.ttl to 30m, which replaces
// the client's 12h on the wire, so a client reading {} would price the 12h write the request does not get. Both lists,
// streamed and not.
func TestProvimuxAddsCodexWithPayloadRules(t *testing.T) {
	const model = "provimux-test-codex-key"
	for _, c := range []struct {
		name, rules string
		adds, ttl   string // the adds both lists state, and the ttl on the wire
		path, value string // another value the wire carries, where the rule writes one
	}{
		{"no rule", "", "{}", "12h", "", ""},
		{"a filter beside the cache fields", codexRule("filter", "- temperature"), "{}", "12h", "", ""},
		{"an override of metadata.throttle_group (holds no ttl)", codexRule("override", `"metadata.throttle_group": low`), "{}", "12h", "metadata.throttle_group", "low"},
		{"an override of temperature", codexRule("override", `temperature: 0.5`), "{}", "12h", "temperature", "0.5"},
		{"an override of the ttl", codexRule("override", `"prompt_cache_options.ttl": 30m`), "null", "30m", "", ""},
		{"an override of the mode", codexRule("override", `"prompt_cache_options.mode": explicit`), "null", "12h", "prompt_cache_options.mode", "explicit"},
		{"a filter of the options", codexRule("filter", "- prompt_cache_options"), "null", "", "", ""},
		{"a filter of the retention", codexRule("filter", "- prompt_cache_retention"), "null", "12h", "", ""},
		{"a default of a breakpoint marker", codexRule("default", `"input.0.prompt_cache_breakpoint": true`), "null", "12h", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newSentHarness(t, sentMatrixConfig+c.rules)
			sentLogins(t, h)
			var wire string
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				wire = string(body)
				return h.stand.RoundTrip(r)
			}))
			for _, stream := range []bool{false, true} {
				if got := provimuxListedAddsText(t, h, model, "codex"); got != c.adds {
					t.Fatalf("stream %v: adds %s, want %s", stream, got, c.adds)
				}
				figuresValidate(t, figuresContractSchemas(t), "ModelList", reviewGetV3(t, h, "/v1/models", sentClientKey))
				wire = ""
				answer := h.post("/v1/responses", fmt.Sprintf(`{"model":%q,"stream":%t,"input":"provimux-test question","prompt_cache_options":{"ttl":"12h"}}`, model, stream), nil)
				if answer.status != http.StatusOK || wire == "" {
					t.Fatalf("stream %v: HTTP %d, sent %q", stream, answer.status, wire)
				}
				if got := ojson.GetBytes([]byte(wire), "prompt_cache_options.ttl").String(); got != c.ttl {
					t.Fatalf("stream %v: the wire's ttl %q, want %q: %s", stream, got, c.ttl, wire)
				}
				if c.path != "" {
					if got := ojson.GetBytes([]byte(wire), c.path).String(); got != c.value {
						t.Fatalf("stream %v: the wire's %s %q, want %q: %s", stream, c.path, got, c.value, wire)
					}
				}
			}
		})
	}
}

// codexRule is a payload rule of kind (default, override, filter, ...) on every model, with its params as YAML lines.
func codexRule(kind, params string) string {
	return "payload:\n  " + kind + ":\n    - models:\n        - name: \"*\"\n      params:\n        " + params + "\n"
}

func TestProvimuxPathMayReachCacheFields(t *testing.T) {
	for path, want := range map[string]bool{
		"system.1.cache_control.ttl":             true,
		"messages.0.content.1.cache_control.ttl": true,
		"messages.0.content.1.cache_control":     true,
		"tools.0.cache_control.type":             true,
		"cache_control":                          true,
		"system":                                 true,
		"messages":                               true,
		"messages.0":                             true,
		"messages.-1":                            true,
		"messages.0.content":                     true,
		"messages.0.content.0.content":           true,
		"tools":                                  true,
		"*":                                      true,
		"m*":                                     true,
		"messages.*.content.0.text":              true,
		"messages.#.content":                     true,
		"@this":                                  true,
		"":                                       true,
		"messages.0.content.0.text":              false,
		"tools.0.description":                    false,
		"system.0.text":                          false,
		"temperature":                            false,
		"max_*":                                  true,
		"thinking.budget_tokens":                 false,
		"metadata.user_id":                       false,
		"context_management.edits.0.keep.0.ttl":  false,
		":system.1.cache_control.ttl":            true,
		":messages.0.content.1.cache_control.ttl": true,
		"::system":                        true,
		":messages.0":                     true,
		"System.0.Cache_Control":          true,
		"messages.:0.content":             true,
		`system.0."cache_control"`:        true,
		"messages.0.content.0.text|@this": true,
		".system":                         true,
		":messages.0.content.0.text":      false,
		":temperature":                    false,
		// OpenAI's and Codex's cache fields
		"prompt_cache_options.ttl":                  true,
		":prompt_cache_options.ttl":                 true,
		"prompt_cache_options":                      true,
		"prompt_cache_options.mode":                 true,
		"prompt_cache_retention":                    true,
		"Prompt_Cache_Retention":                    true,
		"input":                                     true,
		"input.0":                                   true,
		"input.0.content":                           true,
		"input.0.content.0.prompt_cache_breakpoint": true,
		"input.0.content.0.text":                    false,
		"reasoning.effort":                          false,
		"instructions":                              false,
		// whole components only: a cache field's name inside another key is not one
		"metadata.throttle_group":          false,
		"throttle":                         false,
		"metadata.ttl":                     false,
		"prompt_cache_key":                 false,
		"metadata.cache_controller":        false,
		"prompt_cache_options.breakpoints": true,
		"input.0.prompt_cache_breakpoint":  true,
		"metadata.prompt_cache_retention":  true,
		"Cache_Control.TTL":                true,
	} {
		if got := provimuxPathMayReachCacheFields(path); got != want {
			t.Errorf("%q: %v, want %v", path, got, want)
		}
	}
}

// Both listings and ordinary turns agree on the cache default for cloaked accounts, including on credits.
func TestProvimuxAddsCloakCacheDefault(t *testing.T) {
	const model = "provimux-test-claude-login"
	requests := map[string]string{
		"a bare client marker": `"tools":[{"name":"colour","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"Which colour?"}]`,
		"no client marker":     `"tools":[{"name":"colour","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"Which colour?"}]`,
	}
	for _, tc := range []struct {
		name, mode, cacheTTL string
		onCredits            bool
		wantAdds, wantTTL    string
	}{
		{name: "unset within the plan", wantAdds: `{"cache.retention":"1h"}`, wantTTL: "1h"},
		{name: "unset on credits", onCredits: true, wantAdds: `{"cache.retention":"5m"}`, wantTTL: ""},
		{name: "cloak disabled", mode: "never", wantAdds: `{}`, wantTTL: ""},
		{name: "uncloak", mode: "uncloak", wantAdds: `{}`, wantTTL: ""},
		{name: "5m cache default", cacheTTL: "5m", wantAdds: `{"cache.retention":"5m"}`, wantTTL: ""},
		{name: "5m cache default on credits", cacheTTL: "5m", onCredits: true, wantAdds: `{"cache.retention":"5m"}`, wantTTL: ""},
		{name: "1h cache default", cacheTTL: "1h", wantAdds: `{"cache.retention":"1h"}`, wantTTL: "1h"},
		{name: "1h cache default on credits", cacheTTL: "1h", onCredits: true, wantAdds: `{"cache.retention":"1h"}`, wantTTL: "1h"},
		{name: "cache TTL applies only to cloaked requests", mode: "never", cacheTTL: "1h", wantAdds: `{}`, wantTTL: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A fresh bearer keeps this case's credits state out of the other fixture accounts.
			token := "provimux-test-claude-token-" + rand.Text()
			cfg := strings.Replace(sentMatrixConfig, "api-key: sk-provimux-test-claude-key", "api-key: "+token+"\n          fingerprint-profile: claude-code-cli", 1)
			h := newSentHarness(t, cfg)
			login := sentLogins(t, h)["claude"].Clone()
			login.Metadata["access_token"] = token
			login.Attributes["cloak_mode"] = tc.mode
			login.Attributes["cloak_cache_ttl"] = tc.cacheTTL
			if _, err := h.service.coreManager.Update(t.Context(), login); err != nil {
				t.Fatal(err)
			}
			headers := provimuxWithinPlanHeaders
			if tc.onCredits {
				headers = provimuxOnCreditsHeaders
			}
			var wire string
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				wire = string(body)
				response, err := h.stand.RoundTrip(r)
				if err == nil {
					for key, value := range headers {
						response.Header.Set(key, value)
					}
				}
				return response, err
			}))
			turn := func(stream bool, fields string) string {
				t.Helper()
				wire = ""
				answer := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,%s}`, model, stream, fields), nil)
				if answer.status != http.StatusOK || wire == "" {
					t.Fatalf("stream %v: HTTP %d, sent %q", stream, answer.status, wire)
				}
				return wire
			}
			turn(false, requests["no client marker"])

			wantAdds, wantTTL := tc.wantAdds, tc.wantTTL
			for _, stream := range []bool{false, true} {
				for what, fields := range requests {
					adds := provimuxListedClaudeAdds(t, h, model)
					if got := creditsAddsString(adds); got != wantAdds {
						t.Fatalf("stream %v, %s: adds %s, want %s", stream, what, got, wantAdds)
					}
					wire := turn(stream, fields)
					points := creditsBreakpoints(t, wire)
					if len(points) == 0 {
						t.Fatalf("stream %v, %s: no breakpoint: %s", stream, what, wire)
					}
					for i, point := range points {
						if point != wantTTL {
							t.Fatalf("stream %v, %s: adds %v, breakpoint %d of %d carries %q: %s", stream, what, adds, i, len(points), point, wire)
						}
					}
				}
			}
		})
	}
}
