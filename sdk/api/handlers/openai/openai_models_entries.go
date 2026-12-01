package openai

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: GET /v1/models?include=entries, contract 2 (.github/provimux/design/prices-and-cache/openapi.yaml;
// prices-and-cache.md 5.2). Each model gains `accounts` as with include=accounts, and each row that carries an account
// marker gains `expected` (the entry the gateway expects for the model on that account, where its routing leaves no
// doubt; null otherwise) and `adds` (what the gateway adds to a request that selects a value providers.dev publishes,
// by the control it selects). The answer gains `"contract": 2`. It passes no price, lifetime or limit: a tool reads
// those from providers.dev by the entries the rows name. Without the value the list is what it was, byte for byte.

// includeEntriesParam is the /v1/models query value of contract 2.
const includeEntriesParam = "entries"

// wantsEntries reports whether the request asked for contract 2 (`?include=entries`), as wantsAccounts reads include.
func wantsEntries(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	for _, value := range c.QueryArray("include") {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), includeEntriesParam) {
				return true
			}
		}
	}
	return false
}

// provimuxEntriesAccounts is the accounts the list writes for include=entries: those already made for
// include=accounts or include=figures, else the same rows filled for the caller; then each row with a marker gains
// expected and adds.
func (h *OpenAIAPIHandler) provimuxEntriesAccounts(c *gin.Context, entries bool, accounts map[string][]modelAccount) map[string][]modelAccount {
	if !entries {
		return accounts
	}
	if accounts == nil {
		accounts = h.modelAccounts()
		provimuxFillAnswered(c, accounts)
	}
	var manager *coreauth.Manager
	if h != nil && h.BaseAPIHandler != nil {
		manager = h.AuthManager
	}
	for model, rows := range accounts {
		for i := range rows {
			if rows[i].Account == "" || rows[i].auth == nil {
				continue // no marker: the gateway names nothing (models.answered-by off)
			}
			rows[i].Expected = &modellists.ExpectedEntry{Ref: manager.ProvimuxExpectedEntry(rows[i].auth, model)}
			adds := coreauth.ProvimuxAdds(rows[i].auth)
			rows[i].Adds = &adds
		}
	}
	return accounts
}

// provimuxCodexLimits writes, on each model of a Codex client catalog, the window and the output limit of the entries
// its routes name: context_window and max_context_window null where unknown (Codex then uses its own default), and
// max_tokens left out where unknown. The template's and the registry's numbers are not told as the model's. The
// reasoning levels and kinds of input stay the catalog's: they decide what Codex sends, which the gateway shapes.
func provimuxCodexLimits(response map[string]any, values func(string) modellists.ModelValues) {
	models, _ := response["models"].([]map[string]any)
	for _, entry := range models {
		slug, _ := entry["slug"].(string)
		v := values(slug)
		if v.Window != nil {
			entry["context_window"], entry["max_context_window"] = *v.Window, *v.Window
		} else {
			entry["context_window"], entry["max_context_window"] = nil, nil
		}
		if v.MaxOutput != nil {
			entry["max_tokens"] = *v.MaxOutput
		} else {
			delete(entry, "max_tokens")
		}
	}
}
