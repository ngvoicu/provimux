package openai

import (
	codexmodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/models"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: GET /v1/models?include=entries, contract 2 (.github/provimux/design/prices-and-cache/openapi.yaml;
// prices-and-cache.md 5.2). Each model gains `accounts`: the rows of include=accounts, and on each row that carries an
// account marker that marker, `answered` (the entries the caller's answers from it named), `expected` (the entry the
// gateway expects for the model on that account, where its routing leaves no doubt; null otherwise) and `adds` (what
// the gateway adds to a request for the model on that account that selects a value providers.dev publishes, by the
// control it selects; null where a payload rule that can reach the request's cache fields can apply to it). The answer gains `"contract": 2`. It passes no price, lifetime or limit: a tool reads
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

// provimuxEntriesAccounts is the accounts the list writes for include=entries: the rows of include=accounts, each
// with a marker gaining it, its answered for the caller of c, expected and adds.
func (h *OpenAIAPIHandler) provimuxEntriesAccounts(c *gin.Context) map[string][]modelAccount {
	accounts := h.modelAccounts()
	var manager *coreauth.Manager
	if h != nil && h.BaseAPIHandler != nil {
		manager = h.AuthManager
	}
	client := provimuxCallerRef(c)
	for model, rows := range accounts {
		for i := range rows {
			auth := rows[i].auth
			if auth == nil {
				continue
			}
			marker := auth.ProvimuxAccountMarker() // answered-by.md 2
			if marker == "" {
				continue // no marker: the gateway names nothing (models.answered-by off)
			}
			rows[i].Account = marker
			rows[i].Answered = provimuxAnsweredDays(client, auth.ID, marker, model)
			rows[i].Expected = &modellists.ExpectedEntry{Ref: manager.ProvimuxExpectedEntry(auth, model)}
			adds := manager.ProvimuxAdds(auth, model) // nil: unknown, written as null
			rows[i].Adds = &adds
		}
	}
	return accounts
}

// provimuxCodexLimits writes, on each model of a Codex client catalog, the window, output limit, reasoning levels and
// kinds of input of the entries its routes name (codexmodels.ProvimuxApplyPublished), never the template's or the
// registry's.
func provimuxCodexLimits(response map[string]any, values func(string) modellists.ModelValues, clientVersion string) {
	models, _ := response["models"].([]map[string]any)
	for _, entry := range models {
		slug, _ := entry["slug"].(string)
		v := values(slug)
		codexmodels.ProvimuxApplyPublished(entry, codexmodels.ProvimuxPublishedLimits{Window: v.Window, MaxOutput: v.MaxOutput,
			Levels: v.Levels, LevelsKnown: v.LevelsKnown, InputKinds: v.InputKinds, InputKindsKnown: v.InputKindsKnown}, clientVersion)
	}
}
