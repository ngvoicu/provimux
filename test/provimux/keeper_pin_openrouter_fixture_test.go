package provimux

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	openRouterProvider = "openai-compatible-my-router"
	openRouterModel    = "anthropic/claude-haiku-5.5"
	openRouterEntry    = "openrouter/" + openRouterModel
	openRouterBase     = "https://openrouter.ai/api/v1"
	openRouterUsage    = `"usage":{"prompt_tokens":8,"completion_tokens":1,"total_tokens":9,"cost":0.00001,"prompt_tokens_details":{"cached_tokens":4}}`
	openRouterFinish   = `"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop","native_finish_reason":"end_turn"}]`
	openRouterAnswer   = `{"id":"gen-fixture","provider":"Anthropic","object":"chat.completion","model":"` + openRouterModel + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop","native_finish_reason":"end_turn"}],` + openRouterUsage + `}`
	openRouterHead     = `data: {"id":"gen-fixture","provider":"Anthropic","object":"chat.completion.chunk","model":"` + openRouterModel + `",`
	openRouterDone     = "data: [DONE]\r\n\r\n"
	// The usage frame repeats the finish, as OpenRouter's streaming guide shows.
	openRouterUsageFrame = openRouterHead + openRouterFinish + "," + openRouterUsage + "}\r\n\r\n"
	openRouterSSE        = ": OPENROUTER PROCESSING\r\n\r\n: OPENROUTER PROCESSING\r\n\r\n" +
		openRouterHead + `"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}` + "\r\n\r\n" +
		openRouterHead + openRouterFinish + "}\r\n\r\n" + openRouterUsageFrame + openRouterDone
)

var openRouterUpstream = compatUpstream{openRouterProvider, openRouterBase, openRouterModel, openRouterAnswer, openRouterSSE}

func openRouterBody(extra string) string {
	return `{"model":"` + openRouterModel + `","instructions":"system fixture","input":[{"role":"user","content":[{"type":"input_text","text":"keep fixture"}]}],"prompt_cache_key":"` + responsesKeeperSession + `","max_output_tokens":64` + extra + "}"
}

func newOpenRouterFixture(t *testing.T, setup func(*config.Config), edit func(*coreauth.Auth), names ...string) *responsesKeeperFixture {
	t.Helper()
	if len(names) == 0 {
		names = []string{"oa"}
	}
	return newCompatKeeperFixture(t, openRouterUpstream, setup, edit, names...)
}

// openRouterModels configures the fixture's provider with models, and with
// prompt_cache_key sent on.
func openRouterModels(models ...config.OpenAICompatibilityModel) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.OpenAICompatibility = []config.OpenAICompatibility{{Name: "my-router", BaseURL: openRouterBase, SupportPromptCacheKey: true, Models: models}}
	}
}

func openRouterQuote(f *responsesKeeperFixture, body string) string {
	f.t.Helper()
	return f.compatQuote(openRouterEntry, body, responsesKeeperHeaders())
}

// openRouterBodies keeps each request body the peer gets.
func openRouterBodies(f *responsesKeeperFixture) *[]string {
	bodies := &[]string{}
	next := f.peer.reply
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		if req.GetBody != nil { // a guarded send has no second reader
			reader, err := req.GetBody()
			if err != nil {
				f.t.Error(err)
			}
			body, _ := io.ReadAll(reader)
			*bodies = append(*bodies, string(body))
		}
		return next(req, call)
	})
	return bodies
}

func TestKeeperPinOpenRouter(t *testing.T) {
	for name, extra := range map[string]string{"json": "", "stream": `,"stream":true,"n":1`} {
		t.Run(name, func(t *testing.T) {
			f := newOpenRouterFixture(t, nil, nil, "oa", "ob")
			bodies := openRouterBodies(f)
			body := openRouterBody(extra)
			quote := openRouterQuote(f, body)
			ordinary := f.wire.last()
			if sent := (*bodies)[0]; strings.Count(sent, `"cache_control":{"type":"ephemeral"}`) != 2 || ojson.Get(sent, "prompt_cache_options").Exists() {
				t.Fatalf("ordinary body %s", sent)
			}
			for range 2 {
				before := len(f.peer.calls())
				out := f.guarded(responsesKeeperHeaders(), quote, body)
				calls := f.peer.calls()
				if len(calls) != before+1 || !calls[before].guarded || calls[before].token != calls[0].token || calls[before].model != openRouterModel {
					t.Fatalf("arrivals %v, status %d: %s", calls, out.Code, out.Body)
				}
				sent := f.wire.last()
				if sent.Method != "POST" || sent.URL.String() != openRouterBase+"/chat/completions" || sent.Proto != "HTTP/1.1" ||
					sent.Header.Get("Authorization") != "Bearer "+calls[0].token || sent.Header.Get("X-Session-Id") == "" ||
					sent.Header.Get("X-Session-Id") != ordinary.Header.Get("X-Session-Id") {
					t.Fatalf("unexpected wire %s %s %s %v", sent.Method, sent.URL, sent.Proto, sent.Header)
				}
				receipt := responsesReceipt(out)
				if out.Code != 200 || receipt.Get("api").String() != "chat-completions" || receipt.Get("account").String()+`; entry="`+receipt.Get("entry").String()+`"` != quote {
					t.Fatalf("guarded answer %d: %s", out.Code, out.Body)
				}
				requireUnstatedBilling(t, out)
				if name == "stream" {
					requireKeeperResponsesTerminal(t, out.Body.String(), "response.completed")
				}
			}
		})
	}
}

