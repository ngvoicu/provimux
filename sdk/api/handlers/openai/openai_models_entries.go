package openai

import (
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// ProvimuxModelsV3 serves the negotiated protocol-3 GET /v1/models response
// carrying gateway_protocol: 3, the keeper_pin protocols this gateway pins and
// per-model accounts[] with closed AccountForecast DTOs.
func (h *OpenAIAPIHandler) ProvimuxModelsV3(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")

	allModels := h.Models()
	accounts := h.provimuxForecastAccounts(c)

	data := make([]map[string]any, len(allModels))
	for i, model := range allModels {
		entry := map[string]any{
			"id":     model["id"],
			"object": model["object"],
		}
		if created, exists := model["created"]; exists {
			entry["created"] = created
		}
		if ownedBy, exists := model["owned_by"]; exists {
			entry["owned_by"] = ownedBy
		}
		id, _ := model["id"].(string)
		rows := accounts[id]
		if rows == nil {
			rows = []modelAccount{}
		}
		entry["accounts"] = rows
		data[i] = entry
	}

	h.WriteModelListResponse(c, h.HandlerType(), gin.H{
		"object":           "list",
		"gateway_protocol": handlers.ProvimuxGatewayProtocol,
		"keeper_pin":       keeperpin.Protocols(),
		"data":             data,
	})
}

func (h *OpenAIAPIHandler) provimuxForecastAccounts(c *gin.Context) map[string][]modelAccount {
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
			marker := auth.ProvimuxAccountMarker()
			if marker == "" {
				// Identity cannot be disclosed: keep the candidate row with forecast: null
				// so an ambiguous model is never made to look unambiguous.
				rows[i].Forecast = nil
				continue
			}
			var expected *readings.Ref
			if ref := manager.ProvimuxExpectedEntry(auth, model); ref != "" {
				r := readings.Ref(ref)
				expected = &r
			}
			rows[i].Forecast = &readings.AccountForecast{
				GatewayProtocol: handlers.ProvimuxGatewayProtocol,
				Account:         marker,
				Model:           model,
				Answered:        provimuxAnsweredRefs(client, auth.ID, marker, model),
				Expected:        expected,
				Adds:            provimuxAdditionsFromMap(manager.ProvimuxAdds(auth, model)),
				BillingMode:     manager.ProvimuxBillingMode(auth, model),
			}
		}
	}
	return accounts
}

func provimuxAdditionsFromMap(adds map[string]string) *readings.Additions {
	if adds == nil {
		return nil
	}
	out := &readings.Additions{}
	if retention := adds["cache.retention"]; retention == string(readings.FiveMinutes) || retention == string(readings.OneHour) {
		ttl := readings.TTL(retention)
		out.Retention = &ttl
	}
	return out
}
