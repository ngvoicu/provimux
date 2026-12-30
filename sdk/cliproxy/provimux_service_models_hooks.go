package cliproxy

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
)

// Provimux: what service_models.go calls.

// applyOpenRouterCatalog completes a model of an openai-compatibility entry that points at OpenRouter with what
// OpenRouter publishes for it. Configured values (max-context-length, thinking) still win.
func applyOpenRouterCatalog(info *ModelInfo, compat *config.OpenAICompatibility, model *config.OpenAICompatibilityModel) {
	if model.Image || !compatPointsAtOpenRouter(compat) {
		return
	}
	// OpenRouter's catalog is keyed by the plain model ID; a thinking suffix
	// (anthropic/claude-opus-5.5(max)) is stripped at request time too.
	upstream := strings.TrimSpace(thinking.ParseSuffix(strings.TrimSpace(model.Name)).ModelName)
	providerKey := util.OpenAICompatibleProviderKey(strings.ToLower(strings.TrimSpace(compat.Name)))
	if published, ok := registry.LookupOpenRouterModel(providerKey, upstream); ok {
		if info.ContextLength <= 0 && published.ContextLength > 0 {
			info.ContextLength = published.ContextLength
		}
		if info.MaxCompletionTokens <= 0 && published.MaxCompletionTokens > 0 {
			info.MaxCompletionTokens = published.MaxCompletionTokens
		}
		if model.Thinking == nil {
			if support := modelconfig.OpenRouterThinkingSupport(published.ReasoningEfforts); support != nil {
				info.Thinking = support
			}
		}
	}
	// OpenRouter model ids are "<vendor>/<model>": report the vendor as the owner, as for Vertex
	// publisher/model names, so clients see who made the model rather than the entry's name.
	if vendor := openRouterVendor(model.Name); vendor != "" {
		info.OwnedBy = vendor
	}
}

// inheritingStaticLookup is registry.LookupStaticModelInfoByChannel for the configured model info, which also takes
// from the entry it finds the limits the configuration leaves unset (inheritStaticModelLimits).
func inheritingStaticLookup(info *ModelInfo) func(lookupName, channel string) *ModelInfo {
	return func(lookupName, channel string) *ModelInfo {
		staticInfo := registry.LookupStaticModelInfoByChannel(lookupName, channel)
		inheritStaticModelLimits(info, staticInfo, lookupName)
		return staticInfo
	}
}

// compatPointsAtOpenRouter reports whether the entry's base URL is OpenRouter.
func compatPointsAtOpenRouter(compat *config.OpenAICompatibility) bool {
	return compat != nil && util.IsOpenRouterURL(compat.BaseURL)
}

// openRouterVendor returns the vendor part of an OpenRouter model id ("anthropic/claude-haiku-5.5" -> "anthropic",
// "~openai/gpt-sol-latest" -> "openai"), or "" when the id has none.
func openRouterVendor(modelName string) string {
	vendor, rest, ok := strings.Cut(strings.TrimSpace(modelName), "/")
	vendor = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(vendor), "~"))
	if !ok || vendor == "" || strings.TrimSpace(rest) == "" {
		return ""
	}
	return vendor
}
