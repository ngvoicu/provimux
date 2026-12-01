package api

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Provimux: what the operator set themselves is told as they set it (prices-and-cache.md 5, model-lists.md 13.7). In
// Home mode a model list tells no value of Home's or a template's; the one value it tells is a max-context-length the
// operator set explicitly in this gateway's oauth-settings, never a default, Home's own value or a catalog's.

// provimuxHomeOperatorWindow is the max-context-length the operator set for the model on one Home route's channel, 0
// for none.
func provimuxHomeOperatorWindow(modelID, metadataModelID, modelName, provider string, cfg *config.Config) int {
	if cfg == nil || len(cfg.OAuthSettings) == 0 {
		return 0
	}
	channel := normalizeHomeProviderChannel(provider)
	settings, ok := cfg.OAuthSettings[channel]
	if channel == "" || !ok {
		return 0
	}
	if setting := config.ResolveOAuthModelSetting(settings, modelID, metadataModelID, modelName); setting != nil && setting.MaxContextLength > 0 {
		return setting.MaxContextLength
	}
	return 0
}

// provimuxHomeModelOperatorWindow is the model's window as the operator set it: the smallest of its routes' (or, with
// no route, its providers'), 0 unless the operator set one for every route, as a route without one may hold less.
func provimuxHomeModelOperatorWindow(entry homeModelEntry, cfg *config.Config) int {
	smallest := 0
	take := func(window int) bool {
		if window <= 0 {
			return false
		}
		if smallest == 0 || window < smallest {
			smallest = window
		}
		return true
	}
	if len(entry.routes) > 0 {
		for _, route := range entry.routes {
			if !take(provimuxHomeOperatorWindow(entry.id, route.metadataModelID, route.modelName, route.provider, cfg)) {
				return 0
			}
		}
		return smallest
	}
	if len(entry.providers) == 0 {
		return 0
	}
	for _, provider := range entry.providers {
		if !take(provimuxHomeOperatorWindow(entry.id, entry.metadataModelID, entry.modelName, provider, cfg)) {
			return 0
		}
	}
	return smallest
}
