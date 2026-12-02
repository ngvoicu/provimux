package cliproxy

import (
	"net/http"
	"strings"
	_ "unsafe" // go:linkname

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"

	// The executors' payload helpers: the function linked below is their own.
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// Provimux: where a payload rule can reach a request's cache fields, adds is null only for the rows a request of which
// the rule can apply to (prices-and-cache.md 5.2). Whether a rule applies is the executors' own decision, made per
// request in helps/payload_helpers.go: a rule applies when one of its model entries matches (payloadModelRulesMatchDoc:
// payloadModelSelectorMatches on each model candidate, then the entry's conditions on the body). The selector is linked
// here by name, not copied (the executors' package is protected, as for provimuxClaudeAdds1hCache), and asked, before
// any request, about everything a request for the row's model on its account can present to it:
//
//   - the model: each name ProvimuxPayloadRoute gives (the name asked, without the account's prefix, the alias, every
//     upstream model), with and without a thinking suffix; the executors pass the upstream model, the requested name
//     and its base (payloadModelCandidates);
//   - a client may ask in any case (the registry matches names regardless of case) and with any thinking suffix
//     ("name(high)"): an entry is asked in lower case about the names in lower case, which matches wherever a name in
//     another case could; and about the name followed by a suffix holding all of the entry's literal text, which
//     matches wherever any suffix could, for a pattern whose only wildcard is "*" and that holds no parenthesis (one
//     that does is read as matching each name whose asked form its text before the first "*" can begin);
//   - the protocol: each the executor of the account's kind passes (provimuxPayloadProtocols); "" where it is not
//     known, which the selector reads as any;
//   - the client's format (from-protocol), its headers and the entry's conditions on the body depend on the request:
//     read as matching.
//
// An executor that sends a model other than these (Antigravity's catalog variant, Copilot's route id, Devin's effort
// variant), or none on the closed list, is read as matching any entry. A rule with no model entry, or one whose
// entries are all empty, is read as reaching every row (it applies to none today: the executors match no entry there).

//go:linkname provimuxPayloadSelectorMatches github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps.payloadModelSelectorMatches
func provimuxPayloadSelectorMatches(entry config.PayloadModelRule, model, protocol, fromProtocol string, headers http.Header) bool

// provimuxPayloadProtocols are the protocols each built-in executor's paths pass to the payload rules (the translator
// format they send, or their identifier), read from the executors: Claude's "claude"; Codex's "codex" (its compaction
// "openai-response", its image paths "openai"); an OpenAI-compatible provider's "openai" ("openai-response" for a
// compaction); Meta's "meta"; Kimi's "openai" and "openai-response", and "claude" for a request in Claude's format it
// sends through the Claude executor; Gemini's and Vertex's "gemini" and "interactions". Another kind (xAI, whose
// format follows the request) is not listed: any protocol.
var provimuxPayloadProtocols = map[string][]string{
	"claude":               {"claude"},
	"codex":                {"codex", "openai-response", "openai"},
	"openai-compatibility": {"openai", "openai-response"},
	"meta":                 {"meta"},
	"kimi":                 {"openai", "openai-response", "claude"},
	"gemini":               {"gemini", "interactions"},
	"vertex":               {"gemini", "interactions"},
}

// provimuxPayloadNamesKnown are the kinds whose executors pass the payload rules only the names ProvimuxPayloadRoute
// gives (the upstream model, the requested name).
var provimuxPayloadNamesKnown = map[string]bool{
	"claude": true, "codex": true, "openai-compatibility": true, "meta": true, "kimi": true, "gemini": true, "vertex": true, "xai": true,
}

// provimuxPayloadMayReachCache reports whether a payload rule of cfg whose path may reach a cache field of the body
// (provimuxPathMayReachCacheFields) can apply to a request for model on auth.
func provimuxPayloadMayReachCache(cfg *config.Config, m *coreauth.Manager, auth *coreauth.Auth, model string) bool {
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
	names, exec := m.ProvimuxPayloadRoute(auth, model)
	kind := ""
	if exec != nil {
		kind = provimuxBuiltinKind(exec)
	}
	protocols, known := provimuxPayloadProtocols[kind]
	if !known {
		protocols = []string{""}
	}
	var probes []string
	if provimuxPayloadNamesKnown[kind] {
		seen := map[string]bool{}
		for _, name := range names {
			for _, id := range []string{name, thinking.ParseSuffix(name).ModelName} {
				id = strings.ToLower(strings.TrimSpace(id))
				if id != "" && !seen[id] {
					seen[id] = true
					probes = append(probes, id)
				}
			}
		}
	}
	for _, entries := range reaching {
		if provimuxPayloadEntriesMayMatch(entries, probes, protocols, provimuxPayloadNamesKnown[kind]) {
			return true
		}
	}
	return false
}

// provimuxPayloadEntriesMayMatch reports whether one of a rule's model entries can match a request presenting one of
// names (in lower case) under one of protocols, by the executors' selector; namesKnown false: under any name.
func provimuxPayloadEntriesMayMatch(entries []config.PayloadModelRule, names, protocols []string, namesKnown bool) bool {
	usable := 0
	for _, entry := range entries {
		pattern := strings.TrimSpace(entry.Name)
		if pattern == "" {
			continue // the selector matches no entry without a name
		}
		usable++
		probe := entry
		probe.Name = strings.ToLower(pattern)
		probe.FromProtocol, probe.Headers = "", nil // the client's format and headers: any
		suffix := "(" + strings.ReplaceAll(probe.Name, "*", "") + ")"
		// A pattern holding a parenthesis can match a suffix of any shape: read as matching each name whose asked
		// form (the name, or the name and a suffix) its text before the first wildcard can begin, the rest of the
		// pattern as matching.
		head, _, _ := strings.Cut(probe.Name, "*")
		parenthesised := strings.ContainsAny(pattern, "()")
		for _, protocol := range protocols {
			if !namesKnown || parenthesised {
				any := probe
				any.Name = "*"
				if !provimuxPayloadSelectorMatches(any, "*", protocol, "", nil) {
					continue // the protocol differs
				}
				if !namesKnown {
					return true
				}
				for _, name := range names {
					if strings.HasPrefix(name, head) || head == name || strings.HasPrefix(head, name+"(") {
						return true
					}
				}
				continue
			}
			for _, name := range names {
				if provimuxPayloadSelectorMatches(probe, name, protocol, "", nil) || provimuxPayloadSelectorMatches(probe, name+suffix, protocol, "", nil) {
					return true
				}
			}
		}
	}
	return usable == 0 // no model entry: read as reaching every row
}
