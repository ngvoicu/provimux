package cliproxy

import (
	"math"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// Provimux: providers.dev's model-list gap filling, sourced from the single held readings catalog
// (provimux_readings.go; model-lists.md 13.5).
//
// For these overlays providers.dev fills gaps only: name, window, output limit and modalities.
// The separate Ultra discovery path uses plan entries (provimux_google_ultra_models.go).
// For a catalog model, the vendor fills empty fields first (13.1), then providers.dev
// fills the remaining gaps in provimuxCatalogOverlayOf. A model the catalog lacks (a learned
// model): the vendor's live list first; then the model's providers.dev reading, for those fields the vendor's
// list does not state, within the guards of provimuxComposeLearned; then the parser's placeholder (a name
// equal to the id, text output), never an invented limit. Which models a login offers is not decided here:
// its live list, else the catalog.
//
// What this fills is what the gateway registers to shape the requests it sends (an executor's default output
// limit, for one). It is never told to a client as a model's value: the model lists and the console's routes
// read the entries a model's routes name from the held readings catalog.

// provimuxPublishedListsOn is the option for this process: on, outside home mode.
func provimuxPublishedListsOn(cfg *config.Config) bool {
	if cfg == nil {
		return registry.CatalogSources{}.PublishedListsOn()
	}
	return cfg.Models.PublishedListsOn() && !cfg.Home.Enabled
}

// provimuxPublishedKey is the key a reading and a learned model are matched by: lower case, and for
// Devin without the devin/ namespace.
func provimuxPublishedKey(provider, id string) string {
	key := strings.ToLower(strings.TrimSpace(id))
	if provider == "devin" {
		key = strings.TrimPrefix(key, "devin/")
	}
	return key
}

// provimuxPublishedChanged recomputes the learned models of the sections and registers the models of
// their logins again, so a learned model's fields follow the updated readings.
func (s *Service) provimuxPublishedChanged(sections []string) {
	if len(sections) == 0 {
		return
	}
	want := map[string]bool{}
	var learned []string
	for _, section := range sections {
		want[section] = true
		if registry.ProvimuxLearnedSection(section) != "" {
			learned = append(learned, section)
		}
	}
	provimuxUpdateLearnedModels(learned...)
	if s == nil || s.coreManager == nil {
		return
	}
	for _, auth := range s.coreManager.List() {
		if auth == nil || auth.Disabled {
			continue
		}
		section := provimuxModelListType(auth)
		if section == "" {
			// An API key: it registers the same catalog sections, so their overlay reaches it too.
			section = registry.ProvimuxLearnedSection(auth.Provider)
			if provider := strings.ToLower(strings.TrimSpace(auth.Provider)); provider == "vertex" || provider == "aistudio" {
				section = provider
			}
		}
		if !want[section] {
			continue
		}
		if section != "google-ultra" && !s.liveFirstRoute(auth) {
			s.refreshModelRegistrationForAuth(auth)
			continue
		}
		// Registration fences cover auth and registry changes. Recheck the
		// snapshot separately, without holding a refresh lock during registration.
		for auth != nil && (section != "google-ultra" || provimuxNativeUltra(auth)) {
			before, _ := s.ProvimuxReadings()
			s.refreshModelRegistrationForAuth(auth)
			after, _ := s.ProvimuxReadings()
			if before == after {
				break
			}
			auth, _ = s.latestAuthForModelRegistration(auth.ID)
		}
	}
}

// provimuxAllSections are the login types affected by a published list change.
func provimuxAllSections() []string {
	return append(append([]string(nil), liveModelListTypes...), "copilot", "antigravity", "vertex", "aistudio", "google-ultra")
}

func provimuxShortVersion(version string) string {
	if len(version) > 8 {
		return version[:8] + "…"
	}
	if version == "" {
		return "?"
	}
	return version
}

// ---- the composition: providers.dev fills gaps only (model-lists.md 13.5)

func provimuxPositiveInt64(value *int64) (int, bool) {
	if value == nil || *value <= 0 || *value > math.MaxInt {
		return 0, false
	}
	return int(*value), true
}

// provimuxGapRow is what providers.dev may fill in a model's empty fields: its reading's name, safe input
// window and safe output limit (0 where it states none), and kinds of input and output (nil where unknown).
type provimuxGapRow struct {
	Name                    string
	Window, Output          int
	InputKinds, OutputKinds []string
}

func provimuxGapRowOf(reading *readings.Reading) provimuxGapRow {
	limits := reading.Limits.Values()
	window, _ := provimuxPositiveInt64(limits.InputWindow)
	output, _ := provimuxPositiveInt64(limits.MaxOutput)
	return provimuxGapRow{strings.TrimSpace(reading.Name), window, output, reading.Modalities.Input, reading.Modalities.Output}
}

// provimuxGapRows are the gap-fill rows of a listing provider's readings by published key, false when the
// catalog holds none for it.
func provimuxGapRows(catalog *readings.Catalog, provider string) (map[string]provimuxGapRow, bool) {
	held, ok := catalog.Readings(provider)
	if !ok {
		return nil, false
	}
	rows := make(map[string]provimuxGapRow, len(held))
	for i := range held {
		key := provimuxPublishedKey(provider, held[i].Model)
		if _, dup := rows[key]; key != "" && !dup {
			rows[key] = provimuxGapRowOf(&held[i])
		}
	}
	return rows, true
}

// outputLimit is the row's output limit, or 0 when it states none or states one that is not below the
// window (window: the model's, else the row's own): such a figure is the window, not a limit.
func (row provimuxGapRow) outputLimit(window int) int {
	if window <= 0 {
		window = row.Window
	}
	if window > 0 && row.Output >= window {
		return 0
	}
	return row.Output
}

// provimuxLiveStates reports whether the vendor's list stated a field of a learned model, as against
// leaving it empty or to the parser's placeholder: a name equal to the id, and "text" alone as the
// output, which every parser but xAI's writes without the vendor saying it.
func provimuxLiveStates(section string, live *ModelInfo, field string) bool {
	if live == nil {
		return false
	}
	switch field {
	case "display_name":
		return live.DisplayName != "" && !strings.EqualFold(strings.TrimSpace(live.DisplayName), strings.TrimSpace(live.ID))
	case "context":
		return provimuxFirstPositive(live.ContextLength, live.InputTokenLimit) > 0
	case "output":
		return provimuxFirstPositive(live.MaxCompletionTokens, live.OutputTokenLimit) > 0
	case "input_modalities":
		return len(live.SupportedInputModalities) > 0
	case "output_modalities":
		if len(live.SupportedOutputModalities) == 0 {
			return false
		}
		return section == "xai" || len(live.SupportedOutputModalities) > 1 || !strings.EqualFold(live.SupportedOutputModalities[0], "text")
	}
	return false
}

// provimuxComposeLearned returns a learned model (one the catalog lacks) with providers.dev's values in
// the fields the vendor's list does not state, and only these: name, the reading's safe input window, its safe
// output limit (refused when not below the window), input and output modalities. The thinking block and web
// search are never providers.dev's: the vendor's list's, or none. Without a matching reading it is the
// vendor's model, unchanged.
func provimuxComposeLearned(section string, live *ModelInfo) *ModelInfo {
	if live == nil {
		return nil
	}
	out := cloneLiveModel(live)
	if live.NativeCapabilities != nil {
		capabilities := *live.NativeCapabilities
		out.NativeCapabilities = &capabilities
	}
	row, ok := provimuxActiveReadings.lookupGapRow(section, live.ID)
	if !ok {
		return out
	}
	if !provimuxLiveStates(section, live, "display_name") && row.Name != "" {
		out.DisplayName = row.Name
	}
	if window := row.Window; !provimuxLiveStates(section, live, "context") && window > 0 {
		out.ContextLength = window
		if out.Type == "gemini" {
			out.InputTokenLimit = window
		}
	}
	if output := row.outputLimit(provimuxFirstPositive(out.ContextLength, out.InputTokenLimit)); !provimuxLiveStates(section, live, "output") && output > 0 {
		out.MaxCompletionTokens = output
		if out.Type == "gemini" || out.OutputTokenLimit > 0 || section == "copilot" {
			out.OutputTokenLimit = output
		}
	}
	if !provimuxLiveStates(section, live, "input_modalities") && len(row.InputKinds) > 0 {
		out.SupportedInputModalities = append([]string(nil), row.InputKinds...)
	}
	if !provimuxLiveStates(section, live, "output_modalities") && len(row.OutputKinds) > 0 {
		out.SupportedOutputModalities = append([]string(nil), row.OutputKinds...)
	}
	// The thinking block and web search are never providers.dev's: a learned model's thinking is the
	// vendor's list's, or none (a level list on a budget model, or Devin level suffixes as ids, would change
	// what is sent).
	return out
}

// provimuxLearnedFieldSources names, for a learned model, the source of each field of the status
// endpoint: "live" where the vendor's list stated it, "published" where providers.dev filled it, "live"
// for the parser's placeholder that stayed, nothing where no source states it.
func provimuxLearnedFieldSources(out map[string]string, section string, live *ModelInfo) {
	if live == nil {
		return
	}
	composed := provimuxComposeLearned(section, live)
	for _, field := range provimuxModelListFields {
		switch {
		case field != "reasoning_levels" && provimuxLiveStates(section, live, field):
			out[field] = "live"
		case field == "reasoning_levels" && live.Thinking != nil && len(live.Thinking.Levels) > 0:
			out[field] = "live"
		case provimuxFieldDiffers(field, live, composed):
			out[field] = "published"
		case provimuxModelHas(live, field):
			out[field] = "live"
		}
	}
}

func provimuxModelHas(model *ModelInfo, field string) bool {
	if model == nil {
		return false
	}
	switch field {
	case "display_name":
		return model.DisplayName != ""
	case "context":
		return provimuxFirstPositive(model.ContextLength, model.InputTokenLimit) > 0
	case "output":
		return provimuxFirstPositive(model.MaxCompletionTokens, model.OutputTokenLimit) > 0
	case "input_modalities":
		return len(model.SupportedInputModalities) > 0
	case "output_modalities":
		return len(model.SupportedOutputModalities) > 0
	case "reasoning_levels":
		return model.Thinking != nil && len(model.Thinking.Levels) > 0
	}
	return false
}

func provimuxFieldDiffers(field string, a, b *ModelInfo) bool {
	switch field {
	case "display_name":
		return a.DisplayName != b.DisplayName
	case "context":
		return provimuxFirstPositive(a.ContextLength, a.InputTokenLimit) != provimuxFirstPositive(b.ContextLength, b.InputTokenLimit)
	case "output":
		return provimuxFirstPositive(a.MaxCompletionTokens, a.OutputTokenLimit) != provimuxFirstPositive(b.MaxCompletionTokens, b.OutputTokenLimit)
	case "input_modalities":
		return strings.Join(a.SupportedInputModalities, ",") != strings.Join(b.SupportedInputModalities, ",")
	case "output_modalities":
		return strings.Join(a.SupportedOutputModalities, ",") != strings.Join(b.SupportedOutputModalities, ",")
	case "reasoning_levels":
		var left, right []string
		if a.Thinking != nil {
			left = a.Thinking.Levels
		}
		if b.Thinking != nil {
			right = b.Thinking.Levels
		}
		return strings.Join(left, ",") != strings.Join(right, ",")
	}
	return false
}

// provimuxCatalogOverlayOf is the registry's catalog overlay for a model the catalog has: providers.dev
// fills only the fields the catalog leaves empty (name, window, output limit, input and output
// modalities), never one it states. The thinking block and web search stay the catalog's, whole: a
// catalog model without a thinking block is one whose thinking the router does not handle. The vendor's
// list, where a login has one, still fills an empty field first and wins there (fillLiveModelOver), so
// the order per field is the vendor's list, the catalog, providers.dev. nil when nothing is filled.
func provimuxCatalogOverlayOf(section string, raw *ModelInfo) *ModelInfo {
	if raw == nil {
		return nil
	}
	row, ok := provimuxActiveReadings.lookupGapRow(section, raw.ID)
	if !ok {
		return nil
	}
	out := cloneLiveModel(raw)
	if raw.NativeCapabilities != nil {
		capabilities := *raw.NativeCapabilities
		out.NativeCapabilities = &capabilities
	}
	changed := false
	if raw.DisplayName == "" && row.Name != "" {
		out.DisplayName, changed = row.Name, true
	}
	if window := row.Window; raw.ContextLength == 0 && raw.InputTokenLimit == 0 && window > 0 {
		out.ContextLength, changed = window, true
		if out.Type == "gemini" {
			out.InputTokenLimit = window
		}
	}
	if raw.MaxCompletionTokens == 0 && raw.OutputTokenLimit == 0 {
		if output := row.outputLimit(provimuxFirstPositive(out.ContextLength, out.InputTokenLimit)); output > 0 {
			out.MaxCompletionTokens, changed = output, true
			if out.Type == "gemini" {
				out.OutputTokenLimit = output
			}
		}
	}
	if len(raw.SupportedInputModalities) == 0 && len(row.InputKinds) > 0 {
		out.SupportedInputModalities, changed = append([]string(nil), row.InputKinds...), true
	}
	if len(raw.SupportedOutputModalities) == 0 && len(row.OutputKinds) > 0 {
		out.SupportedOutputModalities, changed = append([]string(nil), row.OutputKinds...), true
	}
	if !changed {
		return nil
	}
	return out
}

// provimuxSetPublishedOn sets the option for this process and, when it changed, drops the registry's
// overlaid catalog.
func provimuxSetPublishedOn(on bool) bool {
	return provimuxActiveReadings.setOn(on)
}

// provimuxPrepareModelLists runs before a login's models are read from the catalog: it opens the disk
// cache for live lists and reads providers.dev's validated readings snapshot from disk, so the first
// registration of a start already sees the held snapshot.
func (s *Service) provimuxPrepareModelLists(cfg *config.Config) {
	s.openLiveModelListCache()
	s.prepareProvimuxReadings(cfg)
}

func init() { registry.SetProvimuxCatalogOverlay(provimuxCatalogOverlayOf) }
