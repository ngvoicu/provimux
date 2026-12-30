package cliproxy

import (
	"slices"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// liveFirstRoute mirrors the registration branches eligible for live discovery.
func (s *Service) liveFirstRoute(auth *coreauth.Auth) bool {
	return liveModelListProvider(auth) != "" && auth.UsesNativeLiveModels(s.currentConfig())
}

// Native Gemini keys without configured rows and Claude logins describe each
// available model. Only these two paths can skip the catalog seed.
func (s *Service) liveFirstModels(cfg *config.Config, auth *coreauth.Auth, fallback func() []*ModelInfo) []*ModelInfo {
	s.openLiveModelListCache()
	provider, list, ok := heldLiveModelList(cfg, auth)
	if !ok || list.provider != provider || len(list.ids) == 0 {
		return fallback()
	}
	list, complete := list.nativeDescriptions(provider)
	if !complete {
		return filterByLiveModelList(provider, fallback(), list)
	}

	// Preserve catalog order for known wire definitions, followed by new
	// models in the order the vendor returned. Membership comes only from list.
	known := make([]*ModelInfo, 0, len(list.ids))
	positions := make(map[string]int, len(list.ids))
	var learned []*ModelInfo
	for _, live := range list.extra {
		static, position := liveWireModel(provider, live.ID)
		if static == nil {
			learned = append(learned, provimuxComposeLearned(provider, live))
			continue
		}
		positions[live.ID] = position
		known = append(known, fillLiveModelOver(registry.ProvimuxRawOfOverlaid(provider, static), static, live))
	}
	slices.SortFunc(known, func(a, b *ModelInfo) int { return positions[a.ID] - positions[b.ID] })
	return append(known, learned...)
}

// Only a model in the channel itself can supply native defaults. The channel
// lookup alone can also resolve a Claude family or a sibling's learned model.
func liveWireModel(provider, id string) (*ModelInfo, int) {
	position := registry.ProvimuxCatalogPosition(provider, id)
	if position < 0 {
		return nil, -1
	}
	model := registry.LookupStaticModelInfoByChannel(id, provider)
	if model == nil || model.ID != id {
		return nil, -1
	}
	return model, position
}

// A legacy cache may have only IDs or omit the type on Claude descriptions.
// Keep its original catalog filter. Never take a foreign description or a
// Gemini method other than generateContent as evidence for a new route.
func (list liveModelList) nativeDescriptions(provider string) (liveModelList, bool) {
	complete := len(list.extra) == len(list.ids)
	seen := make(map[string]bool, len(list.ids))
	for _, model := range list.extra {
		if model == nil || model.ID == "" ||
			(model.Type != provider && !(provider == "claude" && model.Type == "")) ||
			(provider == "gemini" && !slices.Contains(model.SupportedGenerationMethods, "generateContent")) {
			list.extra = nil
			return list, false
		}
		key := strings.ToLower(model.ID)
		if _, listed := list.ids[key]; !listed || seen[key] || model.Type == "" {
			complete = false
		}
		// Claude's parser supplies text output even for an ID-only item.
		// One sparse item makes the whole list use the filtered catalog.
		if provider == "claude" && strings.TrimSpace(model.DisplayName) == "" &&
			model.ContextLength <= 0 && model.MaxCompletionTokens <= 0 &&
			model.Thinking == nil && len(model.SupportedInputModalities) == 0 {
			complete = false
		}
		seen[key] = true
	}
	return list, complete
}
