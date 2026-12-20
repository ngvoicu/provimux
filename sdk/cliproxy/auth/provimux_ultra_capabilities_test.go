package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestProvimuxUltraCapabilityPerAttempt(t *testing.T) {
	const model, route = "gemini-helium", "team/helium"
	reg := registry.GetGlobalRegistry()
	m := NewManager(nil, nil, nil)
	login, err := m.Register(t.Context(), &Auth{ID: t.Name(), Provider: "google-ultra", Status: StatusActive, Attributes: map[string]string{"auth_kind": "oauth"}})
	if err != nil {
		t.Fatal(err)
	}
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
		if a != login {
			req = attachResolvedExecutionModelInfo(nil, req, a, public, req.Model, false)
		}
		errBind := m.bindUltraDispatch(&req, a, public)
		wantStop := a == login && want == ""
		if wantStop != isRequestStopError(errBind) || !wantStop && errBind != nil {
			t.Fatalf("binding %s, expected level %q, got error %v", public, want, errBind)
		}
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
	// A mismatched source, inactive login or missing credential must stop
	// the selected attempt even if its registry row is still present.
	req.Model = "gemini-4-argon"
	attempt(login, route, "")
	req.Model = model
	attempt(login, route, "low")
	for _, status := range []Status{StatusPending, StatusDisabled, StatusActive} {
		current := login.Clone()
		current.Status, current.Disabled = status, status == StatusDisabled
		if _, err := m.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		if status == StatusActive {
			attempt(login, route, "low")
		} else {
			attempt(login, route, "")
		}
	}
	reg.UnregisterClient(login.ID)
	attempt(login, route, "")
	register("low")
	attempt(login, route, "low")
	m.Remove(t.Context(), login.ID)
	attempt(login, route, "")
	if _, err := m.Register(t.Context(), login.Clone()); err != nil {
		t.Fatal(err)
	}
	attempt(login, route, "")
}
