package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Codex cloaking (Codex's User-Agent and Originator) is for the ChatGPT/Codex
// login. OpenAI refuses an API-key request that names itself Codex on an
// organization enrolled in the API credits benefit (400
// codex_byok_restricted_by_api_credit_promo), so an API key carries the
// caller's own identity unless its own entry opts in to cloaking. No test here
// reaches OpenAI: the HTTP tests send to a local fixture server, the others
// only build headers.

const codexIdentityOpenAIBaseURL = "https://api.openai.com/v1"

func codexIdentityAPIKeyAuth(baseURL string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{
		ID:       "codex-apikey-identity",
		Provider: "codex",
		Attributes: map[string]string{
			"auth_kind": "apikey",
			"base_url":  baseURL,
			"api_key":   "sk-test",
		},
	}
}

func codexIdentityOAuthAuth(baseURL string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{
		ID:         "codex-oauth-identity",
		Provider:   "codex",
		Attributes: map[string]string{"auth_kind": "oauth", "base_url": baseURL},
		Metadata: map[string]any{
			"type":         "codex",
			"access_token": "oauth-access-token",
			"account_id":   "acct-1",
		},
	}
}

func codexIdentityCallerHeaders() http.Header {
	h := http.Header{}
	h.Set("User-Agent", "pi/1.0")
	h.Set("Originator", "pi")
	return h
}

// runCodexIdentityRequest sends one request through Execute or ExecuteStream to
// a local fixture server, with the caller's headers on the gin request, and
// returns the headers the upstream received.
func runCodexIdentityRequest(t *testing.T, cfg *config.Config, newAuth func(string) *cliproxyauth.Auth, caller http.Header, stream bool) http.Header {
	t.Helper()
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + codexPromptCacheTTLCompleted + "\n\n"))
	}))
	defer upstream.Close()

	gin.SetMode(gin.TestMode)
	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ginCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	for key, values := range caller {
		ginCtx.Request.Header[key] = append([]string(nil), values...)
	}
	ctx := context.WithValue(context.Background(), "gin", ginCtx)

	executor := NewCodexExecutor(cfg)
	req := cliproxyexecutor.Request{Model: "gpt-5.6", Payload: codexPromptCacheTTLPayload("")}
	opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream}
	auth := newAuth(upstream.URL + "/v1")
	if stream {
		result, errStream := executor.ExecuteStream(ctx, auth, req, opts)
		if errStream != nil {
			t.Fatalf("ExecuteStream error: %v", errStream)
		}
		for range result.Chunks {
		}
	} else if _, errExec := executor.Execute(ctx, auth, req, opts); errExec != nil {
		t.Fatalf("Execute error: %v", errExec)
	}
	if got == nil {
		t.Fatal("upstream received no request")
	}
	return got
}

func assertCodexIdentity(t *testing.T, headers http.Header, wantUserAgent, wantOriginator string) {
	t.Helper()
	if got := headers.Get("User-Agent"); got != wantUserAgent {
		t.Errorf("User-Agent = %q, want %q", got, wantUserAgent)
	}
	if got := headers.Get("Originator"); got != wantOriginator {
		t.Errorf("Originator = %q, want %q", got, wantOriginator)
	}
}

// assertOwnIdentity checks an API-key request whose caller sent no identity:
// CPA's own User-Agent and no Originator, never Codex's.
func assertOwnIdentity(t *testing.T, headers http.Header) {
	t.Helper()
	assertCodexIdentity(t, headers, codexAPIKeyUserAgent(), "")
}

func TestCodexAPIKeyCarriesCallerIdentityUpstream(t *testing.T) {
	for _, mode := range codexPromptCacheTTLModes() {
		t.Run(mode.name, func(t *testing.T) {
			got := runCodexIdentityRequest(t, &config.Config{}, codexIdentityAPIKeyAuth, codexIdentityCallerHeaders(), mode.stream)
			assertCodexIdentity(t, got, "pi/1.0", "pi")
		})
	}
}

func TestCodexAPIKeyWithoutCallerIdentityIsNotCodex(t *testing.T) {
	for _, mode := range codexPromptCacheTTLModes() {
		t.Run(mode.name, func(t *testing.T) {
			got := runCodexIdentityRequest(t, &config.Config{}, codexIdentityAPIKeyAuth, http.Header{}, mode.stream)
			assertOwnIdentity(t, got)
		})
	}
}

func TestCodexLoginStillCloakedUpstream(t *testing.T) {
	for _, mode := range codexPromptCacheTTLModes() {
		t.Run(mode.name, func(t *testing.T) {
			got := runCodexIdentityRequest(t, &config.Config{}, codexIdentityOAuthAuth, codexIdentityCallerHeaders(), mode.stream)
			assertCodexIdentity(t, got, codexUserAgent, codexOriginator)
		})
	}
}

