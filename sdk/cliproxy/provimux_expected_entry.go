package cliproxy

import (
	"net/url"
	"strings"
	"sync/atomic"

	xaiauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/xai"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: contract 2's two statements about an account before any answer (prices-and-cache.md 5.2): the entry the
// gateway expects for a model, where its routing leaves no doubt (decision D2), and what it adds to a request that
// selects a value providers.dev publishes. An answer still names its own entry from what was sent (answered-by.md 4);
// the expected entry is never written on an answer and never put in the record.
//
// "No doubt" is narrow on purpose: answered-by.md 4.1 lists the decisions an executor takes after the last thing a list
// can see. The expected entry is stated only where none of them applies:
//
//   - the gateway names entries at all (ProvimuxSoleUpstream: Provimux's own main, models.answered-by on, no plugin
//     for the credential or its provider) and the name resolves to one upstream model;
//   - no payload rule of the configuration can write, remove or replace the model (they run last, on the finished body);
//   - the host is fixed: the executor's default host, or the account's base URL, over https on the default port;
//   - the executor sends that model to that host as it is. The Claude, Codex, Gemini, xAI and OpenAI-compatible
//     executors do. The Antigravity (a variant chosen from its stored catalog per request), Devin (an effort variant),
//     Vertex (a route chosen by the alias), Copilot (the route's id), Meta (a base URL it may mint), Kimi and AI Studio
//     executors do not, and a Codex login with the second sign-in chooses its host by the client: none for them.
//
// Then the entry is the map's (modellists.EntryProvider) for that host, kind and signer, and the model as EntryModel
// reads it, as an answer's would be.

// provimuxExpectedConfig is the configuration in force, for the payload rules.
var provimuxExpectedConfig atomic.Pointer[config.Config]

func init() {
	coreauth.SetProvimuxExpected(provimuxExpectedEntry, provimuxAddsOf)
}

// provimuxExpectedEntry is the entry the gateway expects for model on auth, or "".
func provimuxExpectedEntry(m *coreauth.Manager, auth *coreauth.Auth, model string) string {
	if provimuxPayloadMayTouchModel(provimuxExpectedConfig.Load()) {
		return ""
	}
	upstream, kind, ok := m.ProvimuxSoleUpstream(auth, model)
	if !ok {
		return ""
	}
	if parsed := thinking.ParseSuffix(upstream); parsed.HasSuffix {
		upstream = parsed.ModelName // the executors send the model without its thinking suffix
	}
	authKind := auth.AuthKind()
	host, ok := provimuxExpectedHost(auth, kind, authKind)
	if !ok {
		return ""
	}
	provider := modellists.EntryProvider(auth.Provider, authKind, host, provimuxExpectedSigner(auth, kind, authKind))
	if provider == "" || provider == "xai" && !provimuxPaidXAI(auth) {
		return ""
	}
	return modellists.EntryRef(provider, modellists.EntryModel(provider, upstream))
}

// provimuxExpectedHost is the host the executor of kind sends auth's requests to, where it is fixed: the account's
// base URL when it has one (https on the default port), else the executor's default host. false where the executor
// decides the host otherwise.
func provimuxExpectedHost(auth *coreauth.Auth, kind, authKind string) (string, bool) {
	// The base URL as the executor reads it: its attribute; for xAI, else its metadata.
	base := strings.TrimSpace(auth.Attributes["base_url"])
	if base == "" && kind == "xai" {
		if value, okValue := auth.Metadata["base_url"].(string); okValue {
			base = strings.TrimSpace(value)
		}
	}
	var fallback string
	switch kind {
	case "claude":
		fallback = "https://api.anthropic.com"
	case "codex":
		if authKind == "oauth" && coreauth.IsCodexUseSIWC(auth) {
			return "", false // the second sign-in: the host follows the client
		}
		fallback = "https://chatgpt.com/backend-api/codex"
	case "gemini":
		if authKind != "apikey" {
			return "", false
		}
		fallback = "https://generativelanguage.googleapis.com"
	case "xai":
		if authKind != "apikey" {
			return "", false
		}
		fallback = xaiauth.DefaultAPIBaseURL
	case "openai-compatibility":
	default:
		return "", false
	}
	if base == "" {
		base = fallback
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "https" || parsed.Port() != "" || parsed.Hostname() == "" {
		return "", false
	}
	return strings.ToLower(parsed.Hostname()), true
}

// provimuxExpectedSigner is the credential header the request carries, where the map reads one (Claude on
// api.anthropic.com): a login's token, also one configured as a key, is sent as Authorization.
func provimuxExpectedSigner(auth *coreauth.Auth, kind, authKind string) string {
	if kind != "claude" {
		return ""
	}
	if authKind == "oauth" || strings.Contains(auth.Attributes["api_key"], "sk-ant-oat") {
		return modellists.SignerAuthorization
	}
	return modellists.SignerAPIKey
}

// provimuxPayloadMayTouchModel reports whether a payload rule of cfg names the body's model: a rule that sets or
// removes the path "model", or replaces text in it. Such a rule can make one name send two models, so no entry is
// expected anywhere while it is configured.
func provimuxPayloadMayTouchModel(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	isModel := func(path string) bool { return strings.EqualFold(strings.Trim(strings.TrimSpace(path), "./"), "model") }
	for _, rules := range [][]config.PayloadRule{cfg.Payload.Default, cfg.Payload.DefaultRaw, cfg.Payload.Override, cfg.Payload.OverrideRaw} {
		for _, rule := range rules {
			for path := range rule.Params {
				if isModel(path) {
					return true
				}
			}
		}
	}
	for _, rule := range cfg.Payload.Filter {
		for _, path := range rule.Params {
			if isModel(path) {
				return true
			}
		}
	}
	for _, rule := range cfg.Payload.Replace {
		for _, path := range rule.Target.Paths {
			if isModel(path) {
				return true
			}
		}
	}
	return false
}

// provimuxAddsOf is what the gateway adds to a request of auth that selects a value providers.dev publishes, by the
// control it selects. Today one: the Claude executor gives a breakpoint that carries no ttl the 1-hour cache
// ("cache.retention": "1h") on a Claude login, on a login's token configured as a key, and on a key whose fingerprint
// profile is Claude Code's, when the gateway places the request's cache breakpoints (a client other than Claude Code
// itself) and the request is no subagent's or probe's. A ttl the client wrote stays the client's.
func provimuxAddsOf(auth *coreauth.Auth) map[string]string {
	if auth == nil || !strings.EqualFold(strings.TrimSpace(auth.Provider), "claude") {
		return map[string]string{}
	}
	if auth.AuthKind() == "oauth" || strings.Contains(auth.Attributes["api_key"], "sk-ant-oat") || provimuxClaudeCodeProfile(auth) {
		return map[string]string{"cache.retention": "1h"}
	}
	return map[string]string{}
}

// provimuxClaudeCodeProfile reports whether a Claude key takes Claude Code's request fingerprint: its attribute or
// metadata fingerprint_profile, else its claude-api-key entry's fingerprint-profile.
func provimuxClaudeCodeProfile(auth *coreauth.Auth) bool {
	profile := strings.TrimSpace(auth.Attributes["fingerprint_profile"])
	for _, key := range []string{"fingerprint_profile", "fingerprint-profile"} {
		if profile != "" {
			break
		}
		if value, ok := auth.Metadata[key].(string); ok {
			profile = strings.TrimSpace(value)
		}
	}
	if profile == "" {
		if cfg := provimuxExpectedConfig.Load(); cfg != nil {
			apiKey, base := strings.TrimSpace(auth.Attributes["api_key"]), strings.TrimSpace(auth.Attributes["base_url"])
			for _, entry := range cfg.ClaudeKey {
				if apiKey == "" || !strings.EqualFold(strings.TrimSpace(entry.APIKey), apiKey) {
					continue
				}
				if base != "" && strings.TrimSpace(entry.BaseURL) != "" && !strings.EqualFold(strings.TrimSpace(entry.BaseURL), base) {
					continue
				}
				profile = entry.FingerprintProfile
				break
			}
		}
	}
	normalized, ok := config.NormalizeClaudeFingerprintProfile(profile)
	return ok && normalized == config.ClaudeFingerprintProfileClaudeCodeCLI
}