// Pi's ordinary turns come over a websocket, its keeper's over HTTP: both name
// one OpenRouter session, also after the socket reconnects.
func TestKeeperPinOpenRouterWebsocketTurn(t *testing.T) {
	f := newOpenRouterFixture(t, nil, nil)
	headers, body := responsesKeeperHeaders(), openRouterBody("")
	sessions := map[string]bool{}
	for range 2 {
		receipt := f.websocketTurn(headers, body)
		sessions[f.wire.last().Header.Get("X-Session-Id")] = true
		if receipt.Get("entry").String() != openRouterEntry {
			t.Fatalf("websocket receipt %s", receipt.Raw)
		}
		before := len(f.peer.calls())
		out := f.guarded(headers, codexLoginQuote(receipt), openRouterBody(`,"stream":true`))
		if calls := f.peer.calls()[before:]; out.Code != 200 || len(calls) != 1 || !calls[0].guarded || !responsesReceipt(out).Exists() {
			t.Fatalf("guarded after a websocket turn: %v %d %s", calls, out.Code, out.Body)
		}
		sessions[f.wire.last().Header.Get("X-Session-Id")] = true
	}
	if len(sessions) != 1 || sessions[""] {
		t.Fatalf("one conversation named OpenRouter sessions %v", sessions)
	}
}

func TestKeeperPinOpenRouterModelList(t *testing.T) {
	f := newOpenRouterFixture(t, nil, func(a *coreauth.Auth) {
		switch a.ID {
		case "keeper-slash":
			a.Attributes["base_url"] = openRouterBase + "/"
		case "keeper-region":
			a.Attributes["base_url"] = "https://eu.openrouter.ai/api/v1"
		case "keeper-relay":
			a.Attributes["base_url"] = "https://relay.example/api/v1"
		case "keeper-headers":
			a.Attributes["header:X-Custom"] = "custom"
		case "keeper-proxy":
			a.ProxyURL = "http://proxy.example"
		case "keeper-kind":
			a.Attributes[coreauth.AttributeAuthKind] = "setup_token"
		case "keeper-plugin":
			a.Metadata = map[string]any{coreauth.ProvimuxPluginCredentialMark: true}
		}
	}, "oa", "slash", "region", "relay", "headers", "proxy", "kind", "plugin")
	f.requireCompatPins(openRouterProvider, 2, 6)
}

