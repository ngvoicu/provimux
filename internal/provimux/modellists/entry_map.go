package modellists

// Which providers.dev entry an answer is (prices-and-cache.md 6.1; answered-by.md 4.2 and 4.3).
//
// An entry is <providers.dev provider>/<model id>. It is worked out from the request the gateway sent for an answer:
// the host the request went to, the names of its credential headers and the model id in it, read from the request as
// the transport was handed it; and from the credential that sent it: the gateway's provider of it (which executor
// sent) and its kind. The account's configured base URL, the registry and anything providers.dev sent are not read.
// Exact or nothing: what the map has no row for has no entry, and nothing is guessed from a model's name. No request:
// this is a map, the same with providers.dev off or unreachable. An entry says where the model would be, not that
// providers.dev has it.

import (
	"sort"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// The signers: which credential headers a request carries, by name only (answered-by.md 4.2).
const (
	SignerAPIKey        = "x-api-key"     // x-api-key and no Authorization
	SignerAuthorization = "authorization" // Authorization and no x-api-key
	SignerBoth          = "both"          // both
)

// entryHostProviders: a key's request to exactly one of these hosts is that providers.dev provider, whatever the
// gateway's own provider of the key (an OpenAI-compatible entry's name is the operator's choice). The ids are
// providers.dev's (its providers' base_url, site data of 2026-11-26).
var entryHostProviders = map[string]string{
	"openrouter.ai":    "openrouter",
	"api.deepseek.com": "deepseek",
	"api.moonshot.ai":  "moonshotai",
	"api.mistral.ai":   "mistral",
	"api.groq.com":     "groq",
	"api.cerebras.ai":  "cerebras",
	"api.fireworks.ai": "fireworks-ai",
	"api.together.ai":  "togetherai",
	// Together's API host as providers.dev itself states it.
	"api.together.xyz": "togetherai",
}

// entryProviders is every providers.dev provider EntryProvider can answer, sorted: the logins' and keys' rows of
// the map and the hosts of entryHostProviders.
var entryProviders = []string{
	"anthropic", "antigravity", "cerebras", "claude-subscription", "deepseek", "devin", "fireworks-ai",
	"github-copilot", "google", "google-ai-ultra", "google-vertex", "groq", "meta-subscription", "mistral",
	"moonshotai", "openai", "openai-codex", "openrouter", "togetherai", "xai",
}

// EntryProviders returns every providers.dev provider the map can name, sorted. Provimux asks providers.dev for
// the readings of exactly these, whatever accounts a user holds.
func EntryProviders() []string { return append([]string(nil), entryProviders...) }

// shapingListings maps a login type to the providers.dev provider whose readings fill the gaps of the catalog and
// of a learned model in what the gateway registers to shape the requests it sends (model-lists.md 13.5).
var shapingListings = map[string]string{
	"claude":      "claude-subscription",
	"codex":       "openai-codex",
	"copilot":     "github-copilot",
	"antigravity": "antigravity",
	"devin":       "devin",
	"meta":        "meta-subscription",
	"kimi":        "kimi-code-plan-global",
	"xai":         "xai",
	"gemini":      "google",
	"aistudio":    "google",
	"vertex":      "google-vertex",
	// Google AI Ultra. No section of the catalog overlay or of the learned models is google-ultra yet
	// (model-lists.md 13.5), so nothing is filled from this row today: it names the listing such a section reads.
	"google-ultra": "google-ai-ultra",
}

// ListingProvider returns the providers.dev provider whose readings shape the requests of a login type, or "".
func ListingProvider(loginType string) string {
	return shapingListings[strings.ToLower(strings.TrimSpace(loginType))]
}

// LoginTypesOf returns the login types whose shaping provider is provider, sorted.
func LoginTypesOf(provider string) []string {
	var out []string
	for loginType, listing := range shapingListings {
		if listing == provider {
			out = append(out, loginType)
		}
	}
	sort.Strings(out)
	return out
}

// ListingProviders returns the providers.dev providers Provimux fetches readings for, sorted and unique: every
// provider the request-to-provider map can name (EntryProviders) plus every shaping provider (shapingListings).
// The list is a constant of Provimux: it says nothing about which accounts a user holds.
func ListingProviders() []string {
	seen := map[string]bool{}
	var out []string
	for _, provider := range EntryProviders() {
		seen[provider] = true
		out = append(out, provider)
	}
	for _, provider := range shapingListings {
		if !seen[provider] {
			seen[provider] = true
			out = append(out, provider)
		}
	}
	sort.Strings(out)
	return out
}

// antigravityHosts are the hosts an Antigravity login's own backend answers on.
var antigravityHosts = map[string]bool{
	"cloudcode-pa.googleapis.com":               true,
	"daily-cloudcode-pa.googleapis.com":         true,
	"daily-cloudcode-pa.sandbox.googleapis.com": true,
}

// EntryProvider returns the providers.dev provider of a request by the gateway's provider of the credential that sent
// it, the credential's kind ("oauth" or "apikey"), the lower-case host the request went to (over https on the default
// port: the caller's to check) and its signer (SignerAPIKey, SignerAuthorization, SignerBoth or ""), or "" where the
// map of prices-and-cache.md 6.1 has no row.
func EntryProvider(provider, kind, host, signer string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	kind = strings.ToLower(strings.TrimSpace(kind))
	host = strings.ToLower(strings.TrimSpace(host))
	signer = strings.ToLower(strings.TrimSpace(signer))
	if host == "" || (kind != "oauth" && kind != "apikey") {
		return ""
	}
	if kind == "apikey" {
		if entry, ok := entryHostProviders[host]; ok {
			return entry
		}
	}
	switch provider {
	case "claude":
		// The signer, not the kind: a login's token configured as a key is sent as a login's token.
		if host == "api.anthropic.com" {
			switch signer {
			case SignerAuthorization:
				return "claude-subscription"
			case SignerAPIKey:
				return "anthropic"
			}
		}
	case "codex":
		if kind == "oauth" && host == "chatgpt.com" {
			return "openai-codex"
		}
		if kind == "apikey" && host == "api.openai.com" {
			return "openai"
		}
	case "copilot":
		if kind == "oauth" && (host == "api.githubcopilot.com" || strings.HasSuffix(host, ".githubcopilot.com")) {
			return "github-copilot"
		}
	case "antigravity":
		if kind == "oauth" && antigravityHosts[host] {
			return "antigravity"
		}
	case "devin":
		if kind == "oauth" && host == "server.codeium.com" {
			return "devin"
		}
	case "meta":
		if kind == "oauth" && host == "api.meta.ai" {
			return "meta-subscription"
		}
	case "xai":
		if kind == "apikey" && host == "api.x.ai" {
			return "xai"
		}
	case "gemini":
		if kind == "apikey" && host == "generativelanguage.googleapis.com" {
			return "google"
		}
	case "google-ultra":
		// A Google AI Ultra login: its per-user quota requests to the Gemini API's own host, signed with the login's
		// token. A Gemini key on that host is the gemini row's; another host or another kind has none.
		if kind == "oauth" && host == "generativelanguage.googleapis.com" {
			return "google-ai-ultra"
		}
	case "vertex":
		if GoogleVertexHost(host) {
			return "google-vertex"
		}
	}
	return ""
}

// GoogleVertexHost reports whether host is a host the Vertex executor treats as Google's own: the executor's rule
// (helps.IsGoogleVertexHost), given the host alone, so its fallback for a base URL that does not parse never applies
// here. An empty host is none.
func GoogleVertexHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || strings.ContainsAny(host, "/:@?#") {
		return false
	}
	return helps.IsGoogleVertexHost("https://" + host)
}

// EntryModel resolves a provider's outbound wire model ID to its canonical providers.dev entry model ID using the
// held readings catalog (Devin variant lookup and OpenRouter routing suffixes).
func EntryModel(catalog *readings.Catalog, provider, sentModel string) string {
	return catalog.ResolveEntryModel(provider, sentModel)
}

// EntryRef joins a providers.dev provider and a model id as providers.dev writes a reference, or "" when either is
// empty. A provider never contains a slash; a model id may.
func EntryRef(provider, model string) string {
	provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
	if provider == "" || model == "" || strings.Contains(provider, "/") {
		return ""
	}
	return provider + "/" + model
}

// ExpectedEntry is the expected entry ref of a route, written as a string or null where Ref is empty.
type ExpectedEntry struct{ Ref string }

// MarshalJSON writes the ref, or null.
func (e ExpectedEntry) MarshalJSON() ([]byte, error) {
	if e.Ref == "" {
		return []byte("null"), nil
	}
	return json.Marshal(e.Ref)
}
