package openai

import (
	"sort"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// modelAccount describes one eligible credential row in the negotiated
// protocol-3 GET /v1/models list. Every required field is emitted even when null.
type modelAccount struct {
	Provider string                    `json:"provider"`
	Kind     string                    `json:"kind"`
	Priority int                       `json:"priority"`
	Host     *string                   `json:"host"`
	Forecast *readings.AccountForecast `json:"forecast"`
	// KeeperPin lists the keeper protocols this account can be pinned on; []
	// for an account no keeper can pin.
	KeeperPin []string `json:"keeper_pin"`
	auth      *coreauth.Auth
}

func provimuxAccountKind(auth *coreauth.Auth) string {
	switch auth.AuthKind() {
	case "oauth":
		return "oauth"
	case "apikey":
		return "apikey"
	default:
		return "unknown"
	}
}

func provimuxAccountHost(auth *coreauth.Auth) *string {
	host := auth.BaseURLHost()
	if host == "" {
		return nil
	}
	return &host
}

func provimuxKeeperPins(manager *coreauth.Manager, auth *coreauth.Auth) []string {
	pins := []string{}
	for _, protocol := range keeperpin.Protocols() {
		if manager.AuthSupportsKeeperPin(auth, protocol) {
			pins = append(pins, protocol)
		}
	}
	return pins
}

// modelAccounts lists, per model ID, all eligible enabled credentials in
// routing priority order with deterministic stable tie order.
func (h *OpenAIAPIHandler) modelAccounts() map[string][]modelAccount {
	if h == nil || h.BaseAPIHandler == nil || h.AuthManager == nil {
		return nil
	}
	modelRegistry := registry.GetGlobalRegistry()
	accounts := make(map[string][]modelAccount)
	for _, auth := range h.AuthManager.List() {
		if auth == nil || auth.Disabled {
			continue
		}
		account := modelAccount{
			Provider:  auth.Provider,
			Kind:      provimuxAccountKind(auth),
			Priority:  auth.Priority(),
			Host:      provimuxAccountHost(auth),
			KeeperPin: provimuxKeeperPins(h.AuthManager, auth),
			auth:      auth,
		}
		for _, model := range modelRegistry.GetModelsForClient(auth.ID) {
			if model == nil || model.ID == "" {
				continue
			}
			accounts[model.ID] = append(accounts[model.ID], account)
		}
	}
	for _, list := range accounts {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Priority != list[j].Priority {
				return list[i].Priority > list[j].Priority
			}
			if list[i].Provider != list[j].Provider {
				return list[i].Provider < list[j].Provider
			}
			if list[i].Kind != list[j].Kind {
				return list[i].Kind < list[j].Kind
			}
			hi, hj := "", ""
			if list[i].Host != nil {
				hi = *list[i].Host
			}
			if list[j].Host != nil {
				hj = *list[j].Host
			}
			if hi != hj {
				return hi < hj
			}
			return list[i].auth.ID < list[j].auth.ID
		})
	}
	return accounts
}
