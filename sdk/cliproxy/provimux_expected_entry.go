package cliproxy

import (
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync/atomic"

	xaiauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/xai"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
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

// provimuxExpectedEntry is the entry the gateway expects for model on auth, or "". Conservative: "" wherever anything
// between the route and the wire could change the model sent, the host, the signer, or whether the request names a
// model at all (TestProvimuxExpectedEntryIsWhatTheAnswerNames and TestProvimuxExpectedEntryReviewCases send each such
// route and compare).
func provimuxExpectedEntry(m *coreauth.Manager, auth *coreauth.Auth, model string) string {
	if provimuxPayloadMayTouchModel(provimuxExpectedConfig.Load()) || provimuxOverridesTheWire(auth) {
		return ""
	}
	upstream, kind, ok := m.ProvimuxSoleUpstream(auth, model)
	if !ok || provimuxModelMayGoUnnamed(kind, auth, model, upstream) {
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

// provimuxPayloadMayTouchModel reports whether a payload rule of cfg can reach the body's model: a rule that sets,
// removes or replaces text at a path whose first step can select the top-level `model` the way the executor resolves
// a rule's path (a gjson path, wildcards `*` and `?` included, a query, a modifier or the root). Such a rule can make one
// name send two models, so no entry is expected anywhere while it is configured, whatever models it is limited to.
func provimuxPayloadMayTouchModel(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	for _, rules := range [][]config.PayloadRule{cfg.Payload.Default, cfg.Payload.DefaultRaw, cfg.Payload.Override, cfg.Payload.OverrideRaw} {
		for _, rule := range rules {
			for path := range rule.Params {
				if provimuxPathMayReachModel(path) {
					return true
				}
			}
		}
	}
	for _, rule := range cfg.Payload.Filter {
		for _, path := range rule.Params {
			if provimuxPathMayReachModel(path) {
				return true
			}
		}
	}
	for _, rule := range cfg.Payload.Replace {
		for _, path := range rule.Target.Paths {
			if provimuxPathMayReachModel(path) {
				return true
			}
		}
	}
	return false
}

// provimuxPathMayReachModel reports whether a rule's path can select the top-level `model`: its first step matches
// "model" as a gjson key pattern, or the path is empty, the root, a modifier, a query or escaped (read as "can").
func provimuxPathMayReachModel(rulePath string) bool {
	rulePath = strings.TrimSpace(rulePath)
	if rulePath == "" || strings.HasPrefix(rulePath, "@") || strings.HasPrefix(rulePath, "..") || strings.HasPrefix(rulePath, "#") {
		return true
	}
	first, _, _ := strings.Cut(rulePath, ".")
	if strings.ContainsAny(first, `\|#@()!=<>`) {
		return true
	}
	matched, err := path.Match(strings.ToLower(first), "model")
	return err != nil || matched
}

// provimuxOverridingHeaders are the headers that, configured on an account, change the host a request is sent to or
// the credential it is signed with: the map reads both.
var provimuxOverridingHeaders = map[string]bool{
	"host": true, "authorization": true, "proxy-authorization": true, "x-api-key": true, "api-key": true, "x-goog-api-key": true,
}

// provimuxOverridesTheWire reports whether the account's configured headers name a host or a credential header (a
// second signer, a Host override), or the account sends over an upstream WebSocket (Codex, xAI), where no answer
// names an entry.
func provimuxOverridesTheWire(auth *coreauth.Auth) bool {
	for key := range auth.Attributes {
		name, ok := strings.CutPrefix(key, "header:")
		if ok && provimuxOverridingHeaders[strings.ToLower(strings.TrimSpace(name))] {
			return true
		}
	}
	return provimuxTruthy(auth.Attributes["websockets"]) || provimuxTruthy(auth.Metadata["websockets"])
}

func provimuxTruthy(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(typed))
		return err == nil && parsed
	}
	return false
}

// provimuxSpeechOnlyModels are the models whose requests the xAI executor sends with no model in their body (its
// text-to-speech sends the text and a voice): their answers name no entry.
var provimuxSpeechOnlyModels = map[string]bool{"grok-tts": true, "grok-voice-tts-1.0": true}

// provimuxModelMayGoUnnamed reports whether a request for model can leave without a model the map reads, or for an
// image model to another host: a speech-only model, a model whose output is audio, an image model (Codex sends some to
// the paid API's host).
func provimuxModelMayGoUnnamed(kind string, auth *coreauth.Auth, model, upstream string) bool {
	for _, id := range []string{model, upstream} {
		base := strings.ToLower(strings.TrimSpace(id))
		if i := strings.LastIndex(base, "/"); i >= 0 {
			base = base[i+1:]
		}
		if kind == "xai" && provimuxSpeechOnlyModels[base] {
			return true
		}
	}
	info := registry.GetGlobalRegistry().GetModelInfo(model, auth.Provider)
	if info == nil {
		info = registry.GetGlobalRegistry().GetModelInfo(model, "")
	}
	if info == nil {
		return false
	}
	if info.Type == registry.OpenAIImageModelType {
		return true
	}
	for _, modality := range info.SupportedOutputModalities {
		if strings.EqualFold(modality, "audio") {
			return true
		}
	}
	return false
}

// provimuxAddsOf is what the gateway adds to an ordinary conversation turn on auth that selects a value providers.dev
// publishes, by the control it selects (prices-and-cache.md 5.2, "adds"). Today one: the Claude executor gives each
// cache breakpoint that carries no ttl the 1-hour cache ("cache.retention": "1h") when the request takes Claude Code's
// fingerprint: a credential whose token is a Claude login's (sk-ant-oat…, a login or a login's token configured as a
// key) or a key whose fingerprint profile is Claude Code's. The kinds of request it is not added to are in the
// contract; TestProvimuxAddsOnTheWire sends each.
func provimuxAddsOf(auth *coreauth.Auth) map[string]string {
	if auth == nil || !strings.EqualFold(strings.TrimSpace(auth.Provider), "claude") {
		return map[string]string{}
	}
	if strings.Contains(provimuxClaudeToken(auth), "sk-ant-oat") || provimuxClaudeCodeProfile(auth) {
		return map[string]string{"cache.retention": "1h"}
	}
	return map[string]string{}
}

// provimuxClaudeToken is the credential the Claude executor signs with: the key, else the login's access token.
func provimuxClaudeToken(auth *coreauth.Auth) string {
	if token := strings.TrimSpace(auth.Attributes["api_key"]); token != "" {
		return token
	}
	if token, ok := auth.Metadata["access_token"].(string); ok {
		return strings.TrimSpace(token)
	}
	return ""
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
