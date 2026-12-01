package cliproxy

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// The critical review of P3 (findings 1 to 6), as listings are no model's data: a listing row that differs from the
// catalog in every field it states changes no value the catalog states and fills no gap, in the catalog's readers
// (registrations, LookupModelInfo, the executors' lookups).

// provimuxReviewLoad makes providers.dev's held document the one served: the listings given, fetched by the
// real client from a test server.
func provimuxReviewLoad(t *testing.T, listings ...map[string]any) {
	t.Helper()
	pd := provimuxPD(t)
	// date-safe: a published page's generated_at, compared only with other documents' (never with a clock).
	pd.serve(http.StatusOK, `"review"`, provimuxPDPage("2026-11-24T04:20:11Z", listings...))
	cfg := &config.Config{}
	cfg.Models.PublishedLists = new(true)
	(&Service{cfg: cfg}).refreshPublishedLists(t.Context(), cfg)
	if state := provimuxPublishedStateOf(); state.State != "held" {
		t.Fatalf("document not held: %+v", state)
	}
}

// provimuxReviewRow is a row that states every field, each different from the catalog model's.
func provimuxReviewRow(raw *ModelInfo) map[string]any {
	window := provimuxFirstPositive(raw.ContextLength, raw.InputTokenLimit)*2 + 1000
	return map[string]any{"id": raw.ID, "name": raw.DisplayName + " (providers.dev)", "context_window": window,
		"max_output":       provimuxFirstPositive(raw.MaxCompletionTokens, raw.OutputTokenLimit)/2 + 1,
		"input_modalities": []string{"text", "pdf"}, "output_modalities": []string{"text", "image"},
		"reasoning": map[string]any{"supported": false, "levels": []string{"low", "medium", "high"}, "budget_min": 1, "budget_max": 999,
			"can_disable": true, "dynamic": false, "disable_with": "off"},
		"web_search": true, "aliases": []string{}}
}

// provimuxReviewUnchanged fails for every field the catalog states that a reader sees differently. The
// thinking block and web search are compared whole.
func provimuxReviewUnchanged(t *testing.T, label string, raw, seen *ModelInfo) {
	t.Helper()
	if seen == nil {
		t.Fatalf("%s: not found", label)
	}
	var diffs []string
	if raw.DisplayName != "" && raw.DisplayName != seen.DisplayName {
		diffs = append(diffs, "name "+raw.DisplayName+" -> "+seen.DisplayName)
	}
	if raw.ContextLength != 0 && raw.ContextLength != seen.ContextLength || raw.InputTokenLimit != 0 && raw.InputTokenLimit != seen.InputTokenLimit {
		diffs = append(diffs, "context")
	}
	if raw.MaxCompletionTokens != 0 && raw.MaxCompletionTokens != seen.MaxCompletionTokens || raw.OutputTokenLimit != 0 && raw.OutputTokenLimit != seen.OutputTokenLimit {
		diffs = append(diffs, "output")
	}
	if len(raw.SupportedInputModalities) > 0 && !reflect.DeepEqual(raw.SupportedInputModalities, seen.SupportedInputModalities) {
		diffs = append(diffs, "input modalities")
	}
	if len(raw.SupportedOutputModalities) > 0 && !reflect.DeepEqual(raw.SupportedOutputModalities, seen.SupportedOutputModalities) {
		diffs = append(diffs, "output modalities")
	}
	if !reflect.DeepEqual(raw.Thinking, seen.Thinking) {
		diffs = append(diffs, "thinking")
	}
	if !reflect.DeepEqual(raw.NativeCapabilities, seen.NativeCapabilities) {
		diffs = append(diffs, "web search")
	}
	if len(diffs) > 0 {
		t.Errorf("%s: providers.dev changed what the catalog states: %s", label, strings.Join(diffs, ", "))
	}
}

