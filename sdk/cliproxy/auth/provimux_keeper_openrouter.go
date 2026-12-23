package auth

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

// KeeperOpenRouterAPIKey is shared by the model list and the compat wire.
func KeeperOpenRouterAPIKey(a *Auth) bool {
	return keeperCompatAPIKey(a) && keeperpin.OpenRouterBase(a.Attributes["base_url"])
}

// KeeperCompatDirect reports whether a's sends under setting reach, without a
// proxy, the one compat upstream its keeper wire is proved for.
func KeeperCompatDirect(a *Auth, setting proxyutil.Setting) bool {
	switch {
	case KeeperMoonshotAPIKey(a):
		return keeperpin.MoonshotDirect(setting)
	case KeeperOpenRouterAPIKey(a):
		return keeperpin.OpenRouterDirect(setting)
	}
	return false
}