func TestCodexLoginCloakingSettingStillTurnsItOff(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{DisableCodexCloaking: true}}
	for _, mode := range codexPromptCacheTTLModes() {
		t.Run(mode.name, func(t *testing.T) {
			got := runCodexIdentityRequest(t, cfg, codexIdentityOAuthAuth, codexIdentityCallerHeaders(), mode.stream)
			assertCodexIdentity(t, got, "pi/1.0", "pi")
		})
	}
}

// The headers of an API-key request to api.openai.com, built for HTTP and for
// the WebSocket: cloaked only when the key's own entry says
// disable-codex-cloaking: false, whatever the global setting says.
func TestCodexAPIKeyToOpenAICloakedOnlyByItsOwnOptIn(t *testing.T) {
	disabled, enabled := true, false
	for _, tc := range []struct {
		name    string
		cfg     *config.Config
		cloaked bool
	}{
		{"default", &config.Config{}, false},
		{"setting false", &config.Config{Codex: config.CodexConfig{DisableCodexCloaking: false}}, false},
		{"setting true", &config.Config{Codex: config.CodexConfig{DisableCodexCloaking: true}}, false},
		{"key disable-cloaking false", &config.Config{CodexKey: []config.CodexKey{{APIKey: "sk-test", BaseURL: codexIdentityOpenAIBaseURL, DisableCodexCloaking: &enabled}}}, true},
		{"key disable-cloaking true", &config.Config{CodexKey: []config.CodexKey{{APIKey: "sk-test", BaseURL: codexIdentityOpenAIBaseURL, DisableCodexCloaking: &disabled}}}, false},
		{"setting true, key disable-cloaking false", &config.Config{Codex: config.CodexConfig{DisableCodexCloaking: true}, CodexKey: []config.CodexKey{{APIKey: "sk-test", BaseURL: codexIdentityOpenAIBaseURL, DisableCodexCloaking: &enabled}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			auth := codexIdentityAPIKeyAuth(codexIdentityOpenAIBaseURL)
			if got := !isCodexCloakingDisabled(cfg, auth); got != tc.cloaked {
				t.Fatalf("cloaked = %v, want %v", got, tc.cloaked)
			}
			withCaller := func(headers http.Header) {
				t.Helper()
				if tc.cloaked {
					assertCodexIdentity(t, headers, codexUserAgent, codexOriginator)
				} else {
					assertCodexIdentity(t, headers, "pi/1.0", "pi")
				}
			}
			bare := func(headers http.Header) {
				t.Helper()
				if tc.cloaked {
					assertCodexIdentity(t, headers, codexUserAgent, codexOriginator)
				} else {
					assertOwnIdentity(t, headers)
				}
			}

			req, err := http.NewRequest(http.MethodPost, codexIdentityOpenAIBaseURL+"/responses", nil)
			if err != nil {
				t.Fatal(err)
			}
			applyCodexHeadersFromSources(req, auth, "sk-test", true, cfg, codexIdentityCallerHeaders())
			withCaller(req.Header)

			bareReq, err := http.NewRequest(http.MethodPost, codexIdentityOpenAIBaseURL+"/responses", nil)
			if err != nil {
				t.Fatal(err)
			}
			applyCodexHeadersFromSources(bareReq, auth, "sk-test", true, cfg, nil)
			bare(bareReq.Header)

			for _, native := range []bool{false, true} {
				withCaller(applyCodexWebsocketHeaders(context.Background(), nil, auth, "sk-test", cfg, native, codexIdentityCallerHeaders()))
				bare(applyCodexWebsocketHeaders(context.Background(), nil, auth, "sk-test", cfg, native, http.Header{}))
			}
		})
	}
}

// A login is cloaked on HTTP and on the WebSocket unless the setting turns it off.
func TestCodexLoginCloakingFollowsSetting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		disable bool
		wantUA  string
		wantOrg string
	}{
		{"cloaked by default", false, codexUserAgent, codexOriginator},
		{"setting turns it off", true, "pi/1.0", "pi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Codex: config.CodexConfig{DisableCodexCloaking: tc.disable}}
			auth := codexIdentityOAuthAuth("")
			req, err := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", nil)
			if err != nil {
				t.Fatal(err)
			}
			applyCodexHeadersFromSources(req, auth, "oauth-access-token", true, cfg, codexIdentityCallerHeaders())
			assertCodexIdentity(t, req.Header, tc.wantUA, tc.wantOrg)

			ws := applyCodexWebsocketHeaders(context.Background(), nil, auth, "oauth-access-token", cfg, false, codexIdentityCallerHeaders())
			assertCodexIdentity(t, ws, tc.wantUA, tc.wantOrg)
		})
	}
}
