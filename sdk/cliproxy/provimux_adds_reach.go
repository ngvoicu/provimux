package cliproxy

import (
	"net/http"
	"strings"
	_ "unsafe" // go:linkname

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"

	// The executors' payload helpers: the function linked below is their own.
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// Provimux: where a payload rule can reach a request's cache fields (provimuxPathMayReachCacheFields), what an account
// adds is stated only where no such rule can apply to any request the account answers (prices-and-cache.md 5.2). The
// gateway accepts and rewrites model names in more ways than a list can enumerate in advance (aliases, pools, a
// suffix after a space, an image model the executor picks, a delegation to another executor), so model names are not
// used: the statement is the account's, the same on every model, and rests on the protocol alone.
//
//   - The account's kind (its serving executor's type, provimuxBuiltinKind) must be one whose every path that applies
//     payload rules was proven on the wire, with the protocols it passes (provimuxPayloadProtocols). Any other kind is
//     null as soon as a cache-reaching rule exists, as in pmx.4.
//   - For a listed kind, every cache-reaching rule must have model entries, each naming a protocol the kind's
//     executor never passes. A rule with no entry, or an entry with no protocol, reaches every account.
//   - Whether an entry's protocol matches is the executors' own comparison: their selector, linked by name, asked
//     with the name "*" (which it matches whatever the model), no client format and no headers, so only the protocol
//     decides. The client's format, its headers and the entry's conditions on the body are read as matching.
//   - The statement is computed from the committed configuration. It is as fresh as the list it is read from: a reload
//     commits the configuration before it replaces the executors, so for an instant a list can state the new
//     configuration while a request still leaves under the old one.

//go:linkname provimuxPayloadSelectorMatches github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps.payloadModelSelectorMatches
func provimuxPayloadSelectorMatches(entry config.PayloadModelRule, model, protocol, fromProtocol string, headers http.Header) bool

// provimuxPayloadProtocols are the kinds whose every request path was proven on the wire, each with the protocols its
// executor passes to the payload rules on those paths. TestProvimuxAddsProtocolSetsOnTheWire proves each path's protocol
// (a rule on it changes the request, a rule on any other of these leaves it), and
// TestProvimuxListedKindsApplyPayloadRulesOnlyWithTheirProtocols fails when an executor of a listed kind applies the
// rules with another protocol or reaches another executor.
//
//   - claude (the Claude executor's own accounts: a Claude login, an Anthropic key): "claude" on a turn, streamed or
//     not, and on a token count;
//   - codex (a Codex login, a Codex key, the WebSocket executor): "codex" on a turn, streamed or not, a WebSocket turn,
//     a token count and a hosted image's turn; "openai-response" on a compaction; "openai" on an image request;
//   - openai-compatibility (an OpenAI-compatible key: OpenRouter, a provider's own): "openai" on a turn, streamed or
//     not, a token count and an image request; "openai-response" on a compaction;
//   - meta (a Meta login or key): "meta" on a turn, streamed or not.
var provimuxPayloadProtocols = map[string][]string{
	"claude":               {"claude"},
	"codex":                {"codex", "openai-response", "openai"},
	"openai-compatibility": {"openai", "openai-response"},
	"meta":                 {"meta"},
}

// provimuxAddsOf is what the gateway adds to an ordinary conversation turn on auth that selects a value providers.dev
// publishes, by the control it selects (prices-and-cache.md 5.2, "adds"), the same for every model of auth. Today one:
// the Claude executor gives each cache breakpoint it owns that carries no ttl the 1-hour cache ("cache.retention":
// "1h") when the account takes Claude Code's fingerprint and its latest answer did not say it draws on usage credits
// (then {}, as Claude Code drops to 5 minutes there). That decision is the executors' own (provimuxClaudeAdds1hCache,
// their functions linked by name), read here, not copied, on each read: Claude's executor for every request of a
// Claude account, Kimi's for a request in Claude's format, which it sends through the Claude executor. The kinds of
// request it is not added to are in the contract; TestProvimuxAddsOnTheWire and TestProvimuxAddsFollowTheExecutor send
// them.
//
// {} says the gateway adds nothing; nil (written as null) says it is unknown: a cache-reaching payload rule of the
// committed configuration can apply to the account's requests (provimuxPayloadMayReachCache).
func provimuxAddsOf(m *coreauth.Manager, auth *coreauth.Auth, _ string) map[string]string {
	if auth == nil {
		return map[string]string{}
	}
	kind := ""
	if exec := m.ProvimuxServingExecutor(auth); exec != nil {
		kind = provimuxBuiltinKind(exec)
	}
	return provimuxAddsUnder(provimuxExpectedConfig.Load(), auth, kind)
}

// provimuxAddsUnder is what auth, served by an executor of kind, adds under cfg; nil where unknown.
func provimuxAddsUnder(cfg *config.Config, auth *coreauth.Auth, kind string) map[string]string {
	if provimuxPayloadMayReachCache(cfg, kind) {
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

// provimuxPayloadMayReachCache reports whether a payload rule of cfg whose path may reach a cache field of the body
// (provimuxPathMayReachCacheFields) can apply to a request of an account whose executor is of kind.
func provimuxPayloadMayReachCache(cfg *config.Config, kind string) bool {
	if cfg == nil {
		return false
	}
	var reaching [][]config.PayloadModelRule
	for _, rules := range [][]config.PayloadRule{cfg.Payload.Default, cfg.Payload.DefaultRaw, cfg.Payload.Override, cfg.Payload.OverrideRaw} {
		for _, rule := range rules {
			for path := range rule.Params {
				if provimuxPathMayReachCacheFields(path) {
					reaching = append(reaching, rule.Models)
					break
				}
			}
		}
	}
	for _, rule := range cfg.Payload.Filter {
		for _, path := range rule.Params {
			if provimuxPathMayReachCacheFields(path) {
				reaching = append(reaching, rule.Models)
				break
			}
		}
	}
	// A replace rule by role edits message text only and cannot; by path it can.
	for _, rule := range cfg.Payload.Replace {
		for _, path := range rule.Target.Paths {
			if provimuxPathMayReachCacheFields(path) {
				reaching = append(reaching, rule.Models)
				break
			}
		}
	}
	if len(reaching) == 0 {
		return false
	}
	protocols, listed := provimuxPayloadProtocols[kind]
	if !listed {
		return true
	}
	for _, entries := range reaching {
		if len(entries) == 0 {
			return true // no model entry: read as reaching every account (the executors apply it to none today)
		}
		for _, entry := range entries {
			if provimuxProtocolReaches(entry.Protocol, protocols) {
				return true
			}
		}
	}
	return false
}

// provimuxProtocolReaches reports whether a model entry naming protocol (as configured) can match a request an
// executor passes under one of protocols: the executors' selector, the name made irrelevant.
func provimuxProtocolReaches(protocol string, protocols []string) bool {
	probe := config.PayloadModelRule{Name: "*", Protocol: protocol}
	for _, passed := range protocols {
		if provimuxPayloadSelectorMatches(probe, "provimux-any-model", passed, "", nil) {
			return true
		}
	}
	return false
}
