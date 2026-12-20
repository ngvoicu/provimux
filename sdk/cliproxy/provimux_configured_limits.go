package cliproxy

import "strings"

const (
	oneMillionContextSuffix = "[1m]"
	oneMillionContextTokens = 1_000_000
)

// inheritStaticModelLimits fills the context window and output limit a configured
// model leaves unset from the catalog entry of its upstream model. Without them,
// clients such as the Codex model list fall back to template defaults. Values
// set in the configuration (max-context-length) win. Gemini catalog entries keep
// their limits in InputTokenLimit and OutputTokenLimit instead. A "[1m]" variant
// (claude-sonnet-4-5-20250929[1m]) resolves to its base entry but has a
// one-million-token window, so only its output limit comes from that entry.
func inheritStaticModelLimits(info, staticInfo *ModelInfo, upstreamName string) {
	if info == nil || staticInfo == nil {
		return
	}
	contextLength := staticInfo.ContextLength
	if contextLength <= 0 {
		contextLength = staticInfo.InputTokenLimit
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(upstreamName)), oneMillionContextSuffix) && contextLength < oneMillionContextTokens {
		contextLength = oneMillionContextTokens
	}
	maxCompletionTokens := staticInfo.MaxCompletionTokens
	if maxCompletionTokens <= 0 {
		maxCompletionTokens = staticInfo.OutputTokenLimit
	}
	if info.ContextLength <= 0 && contextLength > 0 {
		info.ContextLength = contextLength
	}
	if info.MaxCompletionTokens <= 0 && maxCompletionTokens > 0 {
		info.MaxCompletionTokens = maxCompletionTokens
	}
}
