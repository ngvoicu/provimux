package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type modelsAccountsResponse struct {
	Object          string                       `json:"object"`
	GatewayProtocol *int                         `json:"gateway_protocol"`
	Data            []map[string]json.RawMessage `json:"data"`
}

func TestOpenAIModelsProtocol3AndLegacyIncludeIgnored(t *testing.T) {
	gin.SetMode(gin.TestMode)
	manager := coreauth.NewManager(nil, nil, nil)
	model := "accounts-test-model"
	only := "accounts-test-key-only"
	compat := "accounts-test-lab/compat-model"
	auths := []*coreauth.Auth{
		{ID: "accounts-test-key", Provider: "claude", Attributes: map[string]string{coreauth.AttributeAPIKey: "secret-key", "priority": "-25"}},
		{ID: "accounts-test-login", Provider: "claude", Label: "someone@example.com", Attributes: map[string]string{coreauth.AttributeAuthKind: "oauth", "priority": "-15"}},
		{ID: "accounts-test-off", Provider: "claude", Disabled: true, Attributes: map[string]string{coreauth.AttributeAuthKind: "oauth", "priority": "-10"}},
		{ID: "accounts-test-compat", Provider: "openai-compatible-mine", Attributes: map[string]string{
			coreauth.AttributeAPIKey: "secret-compat-key",
			"base_url":               "https://user:secret-pass@OpenRouter.ai:443/api/v1?token=secret-token",
		}},
	}
	for _, auth := range auths {
		if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
			t.Fatalf("register %s: %v", auth.ID, errRegister)
		}
		models := []*registry.ModelInfo{{ID: model, OwnedBy: "anthropic"}}
		if auth.ID == "accounts-test-key" {
			models = append(models, &registry.ModelInfo{ID: only, OwnedBy: "anthropic"})
		}
		if auth.ID == "accounts-test-compat" {
			models = []*registry.ModelInfo{{ID: compat, OwnedBy: "openai"}}
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, models)
		id := auth.ID
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}
	handler := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(nil, manager))

	getStock := func(target string) (map[string]map[string]json.RawMessage, modelsAccountsResponse, string) {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, target, nil)
		handler.OpenAIModels(ctx)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", target, recorder.Code, recorder.Body.String())
		}
		var body modelsAccountsResponse
		if errDecode := json.Unmarshal(recorder.Body.Bytes(), &body); errDecode != nil {
			t.Fatalf("decode: %v", errDecode)
		}
		byID := map[string]map[string]json.RawMessage{}
		for _, entry := range body.Data {
			var id string
			_ = json.Unmarshal(entry["id"], &id)
			byID[id] = entry
		}
		return byID, body, recorder.Body.String()
	}

	// Unnegotiated requests (including legacy ?include=accounts and ?include=entries)
	// emit stock OpenAI shape with zero Provimux extension fields.
	for _, path := range []string{"/v1/models", "/v1/models?include=accounts", "/v1/models?include=entries"} {
		byID, body, raw := getStock(path)
		if body.GatewayProtocol != nil {
			t.Fatalf("GET %s carried gateway_protocol: %s", path, raw)
		}
		if strings.Contains(raw, `"contract"`) {
			t.Fatalf("GET %s carried legacy contract field: %s", path, raw)
		}
		if _, exists := byID[model]["accounts"]; exists {
			t.Fatalf("GET %s leaked accounts extension field: %s", path, raw)
		}
	}

	// Negotiated protocol-3 view carries Cache-Control: private, no-store,
	// gateway_protocol: 3, and sanitized accounts[] rows with host/forecast fields.
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	handler.ProvimuxModelsV3(ctx)
	if recorder.Code != http.StatusOK {
		t.Fatalf("ProvimuxModelsV3 = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", got)
	}
	raw := recorder.Body.String()
	var body modelsAccountsResponse
	if errDecode := json.Unmarshal(recorder.Body.Bytes(), &body); errDecode != nil {
		t.Fatalf("decode v3: %v", errDecode)
	}
	if body.Object != "list" || body.GatewayProtocol == nil || *body.GatewayProtocol != 3 {
		t.Fatalf("v3 header = %+v (%s)", body, raw)
	}
	byID := map[string]map[string]json.RawMessage{}
	for _, entry := range body.Data {
		var id string
		_ = json.Unmarshal(entry["id"], &id)
		byID[id] = entry
	}
	var accounts []map[string]any
	if errDecode := json.Unmarshal(byID[model]["accounts"], &accounts); errDecode != nil {
		t.Fatalf("decode accounts of %s: %v (%s)", model, errDecode, raw)
	}
	want := []map[string]any{
		{"provider": "claude", "kind": "oauth", "priority": float64(-15), "host": nil, "forecast": nil},
		{"provider": "claude", "kind": "apikey", "priority": float64(-25), "host": nil, "forecast": nil},
	}
	if len(accounts) != len(want) {
		t.Fatalf("accounts of %s = %v, want %v", model, accounts, want)
	}
	for i := range want {
		// No keeper can pin these accounts, and the row says so with [], never null.
		if pins, ok := accounts[i]["keeper_pin"].([]any); !ok || len(pins) != 0 {
			t.Fatalf("accounts[%d][keeper_pin] = %#v, want [] (all: %v)", i, accounts[i]["keeper_pin"], accounts)
		}
		delete(accounts[i], "keeper_pin")
		for key, value := range want[i] {
			if accounts[i][key] != value {
				t.Fatalf("accounts[%d][%s] = %v, want %v (all: %v)", i, key, accounts[i][key], value, accounts)
			}
		}
		if len(accounts[i]) != len(want[i]) {
			t.Fatalf("accounts[%d] has extra fields: %v", i, accounts[i])
		}
	}
	var keyOnly []map[string]any
	_ = json.Unmarshal(byID[only]["accounts"], &keyOnly)
	if len(keyOnly) != 1 || keyOnly[0]["kind"] != "apikey" {
		t.Fatalf("accounts of %s = %v, want one api key", only, keyOnly)
	}
	var compatAccounts []map[string]any
	_ = json.Unmarshal(byID[compat]["accounts"], &compatAccounts)
	if len(compatAccounts) != 1 || compatAccounts[0]["host"] != "openrouter.ai" || compatAccounts[0]["kind"] != "apikey" {
		t.Fatalf("accounts of %s = %v, want one api key on host openrouter.ai", compat, compatAccounts)
	}
	for _, secret := range []string{"secret-key", "secret-compat-key", "secret-pass", "secret-token", "/api/v1", "someone@example.com", "accounts-test-login"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("the model list exposes %q", secret)
		}
	}
}
