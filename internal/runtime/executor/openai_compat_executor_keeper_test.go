package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestMoonshotKeeperRefusesBeforeSend(t *testing.T) {
	const model = "kimi-k3"
	auth := &coreauth.Auth{ID: "fixture", Provider: "openai-compatible-my-kimi", Attributes: map[string]string{
		"compat_name": "my-kimi", "auth_kind": "apikey", "api_key": "fixture", "base_url": "https://api.moonshot.ai/v1"}}
	req := coreexecutor.Request{Model: model, Payload: []byte(`{"model":"kimi-k3","input":"hello"}`)}
	for name, value := range map[string]any{
		"prompt_cache_options": map[string]any{"ttl": "1h"}, "prompt_cache_retention": "1h", "cache_control": map[string]any{"type": "ephemeral"},
		"previous_response_id": "old", "service_tier": "auto", "n": 2,
		"original": nil, "compact": nil, "trigger": nil, "images": nil,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{}
			opts := coreexecutor.Options{SourceFormat: translator.FormatOpenAIResponse}
			switch name {
			case "original":
				opts.OriginalRequest = []byte(`{"input":"hi","prompt_cache_options":{}}`)
			case "compact":
				opts.Alt = "responses/compact"
			case "trigger":
				opts.OriginalRequest = []byte(`{"input":[{"type":"compaction_trigger"}]}`)
			case "images":
				opts.SourceFormat = translator.FromString("openai-image")
			default:
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: model}}, Params: map[string]any{name: value}}}
			}
			exec := NewOpenAICompatExecutor(auth.Provider, cfg)
			for _, stream := range []bool{false, true} {
				opts.Stream = stream
				peer := &geminiKeeperPeer{}
				ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", peer)
				ctx = keeperpin.WithAttempt(ctx, &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { t.Error("unexpected admission"); return false }})
				var err error
				if stream {
					_, err = exec.ExecuteStream(ctx, auth, req, opts)
				} else {
					_, err = exec.Execute(ctx, auth, req, opts)
				}
				if !errors.Is(err, keeperpin.ErrRefused) || peer.calls() != 0 {
					t.Fatalf("stream=%t: err=%v calls=%d", stream, err, peer.calls())
				}
			}
		})
	}
}

// openRouterKeeperPeer answers a Chat Completions request as OpenRouter does
// and keeps each body it got.
type openRouterKeeperPeer struct{ sent []string }

func (p *openRouterKeeperPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	p.sent = append(p.sent, string(body))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Request: req,
		Body: io.NopCloser(strings.NewReader(`{"id":"gen-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`))}, nil
}

// Whether the client or a payload rule asks for it, what OpenRouter's proof
// does not cover sends no guarded request, and leaves an ordinary one as it was
// but without a wire to pin.
func TestOpenRouterKeeperRefusesBeforeSend(t *testing.T) {
	const model = "openai/gpt-6.2-sol"
	const plain = `{"model":"` + model + `","input":"hello"}`
	auth := &coreauth.Auth{ID: "fixture", Provider: "openai-compatible-my-router", Attributes: map[string]string{
		"compat_name": "my-router", "auth_kind": "apikey", "api_key": "fixture", "base_url": testOpenRouterBaseURL}}
	run := func(cfg *config.Config, model, payload string, attempt *keeperpin.Attempt) (int, error) {
		peer := &openRouterKeeperPeer{}
		ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", peer)
		_, err := NewOpenAICompatExecutor(auth.Provider, cfg).Execute(keeperpin.WithAttempt(ctx, attempt), auth,
			coreexecutor.Request{Model: model, Payload: []byte(payload)},
			coreexecutor.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"X-Session-Id": {"session"}}})
		return len(peer.sent), err
	}
	ordinary := &keeperpin.Attempt{}
	if sent, err := run(&config.Config{}, model, plain, ordinary); err != nil || sent != 1 || ordinary.Wire == nil ||
		!ordinary.Wire.ValidTerminal.Load() || ordinary.Wire.Terms != (keeperpin.Terms{SessionID: "session"}) {
		t.Fatalf("plain turn: sent=%d err=%v wire=%+v", sent, err, ordinary.Wire)
	}
	refused := func(name string, cfg *config.Config, model, payload string) {
		t.Run(name, func(t *testing.T) {
			guarded := &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { t.Error("unexpected admission"); return false }}
			if sent, err := run(cfg, model, payload, guarded); !errors.Is(err, keeperpin.ErrRefused) || sent != 0 {
				t.Errorf("guarded: sent=%d err=%v", sent, err)
			}
			ordinary := &keeperpin.Attempt{}
			if sent, err := run(cfg, model, payload, ordinary); err != nil || sent != 1 || ordinary.Wire != nil {
				t.Errorf("ordinary: sent=%d err=%v wire=%+v", sent, err, ordinary.Wire)
			}
		})
	}
	for name, value := range map[string]any{
		"provider": map[string]any{"order": []string{"openai"}}, "models": []string{"other/model"}, "plugins": []any{map[string]any{"id": "web"}},
		"preset": "@preset/fixture", "route": "sort",
		"prompt_cache_options": map[string]any{"ttl": "12h"}, "prompt_cache_retention": "24h", "cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"},
		"previous_response_id": "old", "service_tier": "flex", "n": 2,
	} {
		field, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		refused("client "+name, &config.Config{}, model, strings.Replace(plain, "{", `{"`+name+`":`+string(field)+",", 1))
		rule := []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: model}}, Params: map[string]any{name: value}}}
		byDefault, byOverride := &config.Config{}, &config.Config{}
		byDefault.Payload.Default, byOverride.Payload.Override = rule, rule
		refused("default "+name, byDefault, model, plain)
		refused("override "+name, byOverride, model, plain)
	}
	session := &config.Config{}
	session.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: model}}, Params: map[string]any{"session_id": "other"}}}
	refused("body session", session, model, plain)
	const functionTool = `{"model":"` + model + `","input":"hello","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]}`
	ordinary = &keeperpin.Attempt{}
	if sent, err := run(&config.Config{}, model, functionTool, ordinary); err != nil || sent != 1 || ordinary.Wire == nil {
		t.Fatalf("function tool: sent=%d err=%v wire=%+v", sent, err, ordinary.Wire)
	}
	for _, path := range []string{"tools.-1.type", "tools.0.type"} {
		serverTool := &config.Config{}
		serverTool.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: model}}, Params: map[string]any{path: "openrouter:web_search"}}}
		refused("server tool at "+path, serverTool, model, functionTool)
	}
	unmarked := &config.Config{}
	unmarked.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: model}}, Params: []string{"messages.0.content.0.cache_control"}}}
	refused("marker removed", unmarked, model, plain)
	for _, routed := range []string{"auto", "openrouter/auto", model + ":nitro", model + ":floor", model + ":online", "@preset/fixture", model + "@preset/fixture"} {
		refused(routed, &config.Config{}, routed, strings.Replace(plain, model, routed, 1))
	}
}
