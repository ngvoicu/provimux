package openai

import (
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// includeAccountsParam is the /v1/models query value that adds, per model, the kinds of credential serving it.
const includeAccountsParam = "accounts"

// modelAccount describes one credential that serves a model, without anything that identifies it.
type modelAccount struct {
	Provider string `json:"provider"`
	// Kind is "oauth" for a subscription login and "apikey" for an API key.
	Kind     string `json:"kind"`
	Priority int    `json:"priority"`
	// Account is the account's marker (Provimux, answered-by.md 2): X-Provimux-Account on every answer it gives. Left
	// out with models.answered-by off.
	Account string `json:"account,omitempty"`
	// Answered is what this credential's answers for this model to the caller's key said of themselves (answered-by.md
	// 4.4 as amended on 2026-11-27), by day; present wherever Account is.
	Answered   *[]modelAnswered `json:"answered,omitempty"`
	credential string           // the credential's id, never sent
	// answered1 and answered2 are the row's `answered` as contract 1 (include=accounts, include=figures; as pmx.3
	// named answers) and contract 2 (include=entries) give it; never sent. They differ only for a Devin request id
	// whose catalog model and listing row differ. Contract 1's figures are selected from answered1.
	answered1, answered2 *[]modelAnswered
	// Host is the host of an API key's base URL, when it has one: an OpenAI-compatible entry's name is the operator's
	// choice, so the host is what tells the upstream service. Only the host: no credentials, port, path or query.
	Host string `json:"host,omitempty"`
	// Expected and Adds are contract 2's (include=entries; prices-and-cache.md 5.2): the entry the gateway expects
	// for this model on this account where its routing leaves no doubt (null otherwise), and what it adds to a request
	// that selects a published value. Present wherever Account is, with include=entries only.
	Expected *modellists.ExpectedEntry `json:"expected,omitempty"`
	Adds     *map[string]string        `json:"adds,omitempty"`
	auth     *coreauth.Auth            // the credential, never sent
}

// wantsAccounts reports whether the request asked for the accounts of each model (`?include=accounts`).
func wantsAccounts(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	for _, value := range c.QueryArray("include") {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), includeAccountsParam) {
				return true
			}
		}
	}
	return false
}

// modelAccounts lists, per model ID, the enabled credentials that serve it, in the order CPA tries them: highest
// priority first. A client uses it to tell whether a model is reached through a subscription login or an API key,
// which can differ in limits, prompt-cache lifetime and price. Only provider, kind, priority and, for an API key with a
// base URL, its host are given.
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
		account := modelAccount{Provider: auth.Provider, Kind: auth.AuthKind(), Priority: auth.Priority(), Host: auth.BaseURLHost()}
		account.Account = auth.ProvimuxAccountMarker() // Provimux: answered-by.md 2
		account.credential = auth.ID                   // Provimux: whose `answered` the row gives (answered-by.md 4.4)
		account.auth = auth                            // Provimux: contract 2's expected entry and adds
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
			return list[i].Kind < list[j].Kind
		})
	}
	return accounts
}
