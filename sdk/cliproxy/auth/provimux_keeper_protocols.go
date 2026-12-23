package auth

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

// keeperProtocol is what differs between the protocols a keeper pins
// (keeper-pin.md, "Responses").
type keeperProtocol struct {
	// providers maps each built-in executor kind whose credentials
	// the protocol pins to its vouch, which refuses, before anything is
	// prepared, a credential whose sends could take another path than the one
	// its wire proof covers.
	providers map[string]func(*Auth) bool
	// defaultRetention is what a quote without cache asserts on the wire.
	defaultRetention string
	// previous reads the continuation a request asks for; ok is false where a
	// pin cannot follow it.
	previous func(payload []byte) (id string, ok bool)
	// statesBilling: the answer's headers can state the account's billing
	// (Anthropic's). An OpenAI answer states none, so its rows and receipts
	// keep billing unknown and the billing comparison always admits.
	statesBilling bool
}

var keeperProtocols = map[string]keeperProtocol{
	keeperpin.Messages: {
		providers:        map[string]func(*Auth) bool{"claude": func(*Auth) bool { return true }},
		defaultRetention: "5m",
		previous: func(payload []byte) (string, bool) {
			return ojson.GetBytesNoCopy(payload, "thread.previous_message_id").String(), true
		},
		statesBilling: true,
	},
	// The Codex HTTP executor drops previous_response_id from the wire, and the
	// Gemini API has no continuation, so a pin cannot prove the one it asks for.
	keeperpin.Responses: {
		providers: map[string]func(*Auth) bool{
			"codex":                keeperCodexHTTP,
			"gemini":               keeperGeminiAPIKey,
			"openai-compatibility": keeperCompatPinned,
		},
		previous: func(payload []byte) (string, bool) {
			return "", !ojson.GetBytesNoCopy(payload, "previous_response_id").Exists()
		},
	},
}

// keeperCodexHTTP accepts a Codex credential whose sends take plain HTTP to the
// one endpoint its wire proof covers, with no WebSocket upgrade: an OpenAI API
// key to OpenAI's own API, or a ChatGPT login (not SIWC, which sends to that
// API) to the Codex backend with its workspace known.
func keeperCodexHTTP(a *Auth) bool {
	websockets, _ := a.BoolOption("websockets")
	httpToWebsockets, _ := a.BoolOption(AttributeHTTPToWebsockets)
	if websockets || httpToWebsockets {
		return false
	}
	key := strings.TrimSpace(a.Attributes[AttributeAPIKey])
	baseURL := strings.TrimSuffix(strings.TrimSpace(a.Attributes["base_url"]), "/")
	switch a.AuthKind() {
	case AuthKindAPIKey:
		return key != "" && baseURL == "https://api.openai.com/v1"
	case AuthKindOAuth:
		workspace, _ := a.Metadata["account_id"].(string)
		return key == "" && !IsCodexUseSIWC(a) && strings.TrimSpace(workspace) != "" &&
			(baseURL == "" || baseURL == "https://chatgpt.com/backend-api/codex")
	}
	return false
}

// keeperGeminiAPIKey accepts a Gemini API key whose sends go to Google's own
// Gemini API, the one host its wire proof covers: not a key to another base
// URL (a relay or a proxy), and not the Interactions provider's.
func keeperGeminiAPIKey(a *Auth) bool {
	for key := range a.Attributes {
		if strings.HasPrefix(key, "header:") {
			return false
		}
	}
	baseURL := strings.TrimSuffix(strings.TrimSpace(a.Attributes["base_url"]), "/")
	return strings.EqualFold(strings.TrimSpace(a.Provider), "gemini") && a.AuthKind() == AuthKindAPIKey &&
		strings.TrimSpace(a.Attributes[AttributeAPIKey]) != "" &&
		(baseURL == "" || baseURL == "https://generativelanguage.googleapis.com")
}

// keeperCompatPinned accepts an API key to one of the compat upstreams whose
// keeper wire is proved.
func keeperCompatPinned(a *Auth) bool { return KeeperMoonshotAPIKey(a) || KeeperOpenRouterAPIKey(a) }

// keeperCompatRules reports whether the payload rules leave a compat account's
// requests as its entry measures them: no rule can reach a cache field or, on
// OpenRouter, choose the route.
func (m *Manager) keeperCompatRules(a *Auth, model string) bool {
	return m.ProvimuxAdds(a, model) != nil && !(KeeperOpenRouterAPIKey(a) && m.provimuxReroutes(a))
}

// The executor type is shared across compat providers. Lookup, scheduling
// and the row's provider still use the full, user-specific executor key.
func keeperKind(provider string) string {
	if provider == util.OpenAICompatibleProviderKey(provider) {
		return "openai-compatibility"
	}
	return provider
}

// keeperProvider is the executor and scheduling provider of a's sends.
func keeperProvider(a *Auth) string {
	return canonicalSchedulingProvider(executorKeyFromAuth(a))
}

// keeperPinnable reports whether a's sends of protocol can carry a pin to
// provider: a credential of that provider, one the protocol pins, that no
// plugin made or changed and that the protocol vouches for. It reads only the
// credential, so a model list states it per account.
func keeperPinnable(hooks *provimuxEntryHooks, protocol keeperProtocol, provider string, a *Auth) bool {
	vouch, pinned := protocol.providers[keeperKind(provider)]
	return pinned && hooks != nil && a != nil && keeperProvider(a) == provider && hooks.vouch(a) && vouch(a)
}

// AuthSupportsKeeperPin reports whether a keeper can pin protocol to a, as the
// protocol-3 model list advertises it on a's account row.
func (m *Manager) AuthSupportsKeeperPin(a *Auth, protocol string) bool {
	spec, known := keeperProtocols[protocol]
	hooks := provimuxAnswerEntry.Load()
	if m == nil || !known || a == nil || !logging.ProvimuxAnsweredBy() || !keeperPinnable(hooks, spec, keeperProvider(a), a) {
		return false
	}
	if keeperKind(keeperProvider(a)) != "openai-compatibility" {
		return true
	}
	exec := m.ProvimuxServingExecutor(a)
	if exec == nil || hooks.kind(exec) != "openai-compatibility" || m.HomeEnabled() || !m.keeperCompatRules(a, "") {
		return false
	}
	// Listing has no request override. The executor checks the effective
	// request, account or global setting again at the actual send.
	proxyURL := strings.TrimSpace(a.ProxyURL)
	if cfg := m.runtimeConfigSnapshot(); proxyURL == "" && cfg != nil {
		proxyURL = cfg.ProxyURL
	}
	proxy, err := proxyutil.Parse(proxyURL)
	return err == nil && KeeperCompatDirect(a, proxy)
}
