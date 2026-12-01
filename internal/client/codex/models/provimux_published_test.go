package models

import "testing"

// The levels told on a Codex catalog are the entry's, filtered by the client's version as the catalog filters them;
// unknown levels, window and kinds of input are not told.
func TestProvimuxApplyPublishedFiltersLevelsByClientVersion(t *testing.T) {
	window, output := 400000, 128000
	efforts := func(entry map[string]any) []string {
		var out []string
		for _, raw := range entry["supported_reasoning_levels"].([]any) {
			out = append(out, raw.(map[string]any)["effort"].(string))
		}
		return out
	}
	published := ProvimuxPublishedLimits{Window: &window, MaxOutput: &output, Levels: []string{"low", "medium", "high", "max", "ultra"},
		LevelsKnown: true, InputKinds: []string{"text", "image", "audio"}, InputKindsKnown: true}
	newer := map[string]any{"context_window": 1, "max_tokens": 2}
	ProvimuxApplyPublished(newer, published, "0.149.1")
	if newer["context_window"] != 400000 || newer["max_context_window"] != 400000 || newer["max_tokens"] != 128000 ||
		len(efforts(newer)) != 5 || len(newer["input_modalities"].([]any)) != 2 {
		t.Fatalf("newer client: %v", newer)
	}
	older := map[string]any{}
	ProvimuxApplyPublished(older, published, "0.137.0")
	for _, effort := range efforts(older) {
		if effort == "max" || effort == "ultra" {
			t.Fatalf("older client got %q: %v", effort, efforts(older))
		}
	}
	unknown := map[string]any{"context_window": 1, "max_tokens": 2, "input_modalities": []any{"text"}, "supported_reasoning_levels": []any{map[string]any{"effort": "high"}},
		"default_reasoning_level": "high", "supports_image_detail_original": false}
	ProvimuxApplyPublished(unknown, ProvimuxPublishedLimits{}, "0.149.1")
	if unknown["context_window"] != nil || unknown["max_context_window"] != nil || len(unknown["supported_reasoning_levels"].([]any)) != 0 {
		t.Fatalf("unknown: %v", unknown)
	}
	for _, key := range []string{"max_tokens", "input_modalities", "default_reasoning_level", "supports_image_detail_original"} {
		if _, present := unknown[key]; present {
			t.Fatalf("unknown: %s told: %v", key, unknown)
		}
	}
}
