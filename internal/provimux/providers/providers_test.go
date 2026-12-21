package providers

import (
	"maps"
	"slices"
	"testing"
)

// Independent of metadata and generation: additions and withdrawals require review.
func TestEntryHostParity(t *testing.T) {
	want := map[string]string{
		"api.cerebras.ai":  "cerebras",
		"api.deepseek.com": "deepseek",
		"api.fireworks.ai": "fireworks-ai",
		"api.groq.com":     "groq",
		"api.mistral.ai":   "mistral",
		"api.moonshot.ai":  "moonshotai",
		"api.together.ai":  "togetherai",
		"api.together.xyz": "togetherai",
		"openrouter.ai":    "openrouter",
	}
	if !maps.Equal(entryHostProviders, want) {
		t.Fatalf("unexpected API key host assignment: %v", entryHostProviders)
	}
	for host, owner := range want {
		if got, ok := EntryProviderForAPIKeyHost(host); !ok || got != owner {
			t.Errorf("%s: got (%q, %t), want %s", host, got, ok, owner)
		}
	}
	for _, host := range []string{"", "OpenRouter.ai", " openrouter.ai", "openrouter.ai.", "eu.openrouter.ai", "openrouter.ai:443", "api.z.ai", "generativelanguage.googleapis.com"} {
		if got, ok := EntryProviderForAPIKeyHost(host); ok || got != "" {
			t.Errorf("%q unexpectedly matched %q", host, got)
		}
	}
}

func TestSelections(t *testing.T) {
	want := []string{
		"anthropic", "antigravity", "cerebras", "claude-subscription", "deepseek", "devin", "fireworks-ai",
		"github-copilot", "google", "google-ai-ultra", "google-vertex", "groq", "meta-subscription", "mistral",
		"moonshotai", "openai", "openai-codex", "openrouter", "togetherai", "xai",
	}
	listings := slices.Insert(slices.Clone(want), 12, "kimi-code-plan-global")
	for range 2 {
		entries, all := EntryProviders(), ListingProviders()
		if !slices.Equal(entries, want) || !slices.Equal(all, listings) {
			t.Fatalf("entry providers %v, listing providers %v", entries, all)
		}
		clear(entries)
		clear(all)
	}
}
