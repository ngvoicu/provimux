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
// cache breakpoint it owns that carries no ttl the 1-hour cache ("cache.retention": "1h") when the account takes Claude
// Code's fingerprint and its latest answer did not say it draws on usage credits (then {}, as Claude Code drops to 5
// minutes there). That decision is the executors' own (provimuxClaudeAdds1hCache, their functions linked by name), read
// here, not copied, on each read: Claude's executor for every request of a Claude account, Kimi's for a request in Claude's format, which it
// sends through the Claude executor. The kinds of request it is not added to are in the contract;
// TestProvimuxAddsOnTheWire and TestProvimuxAddsFollowTheExecutor send them.
//
// {} says the gateway adds nothing; nil (written as null) says it is unknown. Where a payload rule of the configuration
// can reach a request's cache fields (they run last, on the finished body, and can write a lifetime the client never
// asked for or remove the one it did: Claude's cache_control and its ttl, OpenAI's and Codex's prompt_cache_options
// and prompt_cache_retention, a breakpoint's marker), adds is nil on every account, whatever models or protocol the
// rule is limited to, as the expected entry is null where one can reach the model (provimuxPayloadMayTouchCacheFields).
func provimuxAddsOf(auth *coreauth.Auth) map[string]string {
	if auth == nil {
		return map[string]string{}
	}
	cfg := provimuxExpectedConfig.Load()
	if provimuxPayloadMayTouchCacheFields(cfg) {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(auth.Provider)) {
	case "claude", "kimi":
	default:
		return map[string]string{}
	}
	if provimuxClaudeAdds1hCache(cfg, auth) {
		return map[string]string{"cache.retention": "1h"}
	}
	return map[string]string{}
}

// provimuxPayloadMayTouchCacheFields reports whether a payload rule of cfg (default, default-raw, override,
// override-raw, filter, or replace by path) has a path that may reach a cache field of the body
// (provimuxPathMayReachCacheFields). A replace rule by role edits message text only and cannot.
func provimuxPayloadMayTouchCacheFields(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	for _, rules := range [][]config.PayloadRule{cfg.Payload.Default, cfg.Payload.DefaultRaw, cfg.Payload.Override, cfg.Payload.OverrideRaw} {
		for _, rule := range rules {
			for path := range rule.Params {
				if provimuxPathMayReachCacheFields(path) {
					return true
				}
			}
		}
	}
	for _, rule := range cfg.Payload.Filter {
		for _, path := range rule.Params {
			if provimuxPathMayReachCacheFields(path) {
				return true
			}
		}
	}
	for _, rule := range cfg.Payload.Replace {
		for _, path := range rule.Target.Paths {
			if provimuxPathMayReachCacheFields(path) {
				return true
			}
		}
	}
	return false
}

// provimuxCacheControlContainers are the keys whose value can hold a cache breakpoint: Claude's system, messages and
// tools, the Responses format's input, and a content of any of them.
var provimuxCacheControlContainers = map[string]bool{"system": true, "messages": true, "tools": true, "input": true, "content": true}

// provimuxCacheFields are the keys of a body's cache fields, matched as whole path components, never inside another key
// (metadata.throttle_group holds no ttl): Claude's cache_control (with its ttl and type); OpenAI's and Codex's
// prompt_cache_options (with its ttl, mode and breakpoints), prompt_cache_retention, and a prompt_cache_breakpoint
// marker on an input item or part.
var provimuxCacheFields = map[string]bool{"cache_control": true, "prompt_cache_options": true, "prompt_cache_retention": true,
	"prompt_cache_breakpoint": true}

// provimuxPathMayReachCacheFields reports whether a payload rule's path may select a cache field of the body or
// something that holds one. The executor hands a rule's path to ojson as written (helps/payload_helpers.go:
// buildPayloadPath), and ojson's own path parser is not exported, so this reads the path conservatively ("can"):
//   - after any leading colons (ojson's key escape, ":system.1.cache_control.ttl"), a path one of whose components (in
//     any case) is a cache field (provimuxCacheFields), or that holds a wildcard (* or ?), can;
//   - so can a path that is empty, starts at the root or a modifier (".", "@"), or holds a query, an escape, a quote, a
//     pipe or another colon (#, (, \, ", |, :, ...);
//   - otherwise a path whose first step is system, messages, tools or input (in any case) can when it ends at one of
//     them as a whole, at an element of an array (a number, -1) or at a content; one that ends at another plain key
//     beside the breakpoints (messages.0.content.0.text, tools.0.description) cannot, nor can one outside them
//     (max_tokens, reasoning.effort, metadata.throttle_group).
func provimuxPathMayReachCacheFields(rulePath string) bool {
	p := strings.TrimLeft(strings.TrimSpace(rulePath), ":")
	if p == "" || strings.ContainsAny(p, "*?") {
		return true
	}
	if strings.HasPrefix(p, ".") || strings.HasPrefix(p, "@") || strings.ContainsAny(p, "\\|#@()!=<>\"'`:, ") {
		return true
	}
	steps := strings.Split(strings.ToLower(p), ".")
	for _, step := range steps {
		if provimuxCacheFields[step] {
			return true
		}
	}
	switch steps[0] {
	case "system", "messages", "tools", "input":
	default:
		return false
	}
	last := steps[len(steps)-1]
	if _, err := strconv.Atoi(last); err == nil || last == "" {
		return true
	}
	return provimuxCacheControlContainers[last]
}
