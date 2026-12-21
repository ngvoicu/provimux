package executor

import (
	"context"
	"errors"
	"testing"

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
