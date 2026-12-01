package models

import "github.com/router-for-me/CLIProxyAPI/v8/internal/registry"

// ProvimuxPublishedLimits are the values of the entries a model's routes name (providers.dev's reading rules R2, R7,
// R8), as Provimux tells them in a Codex client catalog. A nil number is unknown; a false Known is unknown.
type ProvimuxPublishedLimits struct {
	Window, MaxOutput *int
	Levels            []string
	LevelsKnown       bool
	InputKinds        []string
	InputKindsKnown   bool
}

// ProvimuxApplyPublished writes on one model of a Codex client catalog the window, the output limit, the reasoning
// levels and the kinds of input of the entries its routes name, in place of the template's and the registry's:
// context_window and max_context_window null where unknown (Codex then uses its own default), max_tokens left out,
// no reasoning level offered (an empty list, no default) and input_modalities left out (with the image detail flag)
// where unknown. The registry's values still shape what the gateway sends; they are not told here.
func ProvimuxApplyPublished(entry map[string]any, values ProvimuxPublishedLimits, clientVersion string) {
	if values.Window != nil {
		entry["context_window"], entry["max_context_window"] = *values.Window, *values.Window
	} else {
		entry["context_window"], entry["max_context_window"] = nil, nil
	}
	if values.MaxOutput != nil {
		entry["max_tokens"] = *values.MaxOutput
	} else {
		delete(entry, "max_tokens")
	}
	if values.LevelsKnown {
		applyCodexClientThinkingMetadata(entry, &registry.ThinkingSupport{Levels: append([]string{}, values.Levels...)}, clientVersion)
	} else {
		entry["supported_reasoning_levels"] = []any{}
		delete(entry, "default_reasoning_level")
	}
	if kinds := filterCodexInputModalities(values.InputKinds); values.InputKindsKnown && len(kinds) > 0 {
		entry["input_modalities"] = kinds
		if hasImageModality(kinds) {
			entry["supports_image_detail_original"] = false
		} else {
			delete(entry, "supports_image_detail_original")
		}
	} else {
		delete(entry, "input_modalities")
		delete(entry, "supports_image_detail_original")
	}
}