func TestKeeperPinOpenRouterRefusals(t *testing.T) {
	f := newOpenRouterFixture(t, openRouterModels(), nil)
	body := openRouterBody("")
	quote := openRouterQuote(f, body)
	for _, field := range []string{
		`"prompt_cache_options":{"ttl":"12h"}`, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`, `"prompt_cache_retention":"24h"`,
		`"provider":{"order":["anthropic"],"allow_fallbacks":false}`, `"provider":{}`, `"models":["openai/gpt-6.2-sol"]`,
		`"preset":"@preset/fixture"`, `"route":"sort"`,
		`"cache_control":{"type":"ephemeral"}`, `"previous_response_id":"old"`, `"service_tier":"auto"`,
		`"n":0`, `"n":2`, `"n":"1"`, `"n":null`,
	} {
		f.refuse(responsesKeeperHeaders(), quote, openRouterBody(","+field))
	}
	f.refuse(responsesKeeperHeaders(), quote, strings.Replace(body, `"type":"input_text"`, `"type":"input_text","cache_control":{"type":"ephemeral"}`, 1))
	f.refuse(responsesKeeperHeaders(), quote, strings.Replace(body, `"role":"user"`, `"type":"compaction_trigger"`, 1))
	// The key and the session are read on the wire: this conversation's turn
	// went out with others.
	f.refuse(responsesKeeperHeaders(), quote, strings.Replace(body, `"prompt_cache_key":"`+responsesKeeperSession, `"prompt_cache_key":"rotated-key`, 1))
	session := responsesKeeperHeaders()
	session.Set("X-Session-Id", responsesKeeperSession)
	f.refuse(session, quote, body)
	f.refuse(responsesKeeperHeaders(), quote+`; cache="12h"`, body)
	f.refuse(responsesKeeperHeaders(), quote+`; cache="30m"`, body)
	f.refuse(responsesKeeperHeaders(), strings.Replace(quote, openRouterEntry, openRouterModel, 1), body)
	f.refuse(responsesKeeperHeaders(), strings.Replace(quote, openRouterEntry, "openrouter/openai/gpt-6.2-sol", 1), body)
	f.refuse(responsesKeeperHeaders(), strings.Replace(quote, quote[:22], "a.aaaaaaaaaaaaaaaaaaaa", 1), body)
	if out := f.guarded(responsesKeeperHeaders(), quote, body); out.Code != 200 {
		t.Fatalf("the refusals cost the pin: %d %s", out.Code, out.Body)
	}
	f.manager.RegisterExecutor(native.NewOpenAICompatExecutor(openRouterProvider, f.cfg))
	f.refuse(responsesKeeperHeaders(), quote, body)
}

// A route is pinned only where its name always sends the one model its entry
// prices: not on a pool, a router, a preset or a variant that buys another tier
// or a web search.
func TestKeeperPinOpenRouterRoutes(t *testing.T) {
	const alias = "haiku"
	for _, tc := range []struct {
		name, entry string
		models      []string
		pinned      bool
	}{
		{"alias", openRouterEntry, []string{openRouterModel}, true},
		{"free variant", openRouterEntry + ":free", []string{openRouterModel + ":free"}, true},
		{"pool", openRouterEntry, []string{openRouterModel, openRouterModel}, false},
		{"router", "openrouter/openrouter/auto", []string{"openrouter/auto"}, false},
		{"router's short name", "openrouter/auto", []string{"auto"}, false},
		{"priority variant", openRouterEntry, []string{openRouterModel + ":nitro"}, false},
		{"flex variant", openRouterEntry, []string{openRouterModel + ":floor"}, false},
		{"web search variant", openRouterEntry + ":online", []string{openRouterModel + ":online"}, false},
		{"preset on the model", openRouterEntry + "@preset/fixture", []string{openRouterModel + "@preset/fixture"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var models []config.OpenAICompatibilityModel
			for _, name := range tc.models {
				models = append(models, config.OpenAICompatibilityModel{Name: name, Alias: alias})
			}
			if tc.name == "pool" {
				models[1].Name = "openai/gpt-6.2-sol"
			}
			f := newOpenRouterFixture(t, openRouterModels(models...), nil)
			registry.GetGlobalRegistry().RegisterClient("keeper-oa", openRouterProvider, []*registry.ModelInfo{{ID: alias}})
			body := strings.Replace(openRouterBody(""), openRouterModel, alias, 1)
			quote := f.compatQuote(tc.entry, body, responsesKeeperHeaders())
			if !tc.pinned {
				f.refuse(responsesKeeperHeaders(), quote, body)
				return
			}
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			if calls := f.peer.calls(); out.Code != 200 || len(calls) != 2 || calls[1].model != tc.models[0] || responsesReceipt(out).Get("entry").String() != tc.entry {
				t.Fatalf("guarded answer %d %v: %s", out.Code, calls, out.Body)
			}
		})
	}
}

// Whatever writes them, custom routing, a stated lifetime or a body session
// leave the ordinary turn as it was and pin nothing.
func TestKeeperPinOpenRouterPayloadRules(t *testing.T) {
	for name, params := range map[string]map[string]any{
		"provider order":  {"provider.order": []string{"anthropic"}},
		"provider object": {"provider": map[string]any{"allow_fallbacks": false}},
		"fallback models": {"models": []string{"openai/gpt-6.2-sol"}},
		"preset":          {"preset": "@preset/fixture"},
		"twelve hours":    {"prompt_cache_options.ttl": "12h"},
		"body session":    {"session_id": "other"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOpenRouterFixture(t, func(cfg *config.Config) {
				cfg.Payload.Default = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Protocol: "openai"}}, Params: params}}
			}, nil)
			bodies := openRouterBodies(f)
			body := openRouterBody("")
			quote := openRouterQuote(f, body)
			for path := range params {
				if !ojson.Get((*bodies)[0], path).Exists() {
					t.Fatalf("the rule did not reach the ordinary turn: %s", (*bodies)[0])
				}
			}
			f.refuse(responsesKeeperHeaders(), quote, body)
		})
	}
}

// A tool OpenRouter runs itself, which only a payload rule can add, is billed
// apart from the entry: the ordinary turn keeps it and pins nothing. The
// client's own functions pin.
func TestKeeperPinOpenRouterTools(t *testing.T) {
	body := openRouterBody(`,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`)
	for name, tc := range map[string]struct {
		rule   map[string]any
		types  string
		pinned bool
	}{
		"function":             {nil, `["function"]`, true},
		"marked function":      {map[string]any{"tools.0.cache_control": map[string]any{"type": "ephemeral"}}, `["function"]`, true},
		"server tool added":    {map[string]any{"tools.-1.type": "openrouter:web_search"}, `["function","openrouter:web_search"]`, false},
		"server tool replaces": {map[string]any{"tools.0.type": "openrouter:web_search"}, `["openrouter:web_search"]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOpenRouterFixture(t, func(cfg *config.Config) {
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Protocol: "openai"}}, Params: tc.rule}}
			}, nil)
			bodies := openRouterBodies(f)
			quote := openRouterQuote(f, body)
			if types := ojson.Get((*bodies)[0], "tools.#.type").Raw; types != tc.types {
				t.Fatalf("ordinary tools %s: %s", types, (*bodies)[0])
			}
			if !tc.pinned {
				f.refuse(responsesKeeperHeaders(), quote, body)
				return
			}
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			if calls := f.peer.calls(); out.Code != 200 || len(calls) != 2 || !calls[1].guarded || !responsesReceipt(out).Exists() {
				t.Fatalf("guarded answer %d %v: %s", out.Code, calls, out.Body)
			}
		})
	}
}

