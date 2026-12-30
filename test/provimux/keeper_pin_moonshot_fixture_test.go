package provimux

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const (
	moonshotKey    = "openai-compatible-my-kimi"
	moonshotModel  = "kimi-k3.1-pro"
	moonshotEntry  = "moonshotai/" + moonshotModel
	moonshotBase   = "https://api.moonshot.ai/v1"
	moonshotUsage  = `"usage":{"prompt_tokens":8,"completion_tokens":1,"total_tokens":9}`
	moonshotAnswer = `{"id":"chatcmpl-fixture","object":"chat.completion","model":"` + moonshotModel + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` + moonshotUsage + `}`
	moonshotSSE    = "data: " + `{"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":"` + moonshotModel + `","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}],"usage":null}` + "\r\n\r\n" +
		"data: " + `{"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":"` + moonshotModel + `","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\r\n\r\n" +
		"data: " + `{"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":"` + moonshotModel + `","choices":[],` + moonshotUsage + `}` + "\r\n\r\ndata: [DONE]\r\n\r\n"
)

func moonshotBody(extra string) string {
	return `{"model":"` + moonshotModel + `","input":[{"role":"user","content":[{"type":"input_text","text":"keep fixture"}]}],"prompt_cache_key":"` + responsesKeeperSession + `","max_output_tokens":64` + extra + "}"
}

func newMoonshotFixture(t *testing.T, edit func(*coreauth.Auth), names ...string) *responsesKeeperFixture {
	t.Helper()
	if len(names) == 0 {
		names = []string{"ma"}
	}
	return newCompatKeeperFixture(t, compatUpstream{moonshotKey, moonshotBase, moonshotModel, moonshotAnswer, moonshotSSE}, nil, edit, names...)
}

// compatUpstream is one OpenAI-compatible upstream: its provider key, base URL
// and model, and the JSON and SSE answers it gives.
type compatUpstream struct{ key, base, model, answer, sse string }

// newCompatKeeperFixture registers one API key of the upstream per name; setup
// adjusts the config and edit a key before either is in use.
func newCompatKeeperFixture(t *testing.T, up compatUpstream, setup func(*config.Config), edit func(*coreauth.Auth), names ...string) *responsesKeeperFixture {
	t.Helper()
	f := newResponsesKeeperFixture(t, setup, nil, "ra")
	f.manager.SetConfig(f.cfg)
	f.manager.RegisterExecutor(native.NewOpenAICompatExecutor(up.key, f.cfg))
	for _, name := range names {
		a := &coreauth.Auth{ID: "keeper-" + name, Provider: up.key, Status: coreauth.StatusActive, Attributes: map[string]string{
			"auth_kind": "apikey", "api_key": "token-" + name, "compat_name": strings.TrimPrefix(up.key, "openai-compatible-"), "provider_key": up.key, "base_url": up.base}}
		if edit != nil {
			edit(a)
		}
		if _, err := f.manager.Register(coreauth.WithSkipPersist(t.Context()), a); err != nil {
			t.Fatal(err)
		}
		registry.GetGlobalRegistry().RegisterClient(a.ID, a.Provider, []*registry.ModelInfo{{ID: up.model}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(a.ID) })
	}
	f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
		f.wire.record(req)
		if req.Header.Get("Accept") == "text/event-stream" {
			return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: up.sse})
		}
		return keeperPeerReply(req, 200, "application/json", strings.NewReader(up.answer))
	})
	return f
}

func moonshotQuote(f *responsesKeeperFixture, body string) string {
	f.t.Helper()
	return f.compatQuote(moonshotEntry, body, responsesKeeperHeaders())
}

// compatQuote answers one ordinary turn, whose receipt names entry, and returns
// its quote.
func (f *responsesKeeperFixture) compatQuote(entry, body string, headers http.Header) string {
	f.t.Helper()
	out := f.post("/v1/responses", body, headers)
	receipt := responsesReceipt(out)
	if out.Code != 200 || receipt.Get("account").String() == "" || receipt.Get("api").String() != "chat-completions" || receipt.Get("entry").String() != entry {
		f.t.Fatalf("ordinary answer %d: %s", out.Code, out.Body)
	}
	requireUnstatedBilling(f.t, out)
	return fmt.Sprintf(`%s; entry="%s"`, receipt.Get("account").String(), entry)
}

func TestKeeperPinMoonshot(t *testing.T) {
	for name, extra := range map[string]string{"json": "", "stream": `,"stream":true,"n":1`} {
		t.Run(name, func(t *testing.T) {
			f := newMoonshotFixture(t, nil, "ma", "mb")
			body := moonshotBody(extra)
			quote := moonshotQuote(f, body)
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			calls := f.peer.calls()
			if len(calls) != 2 || calls[0].guarded || !calls[1].guarded || calls[0].token != calls[1].token || calls[1].model != moonshotModel {
				t.Fatalf("arrivals %v, status %d: %s", calls, out.Code, out.Body)
			}
			sent := f.wire.last()
			if sent.Method != "POST" || sent.URL.String() != moonshotBase+"/chat/completions" || sent.Proto != "HTTP/1.1" || sent.Header.Get("Authorization") != "Bearer "+calls[0].token {
				t.Fatalf("unexpected wire %s %s %s", sent.Method, sent.URL, sent.Proto)
			}
			receipt := responsesReceipt(out)
			if out.Code != 200 || receipt.Get("api").String() != "chat-completions" || fmt.Sprintf(`%s; entry="%s"`, receipt.Get("account").String(), receipt.Get("entry").String()) != quote {
				t.Fatalf("guarded answer %d: %s", out.Code, out.Body)
			}
			requireUnstatedBilling(t, out)
		})
	}
}

func TestKeeperPinMoonshotModelList(t *testing.T) {
	f := newMoonshotFixture(t, func(a *coreauth.Auth) {
		switch a.ID {
		case "keeper-cn":
			a.Attributes["base_url"] = "https://api.moonshot.cn/v1"
		case "keeper-relay":
			a.Attributes["base_url"] = "https://relay.example/v1"
		case "keeper-headers":
			a.Attributes["header:X-Custom"] = "custom"
		case "keeper-proxy":
			a.ProxyURL = "http://proxy.example"
		case "keeper-plugin":
			a.Metadata = map[string]any{coreauth.ProvimuxPluginCredentialMark: true}
		}
	}, "ma", "cn", "relay", "headers", "proxy", "plugin")
	requireMoonshotPins(f, 1, 5)
}

func requireMoonshotPins(f *responsesKeeperFixture, eligible, refused int) {
	f.t.Helper()
	f.requireCompatPins(moonshotKey, eligible, refused)
}

func (f *responsesKeeperFixture) requireCompatPins(key string, eligible, refused int) {
	f.t.Helper()
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", responsesKeeperHeaders()))
	rows := keeperPinRows(f.t, out.Body.Bytes())
	if out.Code != 200 || rows[key+`["responses"]`] != eligible || rows[key+"[]"] != refused {
		f.t.Fatalf("account pins %v, want %d eligible and %d refused", rows, eligible, refused)
	}
}

func TestKeeperPinMoonshotDeclaredKind(t *testing.T) {
	for name, kind := range map[string]string{"missing": "", "blank": "  ", "canonical": "apikey", "alias": " API_KEY "} {
		t.Run(name, func(t *testing.T) {
			f := newMoonshotFixture(t, func(a *coreauth.Auth) {
				if kind == "" {
					delete(a.Attributes, coreauth.AttributeAuthKind)
				} else {
					a.Attributes[coreauth.AttributeAuthKind] = kind
				}
			})
			requireMoonshotPins(f, 1, 0)
			body := moonshotBody("")
			quote := moonshotQuote(f, body)
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			if out.Code != 200 || !responsesReceipt(out).Exists() || len(f.peer.calls()) != 2 {
				t.Fatalf("guarded answer %d: %s", out.Code, out.Body)
			}
		})
	}
	for name, edit := range map[string]func(*coreauth.Auth){
		"unknown attribute": func(a *coreauth.Auth) { a.Attributes[coreauth.AttributeAuthKind] = "setup_token" },
		"unknown metadata": func(a *coreauth.Auth) {
			delete(a.Attributes, coreauth.AttributeAuthKind)
			a.Metadata = map[string]any{coreauth.AttributeAuthKind: "device_code"}
		},
		"malformed metadata":       func(a *coreauth.Auth) { a.Metadata = map[string]any{coreauth.AttributeAuthKind: 1} },
		"conflicting declarations": func(a *coreauth.Auth) { a.Metadata = map[string]any{coreauth.AttributeAuthKind: "setup_token"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newMoonshotFixture(t, nil)
			body := moonshotBody("")
			quote := moonshotQuote(f, body)
			a, _ := f.manager.GetByID("keeper-ma")
			edit(a)
			if _, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), a); err != nil {
				t.Fatal(err)
			}
			requireMoonshotPins(f, 0, 1)
			f.refuse(responsesKeeperHeaders(), quote, body)
		})
	}
}

// net/http caches environment proxy settings at first use. Check the listing
// and actual executor admission in a new process with a known HTTPS proxy.
func TestKeeperPinCompatProxyPrecedence(t *testing.T) {
	const child = "PROVIMUX_TEST_COMPAT_PROXY"
	const proxy = "http://127.0.0.1:9"
	if os.Getenv(child) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKeeperPinCompatProxyPrecedence$")
		cmd.Env = append(os.Environ(), child+"=1", "https_proxy=", "HTTPS_PROXY="+proxy, "NO_PROXY=", "no_proxy=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("proxy subprocess: %v\n%s", err, out)
		}
		return
	}
	for _, tc := range []struct {
		name, global, account, request string
		listed, admitted               bool
	}{
		{"inherit environment", "", "", "", false, false},
		{"global direct", "direct", "", "", true, true},
		{"global none", "none", "", "", true, true},
		{"account proxy", "direct", proxy, "", false, false},
		{"account direct", proxy, "direct", "", true, true},
		{"request proxy", "direct", "", proxy, true, false},
		{"request direct", "", proxy, "direct", false, true},
	} {
		for _, up := range []struct {
			compatUpstream
			body string
		}{
			{compatUpstream{key: moonshotKey, base: moonshotBase, model: moonshotModel}, moonshotBody("")},
			{compatUpstream{key: openRouterProvider, base: openRouterBase, model: openRouterModel}, openRouterBody("")},
		} {
			t.Run(tc.name+" "+up.key, func(t *testing.T) {
				f := newCompatKeeperFixture(t, up.compatUpstream, func(cfg *config.Config) { cfg.ProxyURL = tc.global }, func(a *coreauth.Auth) { a.ProxyURL = tc.account }, "ka")
				if tc.listed {
					f.requireCompatPins(up.key, 1, 0)
				} else {
					f.requireCompatPins(up.key, 0, 1)
				}
				a, _ := f.manager.GetByID("keeper-ka")
				ctx := coreexecutor.WithRequestProxyURL(t.Context(), tc.request)
				admitted := false
				ctx = keeperpin.WithAttempt(ctx, &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool {
					admitted = true
					return false // Stop before any network activity, including direct sends.
				}})
				_, err := native.NewOpenAICompatExecutor(up.key, f.cfg).Execute(ctx, a, coreexecutor.Request{Model: up.model, Payload: []byte(up.body)},
					coreexecutor.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"X-Session-Id": {"session"}}})
				if !errors.Is(err, keeperpin.ErrRefused) || admitted != tc.admitted {
					t.Fatalf("reached admission=%v, want %v, err=%v", admitted, tc.admitted, err)
				}
			})
		}
	}
}

func TestKeeperPinMoonshotRefusals(t *testing.T) {
	f := newMoonshotFixture(t, nil)
	body := moonshotBody("")
	quote := moonshotQuote(f, body)
	for _, field := range []string{
		`"prompt_cache_options":{"mode":"implicit","ttl":"5m"}`, `"prompt_cache_retention":"1h"`,
		`"cache_control":null`, `"previous_response_id":"old"`, `"service_tier":"auto"`,
		`"n":0`, `"n":2`, `"n":"1"`, `"n":null`,
	} {
		f.refuse(responsesKeeperHeaders(), quote, moonshotBody(","+field))
	}
	f.refuse(responsesKeeperHeaders(), quote, strings.Replace(body, `"type":"input_text"`, `"type":"input_text","cache_control":{}`, 1))
	f.refuse(responsesKeeperHeaders(), quote, strings.Replace(body, `"role":"user"`, `"type":"compaction_trigger"`, 1))
	f.refuse(responsesKeeperHeaders(), quote+`; cache="1h"`, body)
	f.refuse(responsesKeeperHeaders(), strings.Replace(quote, moonshotEntry, "moonshotai/kimi-k3", 1), body)
	f.refuse(responsesKeeperHeaders(), strings.Replace(quote, quote[:22], "a.aaaaaaaaaaaaaaaaaaaa", 1), body)
	f.manager.RegisterExecutor(native.NewOpenAICompatExecutor(moonshotKey, f.cfg))
	f.refuse(responsesKeeperHeaders(), quote, body)
}

func TestKeeperPinMoonshotChangedCredential(t *testing.T) {
	for name, edit := range map[string]func(*coreauth.Auth){
		"cn":     func(a *coreauth.Auth) { a.Attributes["base_url"] = "https://api.moonshot.cn/v1" },
		"router": func(a *coreauth.Auth) { a.Attributes["base_url"] = "https://openrouter.ai/api/v1" },
		"relay":  func(a *coreauth.Auth) { a.Attributes["base_url"] = "https://relay.example/v1" },
		"header": func(a *coreauth.Auth) { a.Attributes["header:X-Custom"] = "value" },
		"signer": func(a *coreauth.Auth) { a.Attributes["api_key"] = "different" },
		"proxy":  func(a *coreauth.Auth) { a.ProxyURL = "http://proxy.example" },
		"plugin": func(a *coreauth.Auth) { a.Metadata = map[string]any{coreauth.ProvimuxPluginCredentialMark: true} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newMoonshotFixture(t, nil)
			body := moonshotBody("")
			quote := moonshotQuote(f, body)
			a, _ := f.manager.GetByID("keeper-ma")
			edit(a)
			if _, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), a); err != nil {
				t.Fatal(err)
			}
			f.refuse(responsesKeeperHeaders(), quote, body)
		})
	}
}

func TestKeeperPinMoonshotUpstreamFailure(t *testing.T) {
	for _, status := range []int{307, 308, 429, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newMoonshotFixture(t, nil, "ma", "mb")
			f.manager.SetRetryConfig(3, 0, 2)
			body := moonshotBody("")
			quote := moonshotQuote(f, body)
			f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
				resp := keeperPeerReply(req, status, "application/json", strings.NewReader(`{"error":{"message":"failed"}}`))
				resp.Header.Set("Location", "https://relay.example/v1/chat/completions")
				return resp
			})
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			calls := f.peer.calls()
			if len(calls) != 2 || !calls[1].guarded || calls[1].token != calls[0].token || out.Code < 400 || responsesReceipt(out).Exists() || out.Header().Get("Location") != "" {
				t.Fatalf("arrivals %v status %d body %s", calls, out.Code, out.Body)
			}
		})
	}
}

func TestKeeperPinMoonshotBadTerminal(t *testing.T) {
	for name, stream := range map[string]string{
		"missing done":   strings.Split(moonshotSSE, "data: [DONE]")[0],
		"missing usage":  strings.Replace(moonshotSSE, moonshotUsage, `"usage":null`, 1),
		"filtered":       strings.Replace(moonshotSSE, "stop", "content_filter", 1),
		"receipt":        strings.Replace(moonshotSSE, `"choices":[]`, `"choices":[],"provimux_answered_attempt":{}`, 1),
		"trailing error": moonshotSSE + "event: error\ndata: {}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newMoonshotFixture(t, nil)
			body := moonshotBody(`,"stream":true`)
			quote := moonshotQuote(f, body)
			f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: stream})
			})
			out := f.guarded(responsesKeeperHeaders(), quote, body)
			if len(f.peer.calls()) != 2 || responsesReceipt(out).Exists() || strings.Contains(out.Body.String(), "event: response.completed") {
				t.Fatalf("invalid stream settled: %s", out.Body)
			}
		})
	}
}

// An ordinary turn whose cache options would be lost in translation still
// behaves normally, but cannot leave a previous answer pinnable.
func TestKeeperPinMoonshotOrdinarySupersedes(t *testing.T) {
	f := newMoonshotFixture(t, nil)
	body := moonshotBody("")
	quote := moonshotQuote(f, body)
	out := f.post("/v1/responses", moonshotBody(`,"prompt_cache_options":{"ttl":"1h"}`), responsesKeeperHeaders())
	if out.Code != 200 || len(f.peer.calls()) != 2 || f.peer.calls()[1].guarded {
		t.Fatalf("ordinary answer %d: %s", out.Code, out.Body)
	}
	f.refuse(responsesKeeperHeaders(), quote, body)
}
