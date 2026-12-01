package cliproxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// What the operator set themselves is told as they set it (prices-and-cache.md 5): a max-context-length the
// configuration sets explicitly, in oauth-settings for a Codex login's model or on a key's own model, is the window a
// Codex client's catalog and Muse Code's list tell for that model, in place of the entry's where the two differ. A
// model the operator set nothing for keeps its entry's window, and nothing else of the model changes.
func TestProvimuxOperatorWindowIsTold(t *testing.T) {
	const (
		codexModel = "provimux-test-codex-login"
		codexSet   = 123456
		keyModel   = "provimux-test-claude-key"
		keySet     = 54321
		otherModel = "provimux-test-claude-other"
	)
	cfg := strings.Replace(figuresContractConfig, "          alias: provimux-test-claude-key\n",
		"          alias: provimux-test-claude-key\n          max-context-length: 54321\n", 1)
	cfg = strings.Replace(cfg, "models:\n  answered-by: true",
		"oauth-settings:\n  codex:\n    - name: "+codexModel+"\n      max-context-length: 123456\nmodels:\n  answered-by: true", 1)
	// Without the config's payload rule, which may reach any model and so leaves the key's entry in doubt.
	g := newFiguresGatewayWith(t, strings.Replace(cfg, "payload:", "unused-payload:", 1))
	g.hold()

	// The Codex login, its models put through the oauth-settings as the service registers a login's models.
	login := g.register(&coreauth.Auth{ID: "provimux-test-codex-login.json", FileName: "provimux-test-codex-login.json", Provider: "codex",
		Status: coreauth.StatusActive, Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/provimux-test-codex-login.json"},
		Metadata: map[string]any{"type": "codex", "access_token": "provimux-test-codex-token", "account_id": "provimux-test-workspace", "expired": sentFar()}})
	infos := applyOAuthSettings(g.service.currentConfig(), "codex", "oauth", []*registry.ModelInfo{{ID: codexModel, Object: "model", OwnedBy: "provimux-test"}})
	registry.GetGlobalRegistry().RegisterClient(login.ID, login.Provider, infos)

	entryWindow := modellists.ValuesOf([]string{"anthropic/provimux-test-claude-sent"}).Window
	otherWindow := modellists.ValuesOf([]string{"anthropic/provimux-test-claude-other"}).Window
	if entryWindow == nil || *entryWindow == keySet || otherWindow == nil {
		t.Fatalf("fixture: the entries' windows %v %v", entryWindow, otherWindow)
	}
	want := map[string]int{codexModel: codexSet, keyModel: keySet, otherModel: *otherWindow}

	get := func(path string) map[string]any {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, g.server.URL+path, nil)
		request.Header.Set("Authorization", "Bearer "+sentClientKey)
		response, err := g.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		var out map[string]any
		if response.StatusCode != http.StatusOK || moejson.Unmarshal(body, &out) != nil {
			t.Fatalf("GET %s: %d %s", path, response.StatusCode, body)
		}
		return out
	}
	find := func(list any, key, value string) map[string]any {
		t.Helper()
		items, _ := list.([]any)
		for _, item := range items {
			if model, ok := item.(map[string]any); ok && model[key] == value {
				return model
			}
		}
		t.Fatalf("no %s %q in %v", key, value, list)
		return nil
	}

	codex := get("/v1/models?client_version=0.149.1")["models"]
	muse := get("/muse-code/models")["data"]
	for model, window := range want {
		entry := find(codex, "slug", model)
		if got, _ := entry["context_window"].(float64); int(got) != window {
			t.Errorf("Codex catalog, %s: context_window %v, want %d", model, entry["context_window"], window)
		}
		if got, _ := entry["max_context_window"].(float64); int(got) != window {
			t.Errorf("Codex catalog, %s: max_context_window %v, want %d", model, entry["max_context_window"], window)
		}
		meta, _ := find(muse, "id", model)["metadata"].(map[string]any)
		museCode, _ := meta["muse-code"].(map[string]any)
		limit, _ := museCode["limit"].(map[string]any)
		if got, _ := limit["context"].(float64); int(got) != window {
			t.Errorf("Muse Code, %s: limit %v, want context %d", model, museCode["limit"], window)
		}
	}
	// The setting is the window alone: the key's model's output limit is still its entry's.
	if output := modellists.ValuesOf([]string{"anthropic/provimux-test-claude-sent"}).MaxOutput; output != nil {
		if got, _ := find(codex, "slug", keyModel)["max_tokens"].(float64); int(got) != *output {
			t.Errorf("Codex catalog, %s: max_tokens %v, want the entry's %d", keyModel, got, *output)
		}
	}
}
