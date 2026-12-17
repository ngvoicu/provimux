package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/claude"
)

func TestProvimuxProtocol3RejectedOnUnsupportedRoutes(t *testing.T) {
	cfg := parseTestServerConfigYAML(t, `config-version: 8
access:
  api-keys:
    - test-key
`)
	srv := newTestServerWithConfig(t, cfg)

	routes := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "v1beta-models-list", method: http.MethodGet, path: "/v1beta/models"},
		{name: "v1beta-model-detail", method: http.MethodGet, path: "/v1beta/models/gemini-2.5-pro"},
		{name: "v1beta-generateContent", method: http.MethodPost, path: "/v1beta/models/gemini-2.5-pro:generateContent", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "v1beta-streamGenerateContent", method: http.MethodPost, path: "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "v1beta-countTokens", method: http.MethodPost, path: "/v1beta/models/gemini-2.5-pro:countTokens", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "v1beta-interactions", method: http.MethodPost, path: "/v1beta/interactions", body: `{"model":"gemini-2.5-pro","input":"hi"}`},
		{name: "v1-messages-count_tokens", method: http.MethodPost, path: "/v1/messages/count_tokens", body: `{"model":"claude-sonnet","messages":[{"role":"user","content":"hi"}]}`},
	}

	for _, tc := range routes {
		t.Run(tc.name+"/unauthenticated-401-before-406", func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set(handlers.ProvimuxProtocolHeader, "3")
			rr := httptest.NewRecorder()
			srv.engine.ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s unauthenticated got %d, want 401; body=%s", tc.method, tc.path, rr.Code, rr.Body.String())
			}
		})

		for _, proto := range []string{"3", "2"} {
			t.Run(tc.name+"/proto-"+proto+"-returns-406", func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer test-key")
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				req.Header.Set(handlers.ProvimuxProtocolHeader, proto)
				rr := httptest.NewRecorder()
				srv.engine.ServeHTTP(rr, req)
				if rr.Code != http.StatusNotAcceptable {
					t.Fatalf("%s %s proto=%s got %d, want 406; body=%s", tc.method, tc.path, proto, rr.Code, rr.Body.String())
				}
				if got := rr.Header().Get(handlers.ProvimuxRequestIDHeader); got != "" {
					t.Fatalf("%s %s proto=%s emitted %s=%q on 406", tc.method, tc.path, proto, handlers.ProvimuxRequestIDHeader, got)
				}
				if !strings.Contains(rr.Body.String(), "unsupported_protocol") {
					t.Fatalf("%s %s proto=%s body=%s, want unsupported_protocol code", tc.method, tc.path, proto, rr.Body.String())
				}
			})
		}
	}

	t.Run("unnegotiated-v1beta-models-still-200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
		req.Header.Set("Authorization", "Bearer test-key")
		rr := httptest.NewRecorder()
		srv.engine.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /v1beta/models unnegotiated got %d, want 200; body=%s", rr.Code, rr.Body.String())
		}
	})

	t.Run("direct-mounted-handlers-reject-proto-3", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		engine := gin.New()
		engine.Use(handlers.ProvimuxConsumeProtocolMiddleware())
		engine.GET("/v1beta/models", srv.geminiModelsHandler(nil))
		engine.GET("/v1beta/models/*action", srv.geminiGetHandler(nil))
		engine.POST("/v1/messages/count_tokens", claude.NewClaudeCodeAPIHandler(srv.handlers).ClaudeCountTokens)

		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/v1beta/models"},
			{http.MethodGet, "/v1beta/models/gemini-2.5-pro"},
			{http.MethodPost, "/v1/messages/count_tokens"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			req.Header.Set(handlers.ProvimuxProtocolHeader, "3")
			rr := httptest.NewRecorder()
			engine.ServeHTTP(rr, req)
			if rr.Code != http.StatusNotAcceptable {
				t.Fatalf("direct %s %s got %d, want 406; body=%s", tc.method, tc.path, rr.Code, rr.Body.String())
			}
		}
	})
}

// The Provimux /v1 routes take protocol 3 or none: X-Provimux-Protocol: 2 is refused 406, and only once the client
// key passed (401 first). The readings mirror's GET routes: TestProvimuxReadingsMirrorAccess.
func TestProvimuxUnsupportedProtocolOnProvimuxRoutes(t *testing.T) {
	srv := newTestServerWithConfig(t, parseTestServerConfigYAML(t, "config-version: 8\naccess:\n  api-keys:\n    - test-key\n"))
	for _, path := range []string{"/v1/provimux/session-route", "/v1/provimux/session-route/release", "/v1/provimux/keeper/messages", "/v1/provimux/keeper/responses"} {
		for _, tc := range []struct {
			key, protocol string
			refused       int // 0: any answer but 401 and 406
		}{
			{"", "2", http.StatusUnauthorized},
			{"test-key", "2", http.StatusNotAcceptable},
			{"test-key", "3", 0},
			{"test-key", "", 0},
		} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"provimux-protocol-test"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.key != "" {
				req.Header.Set("Authorization", "Bearer "+tc.key)
			}
			if tc.protocol != "" {
				req.Header.Set(handlers.ProvimuxProtocolHeader, tc.protocol)
			}
			rr := httptest.NewRecorder()
			srv.engine.ServeHTTP(rr, req)
			if tc.refused != 0 && rr.Code != tc.refused || tc.refused == 0 && (rr.Code == http.StatusUnauthorized || rr.Code == http.StatusNotAcceptable) {
				t.Fatalf("POST %s key %q protocol %q: %d %s", path, tc.key, tc.protocol, rr.Code, rr.Body.String())
			}
			if tc.refused == http.StatusNotAcceptable && !strings.Contains(rr.Body.String(), "unsupported_protocol") {
				t.Fatalf("POST %s protocol 2: body %s, want unsupported_protocol", path, rr.Body.String())
			}
		}
	}
}
