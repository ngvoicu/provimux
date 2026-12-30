// Package providers defines the fixed selection shared by readings and model lists.
package providers

import (
	"maps"
	"slices"
	"strings"
)

// EntryProviderForAPIKeyHost looks up an exact, canonical hostname. The caller
// checks the credential kind, signer and HTTPS authority before using it.
func EntryProviderForAPIKeyHost(host string) (string, bool) {
	provider, ok := entryHostProviders[host]
	return provider, ok
}

// The native rows of modellists.EntryProvider are selected by credential and
// signer. Generic API key hosts can have multiple aliases for the same owner.
var entryProviders = withOwners([]string{
	"anthropic", "antigravity", "claude-subscription", "devin", "github-copilot",
	"google", "google-ai-ultra", "google-vertex", "meta-subscription", "openai", "openai-codex", "xai",
}, entryHostProviders)

func withOwners(native []string, owners map[string]string) []string {
	all := slices.AppendSeq(slices.Clone(native), maps.Values(owners))
	slices.Sort(all)
	return slices.Compact(all)
}

// EntryProviders returns every providers.dev provider the map can name, sorted. Provimux asks providers.dev for
// the readings of exactly these, whatever accounts a user holds.
func EntryProviders() []string { return slices.Clone(entryProviders) }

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
	// Ultra uses its plan entries for discovery.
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
	slices.Sort(out)
	return out
}

var listingProviders = withOwners(entryProviders, shapingListings)

// ListingProviders returns the providers.dev providers Provimux fetches readings for, sorted and unique: every
// provider the request-to-provider map can name (EntryProviders) plus every shaping provider (shapingListings).
// The list is a constant of Provimux: it says nothing about which accounts a user holds.
func ListingProviders() []string { return slices.Clone(listingProviders) }