// provimuxReviewCatalog is a section's catalog models.
func provimuxReviewCatalog(section string) []*ModelInfo {
	if section == "aistudio" || section == "vertex" {
		return registry.GetStaticModelDefinitionsByChannel(section)
	}
	return registry.ProvimuxCatalogModels(section)
}

// provimuxReviewRawCatalog is a section's catalog models as the catalog states them.
func provimuxReviewRawCatalog(section string) []*ModelInfo {
	return provimuxReviewCatalog(section)
}

// provimuxWindowOf and provimuxOutputOf are a model's window and output limit, 0 when it states none.
func provimuxWindowOf(model *ModelInfo) int {
	return provimuxFirstPositive(model.ContextLength, model.InputTokenLimit)
}

func provimuxOutputOf(model *ModelInfo) int {
	return provimuxFirstPositive(model.MaxCompletionTokens, model.OutputTokenLimit)
}

// provimuxReviewSection serves one row per catalog model of section (listing provider) and checks every
// model through the channel lookup, against what the lookup gave before the document.
func provimuxReviewSection(t *testing.T, section, channel, provider string, ids ...string) {
	t.Helper()
	var rows []map[string]any
	var raws, before []*ModelInfo
	for _, model := range provimuxReviewCatalog(section) {
		if len(ids) > 0 && !containsFold(ids, model.ID) {
			continue
		}
		raw := model
		raws = append(raws, raw)
		before = append(before, registry.LookupStaticModelInfoByChannel(raw.ID, channel))
		rows = append(rows, provimuxReviewRow(raw))
	}
	if len(raws) == 0 {
		t.Fatalf("%s: no catalog model of %v", section, ids)
	}
	provimuxReviewLoad(t, provimuxPDListing(provider, rows...))
	for i, raw := range raws {
		// What a reader saw without providers.dev (the catalog, or the definition Provimux keeps in code for
		// the same id) must be what it sees with it.
		provimuxReviewUnchanged(t, section+"/"+raw.ID, before[i], registry.LookupStaticModelInfoByChannel(raw.ID, channel))
	}
}

func containsFold(values []string, value string) bool {
	for _, candidate := range values {
		if strings.EqualFold(candidate, value) {
			return true
		}
	}
	return false
}

// Findings 1 and 2: Gemini's thinking budgets stay the catalog's (no levels added, no budget changed, no
// "can be off" from providers.dev), for Gemini keys, AI Studio and Vertex alike.
func TestProvimuxReviewGeminiThinkingUnchanged(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	provimuxReviewSection(t, "gemini", "gemini", "google")
	// The review's case, a budget model (gemini-flash-latest when written), taken from the catalog.
	flash := provimuxCatalogModel(t, "aistudio", provimuxReviewRawCatalog("aistudio"), "gemini-flash-latest", "a thinking budget model without levels",
		func(m *ModelInfo) bool { return m.Thinking != nil && len(m.Thinking.Levels) == 0 && m.Thinking.Max > 0 })
	provimuxReviewSection(t, "aistudio", "aistudio", "google")
	provimuxReviewSection(t, "vertex", "vertex", "google-vertex")
	if seen := registry.LookupStaticModelInfoByChannel(flash.ID, "aistudio"); seen == nil || seen.Thinking == nil || len(seen.Thinking.Levels) != 0 ||
		seen.Thinking.Max != flash.Thinking.Max {
		t.Fatalf("%s thinking = %+v", flash.ID, seen)
	}
}

