package auth

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
)

// KeeperMoonshotAPIKey is shared by the model list and the compat wire.
func KeeperMoonshotAPIKey(a *Auth) bool {
	return keeperCompatAPIKey(a) && keeperpin.MoonshotBase(a.Attributes["base_url"])
}

// keeperCompatAPIKey accepts a configured compat API key whose base URL alone
// says where its sends go. Neither the config name nor a custom header can
// vouch for a destination.
func keeperCompatAPIKey(a *Auth) bool {
	if a == nil || !isConfiguredOpenAICompatAuth(a) || a.AuthKind() != AuthKindAPIKey ||
		strings.TrimSpace(a.Attributes[AttributeAPIKey]) == "" {
		return false
	}
	// AuthKind falls back to the key for unknown declarations. Only a
	// missing or empty declaration may rely on that legacy behavior here.
	for _, declared := range []any{a.Attributes[AttributeAuthKind], a.Metadata[AttributeAuthKind]} {
		if declared == nil {
			continue
		}
		kind, ok := declared.(string)
		if !ok || (strings.TrimSpace(kind) != "" && normalizeAuthKind(kind) != AuthKindAPIKey) {
			return false
		}
	}
	for key := range a.Attributes {
		if strings.HasPrefix(strings.ToLower(key), "header:") {
			return false
		}
	}
	return true
}