func TestKeeperPinOpenRouterChangedCredential(t *testing.T) {
	for name, edit := range map[string]func(*coreauth.Auth){
		"moonshot": func(a *coreauth.Auth) { a.Attributes["base_url"] = moonshotBase },
		"region":   func(a *coreauth.Auth) { a.Attributes["base_url"] = "https://eu.openrouter.ai/api/v1" },
		"header":   func(a *coreauth.Auth) { a.Attributes["header:X-Custom"] = "value" },
		"signer":   func(a *coreauth.Auth) { a.Attributes["api_key"] = "different" },
		"proxy":    func(a *coreauth.Auth) { a.ProxyURL = "http://proxy.example" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newOpenRouterFixture(t, nil, nil)
			body := openRouterBody("")
			quote := openRouterQuote(f, body)
			a, _ := f.manager.GetByID("keeper-oa")
			edit(a)
			f.update(a)
			f.refuse(responsesKeeperHeaders(), quote, body)
		})
	}
}

func TestKeeperPinOpenRouterBadAnswer(t *testing.T) {
	for name, stream := range map[string]string{
		"missing done":    strings.TrimSuffix(openRouterSSE, openRouterDone),
		"missing usage":   strings.Replace(openRouterSSE, openRouterUsageFrame, "", 1),
		"duplicate usage": strings.Replace(openRouterSSE, openRouterUsageFrame, openRouterUsageFrame+openRouterUsageFrame, 1),
		"provider error": strings.Replace(openRouterSSE, openRouterUsageFrame,
			openRouterHead+`"error":{"code":502,"message":"Provider disconnected"},"choices":[{"index":0,"delta":{"content":""},"finish_reason":"error"}]}`+"\r\n\r\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := newOpenRouterFixture(t, nil, nil)
			body := openRouterBody(`,"stream":true`)
			quote := openRouterQuote(f, body)
			f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: stream})
			})
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			if len(f.peer.calls()) != 2 || responsesReceipt(out).Exists() || strings.Contains(out.Body.String(), "event: response.completed") {
				t.Fatalf("invalid stream settled: %s", out.Body)
			}
		})
	}
	t.Run("redirect", func(t *testing.T) {
		f := newOpenRouterFixture(t, nil, nil, "oa", "ob")
		f.manager.SetRetryConfig(3, 0, 2)
		body := openRouterBody("")
		quote := openRouterQuote(f, body)
		f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
			resp := keeperPeerReply(req, http.StatusTemporaryRedirect, "application/json", strings.NewReader("{}"))
			resp.Header.Set("Location", "https://relay.example/v1/chat/completions")
			return resp
		})
		out := f.guarded(responsesKeeperHeaders(), quote, body)
		if len(f.peer.calls()) != 2 || out.Code < 400 || responsesReceipt(out).Exists() || out.Header().Get("Location") != "" {
			t.Fatalf("arrivals %v status %d body %s", f.peer.calls(), out.Code, out.Body)
		}
	})
}

// An ordinary turn that asks for another lifetime still behaves normally, but
// cannot leave a previous answer pinnable.
func TestKeeperPinOpenRouterOrdinarySupersedes(t *testing.T) {
	f := newOpenRouterFixture(t, nil, nil)
	body := openRouterBody("")
	quote := openRouterQuote(f, body)
	out := f.post("/v1/responses", openRouterBody(`,"prompt_cache_options":{"ttl":"12h"}`), responsesKeeperHeaders())
	if calls := f.peer.calls(); out.Code != 200 || len(calls) != 2 || calls[1].guarded {
		t.Fatalf("ordinary answer %d: %s", out.Code, out.Body)
	}
	f.refuse(responsesKeeperHeaders(), quote, body)
}
