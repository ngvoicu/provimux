package cliproxy

import (
	"slices"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/copilot"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: the state behind GET /v8/management/provimux/model-lists (model-lists.md 5.5). It reads
// the live-list store, the Copilot and Antigravity records and the registry, and copies values
// only. Field sources are "built-in" (the catalog gave the value), "live" (the vendor's list did: a
// learned model, or a field the catalog leaves empty) or "published" (providers.dev did, for a field of a
// learned model the vendor's list does not state or a published Ultra entry).

// provimuxModelListLoginTypes are the providers whose credentials get a row: the nine with a live
// list, Ultra with published discovery, and Vertex and AI Studio with the catalog.
var provimuxModelListLoginTypes = []string{"antigravity", "aistudio", "claude", "codex", "copilot", "devin", "gemini", "google-ultra", "kimi", "meta", "vertex", "xai"}

var provimuxModelListFields = []string{"display_name", "context", "output", "input_modalities", "output_modalities", "reasoning_levels"}

func (provimuxLiveListSource) LoginTypes() []string {
	return append([]string(nil), provimuxModelListLoginTypes...)
}

// provimuxModelListType is the row's login type, or "" for a credential without a row: API keys,
// except Gemini keys on Google's own host, keep the catalog and are not listed.
func provimuxModelListType(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if provider := liveModelListType(auth); provider != "" && (liveModelListAsked[provider] || auth.AuthKind() != coreauth.AuthKindAPIKey) {
		return provider
	}
	if auth.AuthKind() == coreauth.AuthKindAPIKey {
		return ""
	}
	provider := strings.ToLower(strings.TrimSpace(auth.Provider))
	if slices.Contains(provimuxModelListLoginTypes, provider) && provider != "gemini" {
		return provider
	}
	return ""
}

func provimuxCatalogOf(section string) []*ModelInfo {
	if section == "vertex" || section == "aistudio" {
		return registry.GetStaticModelDefinitionsByChannel(section)
	}
	return registry.ProvimuxCatalogModels(section)
}

func (source provimuxLiveListSource) ModelListLogin(auth *coreauth.Auth, liveListsOn, withModels, withLive bool) (management.ProvimuxModelListLogin, bool) {
	section := provimuxModelListType(auth)
	if section == "" {
		return management.ProvimuxModelListLogin{}, false
	}
	native := section == "gemini" || section == "claude" && auth.AuthKind() == coreauth.AuthKindOAuth
	var catalog []*ModelInfo
	var published bool
	if section == "google-ultra" {
		catalog, published = provimuxUltraSelection(auth, provimuxActiveReadings.heldCatalog())
	} else if !native {
		catalog = provimuxCatalogOf(section)
	}
	state := management.ProvimuxModelListLogin{Source: "none"}
	if len(catalog) > 0 {
		state.Source = "built-in"
	}
	var (
		live      map[string]*ModelInfo // the vendor's descriptions, by lower-case id
		liveIDs   map[string]struct{}   // the ids the vendor listed
		decides   bool                  // the live list decides the login's models now
		allLive   bool                  // every registered model comes from the account (Copilot)
		vendorOut []management.ProvimuxVendorModel
	)
	switch section {
	case "copilot":
		state.Supported = true
		catalogNow := auth.ActiveCopilotCatalog(time.Now())
		switch {
		case catalogNow == nil:
			state.Source = "none"
		case catalogNow == copilot.PresetCatalog:
			state.Source = "built-in"
		case catalogNow == copilot.UnavailableCatalog:
			state.Source = "none"
		default:
			state.Source, state.Held, decides, allLive = "live", true, true, true
		}
		if entry, ok := provimuxCopilotListOf(auth.ID); ok {
			state.FetchedAt, state.Listed = entry.fetchedAt, entry.listed
			live = map[string]*ModelInfo{}
			liveIDs = map[string]struct{}{}
			for _, model := range entry.models {
				live[strings.ToLower(model.ID)] = model
				liveIDs[strings.ToLower(model.ID)] = struct{}{}
				vendorOut = append(vendorOut, provimuxVendorModelOf(model.ID, model))
			}
		}
	case "antigravity":
		state.Supported = true
		state.Source = "none" // upstream registers no Antigravity model before the account answers
		if entry, ok := provimuxAntigravityListOf(auth.ID); ok {
			state.Source, state.Held, decides = "live", true, true
			state.FetchedAt, state.Listed = entry.fetchedAt, entry.listed
			live = map[string]*ModelInfo{}
			liveIDs = map[string]struct{}{}
			for _, id := range entry.ids {
				model := &ModelInfo{ID: id}
				if description, okDescription := sdkauth.ProvimuxAntigravityModelDescription(id); okDescription {
					model.DisplayName, model.ContextLength, model.MaxCompletionTokens = description.DisplayName, description.MaxTokens, description.MaxOutputTokens
				}
				live[id], liveIDs[id] = model, struct{}{}
				vendorOut = append(vendorOut, provimuxVendorModelOf(id, model))
			}
		}
	case "google-ultra":
		if published && len(catalog) > 0 {
			state.Source = "published"
		}
	case "vertex", "aistudio":
	default:
		if liveModelListProvider(auth) == "" || keyFixedAttr(auth) {
			// A type whose fetcher is switched off (Kimi, xAI), or a Gemini key with fixed-models: true:
			// never asked, the catalog, as before.
			break
		}
		state.Supported = true
		held := source.state(auth)
		state.Fetching = held.fetching
		state.Failure = held.failure
		identity := liveModelListIdentity(auth)
		liveModelLists.mu.Lock()
		list, ok := liveModelLists.lists[auth.ID]
		liveModelLists.mu.Unlock()
		if ok && list.identity == identity && (!native || list.provider == section && len(list.ids) > 0) {
			state.FetchedAt, state.Listed, state.FromCache = list.fetchedAt, len(list.ids), list.fromCache
			state.Held = liveModelListHeld(list, liveModelListNow())
			state.Expired = !state.Held
			live = map[string]*ModelInfo{}
			liveIDs = list.ids
			if native {
				list, _ = list.nativeDescriptions(section)
			}
			for _, model := range list.extra {
				if model != nil {
					// Claude's parser supplies text output for the wire, even
					// on an ID-only row. It is not a vendor-stated field.
					if section == "claude" && !provimuxLiveStates(section, model, "output_modalities") {
						vendor := *model
						vendor.SupportedOutputModalities = nil
						model = &vendor
					}
					live[strings.ToLower(model.ID)] = model
				}
			}
			for id := range list.ids {
				vendor := provimuxVendorModelOf(id, live[id])
				vendor.ID = provimuxPublicModelID(section, vendor.ID)
				vendorOut = append(vendorOut, vendor)
			}
		}
		if state.Held && liveListsOn {
			state.Source, decides = "live", true
		}
	}
	if native && !decides {
		catalog = provimuxCatalogOf(section)
		if len(catalog) > 0 {
			state.Source = "built-in"
		}
	}
	catalogByID := make(map[string]*ModelInfo, len(catalog))
	for _, model := range catalog {
		if model != nil {
			catalogByID[strings.ToLower(model.ID)] = model
		}
	}
	if withLive && live != nil {
		state.Live = vendorOut
		if state.Live == nil {
			state.Live = []management.ProvimuxVendorModel{}
		}
	}
	builtins := liveModelListBuiltins(section)
	for _, model := range registry.GetGlobalRegistry().GetModelsForClient(auth.ID) {
		if model == nil {
			continue
		}
		// A configured alias is classified first: it is never one of the vendor's or the catalog's ids,
		// whatever its name ("other" in the contract). On 8.1.1 a Devin alias's bare name can equal a
		// native id without its devin/ namespace.
		key := ""
		if strings.TrimSpace(model.OAuthAlias) == "" {
			id := model.ID
			if (section == "google-ultra" || native) && model.MetadataModelID != "" {
				id = model.MetadataModelID
			}
			key = provimuxListKeyOfRegistered(section, id)
		}
		_, listed := liveIDs[key]
		if native && decides && listed {
			id := key
			if vendor := live[key]; vendor != nil {
				id = vendor.ID
			}
			if static, _ := liveWireModel(section, id); static != nil {
				catalogByID[key] = static
			}
		}
		_, known := catalogByID[key]
		learned := decides && listed && !known
		if learned {
			state.Learned++
		}
		if !withModels {
			continue
		}
		row := management.ProvimuxModelListModel{ID: model.ID, Name: model.DisplayName, Learned: learned,
			Context: provimuxFirstPositive(model.ContextLength, model.InputTokenLimit),
			Output:  provimuxFirstPositive(model.MaxCompletionTokens, model.OutputTokenLimit),
			Inputs:  model.SupportedInputModalities, Outputs: model.SupportedOutputModalities, Sources: map[string]string{}}
		if model.Thinking != nil {
			row.Levels = model.Thinking.Levels
		}
		_, builtin := builtins[key]
		switch {
		case published && known:
			row.Source = "provimux"
			for _, field := range provimuxModelListFields {
				if provimuxModelHas(model, field) && !provimuxFieldDiffers(field, model, catalogByID[key]) {
					row.Sources[field] = "published"
				}
			}
		case builtin:
			row.Source = "provimux"
		case decides && (listed || allLive):
			row.Source = "live"
		case known && !decides:
			row.Source = "built-in"
		default:
			row.Source = "other"
		}
		if row.Source == "live" || row.Source == "built-in" {
			vendor := live[key]
			if !decides {
				vendor = nil
			}
			if learned && !allLive {
				// A model the catalog lacks: the vendor's list, then providers.dev (step P3).
				provimuxLearnedFieldSources(row.Sources, section, vendor)
			} else {
				// The catalog as it states the model, and as providers.dev filled its gaps.
				catalog, filled := catalogByID[key], catalogByID[key]
				if catalog != nil {
					if raw := registry.ProvimuxRawCatalogModel(section, catalog.ID); raw != nil {
						catalog = raw
					}
				}
				provimuxFieldSources(row.Sources, vendor, catalog, allLive, filled)
			}
		}
		if native && model.MaxContextLength > 0 {
			// A configured cap is neither a vendor nor a published limit.
			delete(row.Sources, "context")
		}
		state.Models = append(state.Models, row)
	}
	if withModels && state.Models == nil {
		state.Models = []management.ProvimuxModelListModel{}
	}
	return state, true
}

func provimuxFirstPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

// provimuxFieldSources names, per field, where the registered value came from, by the rule of
// fillLiveModelOver: for a model the catalog has, the catalog's value ("built-in"), and the vendor's
// ("live") only where the catalog leaves the field empty, never for the reasoning levels (the
// catalog's thinking block is kept whole); for a learned model, the vendor's. With allLive every
// stated value is the account's (Copilot resolves each model from the account's answer).
func provimuxFieldSources(out map[string]string, vendor, catalog *ModelInfo, allLive bool, filled *ModelInfo) {
	for _, field := range provimuxModelListFields {
		switch {
		case allLive:
			if provimuxModelHas(vendor, field) || provimuxModelHas(catalog, field) {
				out[field] = "live"
			}
		case provimuxModelHas(catalog, field):
			out[field] = "built-in"
		case catalog != nil && field != "reasoning_levels" && provimuxModelHas(vendor, field):
			out[field] = "live" // the vendor fills what the catalog leaves empty, before providers.dev
		case catalog != nil && field != "reasoning_levels" && provimuxModelHas(filled, field):
			out[field] = "published" // providers.dev fills a gap both leave
		case catalog != nil && field == "reasoning_levels":
			// the catalog's thinking block is kept whole: no levels from the vendor
		case provimuxModelHas(vendor, field):
			out[field] = "live"
		}
	}
}

func provimuxVendorModelOf(id string, model *ModelInfo) management.ProvimuxVendorModel {
	out := management.ProvimuxVendorModel{ID: id}
	if model == nil {
		return out
	}
	out.ID = model.ID
	out.Name = model.DisplayName
	out.Context = provimuxFirstPositive(model.ContextLength, model.InputTokenLimit)
	out.Output = provimuxFirstPositive(model.MaxCompletionTokens, model.OutputTokenLimit)
	out.Inputs = model.SupportedInputModalities
	out.Outputs = model.SupportedOutputModalities
	if model.Thinking != nil {
		out.Levels = model.Thinking.Levels
	}
	return out
}

func init() { management.SetProvimuxModelListSource(provimuxLiveListSource{}) }
