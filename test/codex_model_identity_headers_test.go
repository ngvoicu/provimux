package test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The bundled gpt-5.6-luna declares Codex's User-Agent and Originator as model
// override headers. They are Codex's identity, so they reach the upstream only
// on a cloaked request: an API key whose own entry opts in, or a login with
// cloaking on. Through the manager (alias resolution, executor selection), for
// the model and an alias of it, over HTTP, SSE and the WebSocket, against a
// local fixture server.
func TestCodexModelIdentityHeadersFollowCloaking(t *testing.T) {
	const (
		codexUA         = "codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)"
		codexOriginator = "codex-tui"
		luna            = "gpt-5.6-luna"
		alias           = "my-luna"
		completed       = `{"type":"response.completed","response":{"id":"resp_1","status":"completed","model":"gpt-5.6-luna","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	)
	creds := []struct {
		name           string
		apiKey         bool
		optIn          bool
		loginCloakOff  bool
		wantUserAgent  string
		wantOriginator string
	}{
		{name: "apikey", apiKey: true, wantUserAgent: "pi/1.0", wantOriginator: "pi"},
		{name: "apikey-opted", apiKey: true, optIn: true, wantUserAgent: codexUA, wantOriginator: codexOriginator},
		{name: "login", wantUserAgent: codexUA, wantOriginator: codexOriginator},
		{name: "login-off", loginCloakOff: true, wantUserAgent: "pi/1.0", wantOriginator: "pi"},
	}
	// The catalog's own entry, with its override headers, as the service registers it.
	var catalogLuna *registry.ModelInfo
	for _, info := range registry.GetCodexProModels() {
		if info != nil && info.ID == luna {
			catalogLuna = info
		}
	}
	if catalogLuna == nil || catalogLuna.Config == nil || catalogLuna.Config.OverrideHeader["user-agent"] != codexUA || catalogLuna.Config.OverrideHeader["originator"] != codexOriginator {
		t.Fatalf("the bundled %s no longer declares Codex's identity headers; this test needs a model that does", luna)
	}
	aliasInfo := *catalogLuna
	aliasInfo.ID = alias

	for _, model := range []string{luna, alias} {
		for _, route := range []string{"http", "sse", "ws", "ws-stream"} {
			for _, cred := range creds {
				name := model + "/" + route + "/" + cred.name
				t.Run(name, func(t *testing.T) {
					received := make(chan http.Header, 1)
					gotModel := make(chan string, 1)
					upgrader := websocket.Upgrader{}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						received <- r.Header.Clone()
						if websocket.IsWebSocketUpgrade(r) {
							conn, errUpgrade := upgrader.Upgrade(w, r, nil)
							if errUpgrade != nil {
								t.Errorf("upgrade websocket: %v", errUpgrade)
								return
							}
							defer func() { _ = conn.Close() }()
							_, msg, errRead := conn.ReadMessage()
							if errRead != nil {
								t.Errorf("read websocket request: %v", errRead)
								return
							}
							gotModel <- ojson.GetBytes(msg, "model").String()
							if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(completed)); errWrite != nil {
								t.Errorf("write websocket event: %v", errWrite)
							}
							return
						}
						body, _ := io.ReadAll(r.Body)
						gotModel <- ojson.GetBytes(body, "model").String()
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: %s\n\n", completed)
					}))
					defer server.Close()
					baseURL := server.URL + "/v1"

					authID := "identity-" + strings.NewReplacer("/", "-", ".", "-").Replace(name)
					cfg := &config.Config{Codex: config.CodexConfig{DisableCodexCloaking: cred.loginCloakOff}}
					auth := &cliproxyauth.Auth{ID: authID, Provider: "codex", Status: cliproxyauth.StatusActive, Attributes: map[string]string{"base_url": baseURL}}
					if strings.HasPrefix(route, "ws") {
						auth.Attributes["websockets"] = "true"
					}
					if cred.apiKey {
						key := config.CodexKey{APIKey: "sk-test", BaseURL: baseURL, Models: []config.CodexModel{{Name: luna, Alias: alias}}}
						auth.Attributes["auth_kind"] = "apikey"
						auth.Attributes["api_key"] = "sk-test"
						if cred.optIn {
							optIn := false
							key.DisableCodexCloaking = &optIn
							auth.Attributes[cliproxyauth.AttributeCodexDisableCloaking] = "false"
						}
						cfg.CodexKey = []config.CodexKey{key}
					} else {
						auth.Attributes["auth_kind"] = "oauth"
						auth.Metadata = map[string]any{"type": "codex", "access_token": "oauth-access-token", "account_id": "acct-1"}
					}

					manager := cliproxyauth.NewManager(nil, &cliproxyauth.RoundRobinSelector{}, nil)
					manager.SetRetryConfig(0, 0, 0)
					manager.SetConfig(cfg)
					if !cred.apiKey {
						manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: luna, Alias: alias}}})
					}
					manager.RegisterExecutor(runtimeexecutor.NewCodexAutoExecutor(cfg))
					lunaInfo, lunaAlias := *catalogLuna, aliasInfo
					registry.GetGlobalRegistry().RegisterClient(authID, "codex", []*registry.ModelInfo{&lunaInfo, &lunaAlias})
					t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(authID) })
					if got := registry.ModelOverrideHeaders(luna)["user-agent"]; got != codexUA {
						t.Fatalf("registered %s carries no Codex User-Agent override (%q)", luna, got)
					}
					if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
						t.Fatal(errRegister)
					}

					caller := http.Header{}
					caller.Set("User-Agent", "pi/1.0")
					caller.Set("Originator", "pi")
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if strings.HasPrefix(route, "ws") {
						ctx = cliproxyexecutor.WithDownstreamWebsocket(ctx)
					}
					req := cliproxyexecutor.Request{Model: model, Payload: []byte(fmt.Sprintf(`{"model":%q,"input":"hello"}`, model))}
					opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: caller, Stream: route == "sse" || route == "ws-stream"}
					if opts.Stream {
						result, errStream := manager.ExecuteStream(ctx, []string{"codex"}, req, opts)
						if errStream != nil {
							t.Fatal(errStream)
						}
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								t.Fatal(chunk.Err)
							}
						}
					} else if _, errExec := manager.Execute(ctx, []string{"codex"}, req, opts); errExec != nil {
						t.Fatal(errExec)
					}

					headers := <-received
					if upstream := <-gotModel; upstream != luna {
						t.Fatalf("upstream model = %q, want %q", upstream, luna)
					}
					if got := headers.Get("User-Agent"); got != cred.wantUserAgent {
						t.Errorf("User-Agent = %q, want %q", got, cred.wantUserAgent)
					}
					if got := headers.Get("Originator"); got != cred.wantOriginator {
						t.Errorf("Originator = %q, want %q", got, cred.wantOriginator)
					}
					if isWS := headers.Get("Upgrade") != ""; isWS != strings.HasPrefix(route, "ws") {
						t.Errorf("websocket upgrade = %v for route %s", isWS, route)
					}
				})
			}
		}
	}
}
