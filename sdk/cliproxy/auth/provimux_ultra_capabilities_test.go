package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestProvimuxUltraCapabilityPerAttempt(t *testing.T) {
	const model, route = "gemini-helium", "team/helium"
	reg := registry.GetGlobalRegistry()
	login := &Auth{ID: t.Name(), Provider: "google-ultra", Attributes: map[string]string{"auth_kind": "oauth"}}
	t.Cleanup(func() { reg.UnregisterClient(login.ID) })
	register := func(level string) {
		reg.RegisterClient(login.ID, login.Provider, []*registry.ModelInfo{{
			ID: route, Type: login.Provider, MetadataModelID: model,
			Thinking: &registry.ThinkingSupport{Levels: []string{level}},
		}})
	}
	// Reuse the preceding request, including its private metadata, on retry.
	req := cliproxyexecutor.Request{Model: model + "(xhigh)"}
	attempt := func(a *Auth, public, want string) {
		t.Helper()
		req = attachResolvedExecutionModelInfo(nil, req, a, public, req.Model, false)
		info, ok := ResolvedModelInfo(req)
		if want == "" {
			if ok {
				t.Fatalf("retained capabilities for %s on %s: %+v", a.ID, public, info)
			}
			return
		}
		if !ok || info.ID != model || info.Thinking == nil || len(info.Thinking.Levels) != 1 || info.Thinking.Levels[0] != want {
			t.Fatalf("expected %s for %s on %s, got %+v", want, a.ID, public, info)
		}
		if _, ok := ResolvedAPIKeyModelInfo(req); ok {
			t.Fatal("Ultra capabilities exposed as API key metadata")
		}
		info.Thinking.Levels[0] = "changed"
	}
	register("xhigh")
	attempt(login, route+"(xhigh)", "xhigh")
	attempt(login, route, "xhigh")
	register("low")
	attempt(login, route, "low")
	attempt(login, model, "")
	attempt(login, route, "low")
	key := &Auth{ID: "gemini-key", Provider: "gemini", Attributes: map[string]string{"auth_kind": "apikey"}}
	attempt(key, route, "")
	attempt(login, route, "low")
	login.Disabled = true
	attempt(login, route, "")
	login.Disabled = false
	attempt(login, route, "low")
	reg.UnregisterClient(login.ID)
	attempt(login, route, "")
}