// Finding 3: gemini-4-argon's output limit (65536 in the catalog when written; providers.dev said 32768)
// stays. The model and its limit are the catalog's; providers.dev's row says half of it.
func TestProvimuxReviewGeminiArgonOutputUnchanged(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	raw := provimuxCatalogModel(t, "aistudio", provimuxReviewRawCatalog("aistudio"), "gemini-4-argon", "with an output limit",
		func(m *ModelInfo) bool { return provimuxOutputOf(m) > 1 })
	output := provimuxOutputOf(raw) / 2
	row := provimuxReviewRow(raw)
	row["max_output"] = output
	provimuxReviewLoad(t, provimuxPDListing("google", row))
	for _, channel := range []string{"aistudio", "gemini"} {
		if seen := registry.LookupStaticModelInfoByChannel(raw.ID, channel); seen != nil && provimuxOutputOf(seen) != provimuxOutputOf(raw) {
			t.Fatalf("%s %s output = %d/%d, catalog %d/%d", channel, raw.ID, seen.MaxCompletionTokens, seen.OutputTokenLimit,
				raw.MaxCompletionTokens, raw.OutputTokenLimit)
		}
	}
	provimuxReviewUnchanged(t, "aistudio/"+raw.ID, raw, registry.LookupStaticModelInfoByChannel(raw.ID, "aistudio"))
}

// Finding 4: Codex 6.1's window (272000 for gpt-6.1-sol in the catalog when written; providers.dev said
// 1050000) stays, in every plan's section. The model and its window are the catalog's; providers.dev's row
// says a larger one.
func TestProvimuxReviewCodex61WindowUnchanged(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	raw := provimuxCatalogModel(t, "codex", provimuxReviewRawCatalog("codex"), "gpt-6.1-sol", "with a window",
		func(m *ModelInfo) bool { return m.ContextLength > 0 })
	window := raw.ContextLength*4 + 1000
	row := provimuxReviewRow(raw)
	row["context_window"] = window
	provimuxReviewLoad(t, provimuxPDListing("openai-codex", row))
	for name, models := range map[string][]*ModelInfo{"pro": registry.GetCodexProModels(), "plus": registry.GetCodexPlusModels(), "team": registry.GetCodexTeamModels()} {
		for _, model := range models {
			if model.ID == raw.ID {
				provimuxReviewUnchanged(t, "codex-"+name+"/"+raw.ID, raw, model)
			}
		}
	}
	provimuxReviewUnchanged(t, "codex lookup", raw, registry.LookupStaticModelInfoByChannel(raw.ID, "codex"))
}

// Finding 5: xAI's and Copilot's catalog models keep every value the catalog states (the review's Copilot
// case: claude-haiku-4.5's window and output limit; Copilot's resolver reads this catalog).
func TestProvimuxReviewXAIAndCopilotUnchanged(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	provimuxReviewSection(t, "xai", "xai", "xai")
	provimuxReviewSection(t, "copilot", "copilot", "github-copilot")
	// The review's case (claude-haiku-4.5 when written) is among the models just checked: one that states a
	// window and an output limit.
	provimuxCatalogModel(t, "copilot", provimuxReviewRawCatalog("copilot"), "claude-haiku-4.5", "with a window and an output limit",
		func(m *ModelInfo) bool { return provimuxWindowOf(m) > 0 && provimuxOutputOf(m) > 0 })
}

// No gap is filled: a catalog model without a window or output limit (Vertex's Imagen models,
// imagen-4.0-ultra-generate-001 when written, taken from the catalog) keeps none when a listing states both.
func TestProvimuxReviewGapsAreNotFilled(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	raw := provimuxCatalogModel(t, "vertex", provimuxReviewRawCatalog("vertex"), "imagen-4.0-ultra-generate-001", "without a window or an output limit",
		func(m *ModelInfo) bool { return provimuxWindowOf(m) == 0 && provimuxOutputOf(m) == 0 })
	provimuxReviewLoad(t, provimuxPDListing("google-vertex", map[string]any{"id": raw.ID, "context_window": 8192,
		"max_input": 4096, "max_output": 2048, "name": "other", "aliases": []string{}}))
	seen := registry.LookupStaticModelInfoByChannel(raw.ID, "vertex")
	if seen == nil || provimuxWindowOf(seen) != 0 || provimuxOutputOf(seen) != 0 || seen.DisplayName != raw.DisplayName || seen.Thinking != nil {
		t.Fatalf("a listing filled a gap: %+v", seen)
	}
}
