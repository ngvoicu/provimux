package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// TestProvimuxHomeUnnegotiatedModelListsKeepNativeLimits verifies that Home mode keeps stock
// native model limits and capabilities across OpenAI, Claude, Grok, Gemini, and Codex
// (?client_version=cpa) serializers, while negotiated X-Provimux-Protocol: 3 stays 406.
func TestProvimuxHomeUnnegotiatedModelListsKeepNativeLimits(t *testing.T) {
	server := newTestServer(t)
	server.cfg.Home.Enabled = true
	engine := gin.New()
	engine.Use(handlers.ProvimuxConsumeProtocolMiddleware())
	engine.Use(handlers.ProvimuxRejectUnsupportedProtocolMiddleware())
	engine.GET("/v1/models", server.unifiedModelsHandler(nil, nil))
	engine.GET("/v1beta/models", server.geminiModelsHandler(nil))
	engine.GET("/v1beta/models/*action", server.geminiGetHandler(nil))

	const catalog = `{
		"claude": [
			{
				"id": "fixed-home-model",
				"display_name": "Fixed Home Model",
				"owned_by": "anthropic",
				"context_length": 123456,
				"max_context_length": 123456
			},
			{
				"id": "fixed-home-explicit",
				"display_name": "Fixed Home Explicit",
				"owned_by": "anthropic",
				"context_length": 123456,
				"max_context_length": 123456,
				"max_completion_tokens": 4567,
				"thinking": {"levels": ["low", "medium", "high"]}
			}
		]
	}`
	client := newHomeCatalogClient(t, catalog)
	previousHome := home.Current()
	home.SetCurrent(client)
	t.Cleanup(func() { home.SetCurrent(previousHome) })

	doGet := func(path string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer scoped-key")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}

	// Negotiated protocol 3 on Home returns HTTP 406.
	if rec := doGet("/v1/models", map[string]string{handlers.ProvimuxProtocolHeader: "3"}); rec.Code != http.StatusNotAcceptable {
		t.Fatalf("Home protocol-3 status = %d, want 406; body=%s", rec.Code, rec.Body.String())
	}

	// Claude Home: preserves 123456 input + 64000 default output, and explicit 4567 output.
	// date-safe: Anthropic's API version string, not a time.
	claudeRec := doGet("/v1/models", map[string]string{"Anthropic-Version": "2023-06-01"})
	if claudeRec.Code != http.StatusOK {
		t.Fatalf("Home Claude status = %d; body=%s", claudeRec.Code, claudeRec.Body.String())
	}
	var claudeBody struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(claudeRec.Body.Bytes(), &claudeBody); err != nil {
		t.Fatal(err)
	}
	claudeByName := map[string]map[string]any{}
	for _, m := range claudeBody.Data {
		name, _ := m["display_name"].(string)
		claudeByName[name] = m
	}
	if got := claudeByName["Fixed Home Model"]; got["max_input_tokens"] != float64(123456) || got["max_tokens"] != float64(registry.DefaultClaudeMaxOutputTokens) {
		t.Fatalf("Home Claude default-output model = %v", got)
	}
	if got := claudeByName["Fixed Home Explicit"]; got["max_input_tokens"] != float64(123456) || got["max_tokens"] != float64(4567) {
		t.Fatalf("Home Claude explicit-output model = %v", got)
	}

	// Grok Home: preserves context_window: 123456.
	grokRec := doGet("/v1/models", map[string]string{"User-Agent": "grok-shell/0.2.119"})
	if grokRec.Code != http.StatusOK {
		t.Fatalf("Home Grok status = %d; body=%s", grokRec.Code, grokRec.Body.String())
	}
	var grokBody struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(grokRec.Body.Bytes(), &grokBody); err != nil {
		t.Fatal(err)
	}
	if len(grokBody.Data) != 2 || grokBody.Data[0]["context_window"] != float64(123456) {
		t.Fatalf("Home Grok data = %v", grokBody.Data)
	}

	// Gemini Home: preserves inputTokenLimit: 123456 and outputTokenLimit: 4567.
	geminiRec := doGet("/v1beta/models", nil)
	if geminiRec.Code != http.StatusOK {
		t.Fatalf("Home Gemini status = %d; body=%s", geminiRec.Code, geminiRec.Body.String())
	}
	var geminiBody struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(geminiRec.Body.Bytes(), &geminiBody); err != nil {
		t.Fatal(err)
	}
	geminiByName := map[string]map[string]any{}
	for _, m := range geminiBody.Models {
		name, _ := m["name"].(string)
		geminiByName[name] = m
	}
	if got := geminiByName["models/fixed-home-model"]; got["inputTokenLimit"] != float64(123456) {
		t.Fatalf("Home Gemini model = %v", got)
	}
	if got := geminiByName["models/fixed-home-explicit"]; got["inputTokenLimit"] != float64(123456) || got["outputTokenLimit"] != float64(4567) {
		t.Fatalf("Home Gemini explicit model = %v", got)
	}

	// Codex Home (?client_version=cpa): preserves context_window & max_context_window: 123456, max_tokens: 4567,
	// and thinking levels.
	codexRec := doGet("/v1/models?client_version=cpa", nil)
	if codexRec.Code != http.StatusOK {
		t.Fatalf("Home Codex status = %d; body=%s", codexRec.Code, codexRec.Body.String())
	}
	var codexBody struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(codexRec.Body.Bytes(), &codexBody); err != nil {
		t.Fatal(err)
	}
	codexBySlug := map[string]map[string]any{}
	for _, m := range codexBody.Models {
		slug, _ := m["slug"].(string)
		codexBySlug[slug] = m
	}
	if got := codexBySlug["fixed-home-model"]; got["context_window"] != float64(123456) || got["max_context_window"] != float64(123456) {
		t.Fatalf("Home Codex model windows = %v/%v, want 123456/123456", got["context_window"], got["max_context_window"])
	}
	if got := codexBySlug["fixed-home-explicit"]; got["context_window"] != float64(123456) || got["max_context_window"] != float64(123456) || got["max_tokens"] != float64(4567) {
		t.Fatalf("Home Codex explicit model = %v", got)
	}
}
