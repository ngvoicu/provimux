package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

func TestKeeperOpenRouterAPIKeyVouch(t *testing.T) {
	const base = "https://openrouter.ai/api/v1"
	key := func(edit func(*Auth)) *Auth {
		a := &Auth{Provider: "openai-compatible-my-router", Attributes: map[string]string{
			"compat_name": "my-router", AttributeAuthKind: AuthKindAPIKey, AttributeAPIKey: "fixture", "base_url": base}}
		if edit != nil {
			edit(a)
		}
		return a
	}
	direct := proxyutil.Setting{Mode: proxyutil.ModeDirect}
	for name, edit := range map[string]func(*Auth){
		"plain":            nil,
		"trailing slash":   func(a *Auth) { a.Attributes["base_url"] = base + "/" },
		"default port":     func(a *Auth) { a.Attributes["base_url"] = "https://openrouter.ai:443/api/v1" },
		"undeclared kind":  func(a *Auth) { delete(a.Attributes, AttributeAuthKind) },
		"any config name":  func(a *Auth) { a.Attributes["compat_name"] = "moonshot" },
		"generic provider": func(a *Auth) { a.Provider = "openai-compatibility" },
	} {
		if a := key(edit); !KeeperOpenRouterAPIKey(a) || KeeperMoonshotAPIKey(a) || !KeeperCompatDirect(a, direct) {
			t.Errorf("refused %s", name)
		}
	}
	for name, edit := range map[string]func(*Auth){
		"subdomain":     func(a *Auth) { a.Attributes["base_url"] = "https://eu.openrouter.ai/api/v1" },
		"plain http":    func(a *Auth) { a.Attributes["base_url"] = "http://openrouter.ai/api/v1" },
		"another path":  func(a *Auth) { a.Attributes["base_url"] = "https://openrouter.ai/v1" },
		"another port":  func(a *Auth) { a.Attributes["base_url"] = "https://openrouter.ai:8443/api/v1" },
		"relay":         func(a *Auth) { a.Attributes["base_url"] = "https://relay.example/api/v1" },
		"header":        func(a *Auth) { a.Attributes["header:X-Session-Id"] = "fixed" },
		"no key":        func(a *Auth) { a.Attributes[AttributeAPIKey] = " " },
		"unknown kind":  func(a *Auth) { a.Attributes[AttributeAuthKind] = "setup_token" },
		"kind conflict": func(a *Auth) { a.Metadata = map[string]any{AttributeAuthKind: "device_code"} },
		"not compat":    func(a *Auth) { a.Provider, a.Attributes["compat_name"] = "codex", "" },
	} {
		if a := key(edit); KeeperOpenRouterAPIKey(a) || KeeperCompatDirect(a, direct) {
			t.Errorf("accepted %s", name)
		}
	}
	if KeeperOpenRouterAPIKey(nil) || KeeperCompatDirect(key(nil), proxyutil.Setting{Mode: proxyutil.ModeProxy}) {
		t.Error("accepted no credential or a proxy")
	}
}
