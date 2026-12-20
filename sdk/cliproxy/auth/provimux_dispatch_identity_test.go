package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// The manager can already be back on the original account when an earlier
// refresh returns. Check the credential about to sign the retry independently.
func TestProvimuxDispatchIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, provider, field, before, after string
		allow                                bool
	}{
		{"Claude changed organization", "claude", "organization_uuid", "org-a", "org-b", false},
		{"Claude lost identity", "claude", "organization_uuid", "org-a", "", false},
		{"Claude gained identity", "claude", "organization_uuid", "", "org-a", false},
		{"Claude both unknown", "claude", "organization_uuid", "", "", true},
		{"Ultra lost subject", "google-ultra", "account_id", "subject-a", "", false},
		{"Ultra gained subject", "google-ultra", "account_id", "", "subject-a", false},
		{"Ultra legacy replacement", "google-ultra", "email", "a@example.invalid", "b@example.invalid", false},
		{"Ultra legacy rotation", "google-ultra", "email", "a@example.invalid", "A@example.invalid", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			cfg := &config.Config{}
			cfg.Models.LiveLists = new(true)
			m.SetConfig(cfg)
			login := &Auth{ID: t.Name(), Provider: tc.provider, Status: StatusActive, Attributes: map[string]string{"auth_kind": "oauth"},
				Metadata: map[string]any{"account_uuid": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "access_token": "original"}}
			login.Metadata[tc.field] = tc.before
			selected, err := m.Register(t.Context(), login)
			if err != nil {
				t.Fatal(err)
			}
			const model = "test-model"
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(login.ID, login.Provider, []*registry.ModelInfo{{ID: model, Type: login.Provider}})
			t.Cleanup(func() { reg.UnregisterClient(login.ID) })
			req := cliproxyexecutor.Request{Model: model}
			if err := m.bindRegisteredDispatch(&req, selected, model); err != nil {
				t.Fatal(err)
			}
			retry := selected.Clone()
			retry.Metadata["access_token"] = "rotated"
			retry.Metadata[tc.field] = tc.after
			err = m.bindRegisteredAttempt(&req, selected, retry, model)
			_, bound := ResolvedModelInfo(req)
			if bound != tc.allow || tc.allow && err != nil || !tc.allow && !isRequestStopError(err) {
				t.Fatalf("allow=%t bound=%t error=%v", tc.allow, bound, err)
			}
		})
	}
}
