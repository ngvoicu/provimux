package openai

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Codex sends its Persistent mode as the wire effort "disabled" (upstream d059100f2): a model whose record
// declares the persistent mode, as gpt-6.3-astra's does, takes it; any other refuses it. These tests follow
// "disabled" through a continued conversation on the real Responses handlers, the auth manager and the Codex
// executor, against a recording upstream, with and without the account option that sends HTTP requests over a
// WebSocket (http_to_websockets, upstream #9049).

// newPersistentEffortGateway is newEffortGateway's gateway with one model, whose record declares the ultra and
// persistent modes, on an account that also sends HTTP requests over a WebSocket where httpToWebsockets is set.
func newPersistentEffortGateway(t *testing.T, opts effortGatewayOptions, httpToWebsockets bool) *effortGateway {
	t.Helper()
	g := &effortGateway{upstream: &effortUpstream{name: "a"}, model: "persistent-effort-model"}
	server := g.upstream.serve(t)
	cfg := &config.Config{}
	cfg.Codex.ResponseSteering = opts.steering
	cfg.CodexResponseSteering = opts.steering
	manager := coreauth.NewManager(nil, nil, nil)
	g.manager = manager
	manager.SetConfig(cfg)
	manager.RegisterExecutor(runtimeexecutor.NewCodexAutoExecutor(cfg))
	authID := "persistent-" + strings.NewReplacer("/", "-", " ", "-", "=", "-").Replace(t.Name())
	metadata := map[string]any{"type": "codex", "access_token": "outer-test-token", "account_id": "acct-test", "expired": time.Now().Add(240 * time.Hour).Format(time.RFC3339)}
	if opts.siwc {
		metadata["use_siwc"] = true
		metadata["siwc"] = map[string]any{"access_token": "siwc-test-token", "client_id": "oaiapp_test"}
	}
	attributes := map[string]string{"auth_kind": "oauth", "base_url": server.URL + "/v1", "websockets": "true"}
	if httpToWebsockets {
		attributes[coreauth.AttributeHTTPToWebsockets] = "true"
	}
	if _, errRegister := manager.Register(context.Background(), &coreauth.Auth{ID: authID, Provider: "codex", Status: coreauth.StatusActive, Attributes: attributes, Metadata: metadata}); errRegister != nil {
		t.Fatal(errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(authID, "codex", []*registry.ModelInfo{{
		ID:                         g.model,
		Object:                     "model",
		OwnedBy:                    "openai",
		Type:                       "openai",
		Thinking:                   &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh", "max"}, Modes: []string{"ultra", "persistent"}},
		SupportConfigurationUpdate: opts.updates,
	}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(authID) })
	h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
	router := gin.New()
	router.GET("/v1/responses", h.ResponsesWebsocket)
	router.POST("/v1/responses", h.Responses)
	g.downstream = httptest.NewServer(router)
	t.Cleanup(g.downstream.Close)
	return g
}

func newPersistentEffortConversation(t *testing.T, route effortGatewayOptions, transport string, httpToWebsockets bool) *effortConversation {
	t.Helper()
	route.steering = transport == "duplex"
	c := &effortConversation{t: t, g: newPersistentEffortGateway(t, route, httpToWebsockets)}
	if transport == "execute" {
		t.Cleanup(func() { c.g.manager.CloseExecutionSession(t.Name()) })
	} else {
		c.conn = c.g.dial(t)
	}
	return c
}

// persistentConversation plays root, child and grandchild, each a continuation of the one before at the
// request-level effort low; the root alone carries the update given. It returns what the upstream received.
func persistentConversation(t *testing.T, route effortGatewayOptions, transport string, httpToWebsockets bool, rootUpdate string) ([]effortReceived, []string, int) {
	t.Helper()
	c := newPersistentEffortConversation(t, route, transport, httpToWebsockets)
	root := c.turn(c.g.model, "", "low", rootUpdate, "root")
	child := c.turn(c.g.model, root, "low", "", "child")
	c.turn(c.g.model, child, "low", "", "grandchild")
	c.g.upstream.mu.Lock()
	dials := c.g.upstream.dials
	c.g.upstream.mu.Unlock()
	return c.g.upstream.all(), c.parents, dials
}

// On the routes that remove configuration_update items, the gateway collapses the root's Persistent update into
// the request-level effort and restores it on each continuation that states no update of its own: the whole
// conversation goes out at "disabled", over the one upstream socket. A continuation's bytes differ from the same
// conversation without the update only in reasoning.effort. The HTTP-to-WebSocket option changes nothing here: it
// is for HTTP requests, and these turns arrive over a WebSocket.
func TestCodexPersistentEffortCarriedThroughContinuedConversation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range effortRemovingRoutes {
		for _, transport := range []string{"serial", "duplex", "execute"} {
			for _, httpToWebsockets := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/http-to-websockets=%t", route.route(), transport, httpToWebsockets), func(t *testing.T) {
					var without []effortReceived
					t.Run("without-update", func(t *testing.T) {
						without, _, _ = persistentConversation(t, route, transport, httpToWebsockets, "")
					})
					if len(without) != 3 || !slices.Equal(effortGot(without), []string{"low", "low", "low"}) {
						t.Fatalf("without the update the upstream got %v", effortGot(without))
					}
					wire, parents, dials := persistentConversation(t, route, transport, httpToWebsockets, "disabled")
					if got := effortGot(wire); !slices.Equal(got, []string{"disabled", "disabled", "disabled"}) {
						t.Fatalf("upstream got %v, want the Persistent effort on every turn", got)
					}
					if dials != 1 {
						t.Errorf("got %d upstream dials, want 1", dials)
					}
					for i, r := range wire {
						if !r.websocket || r.previous != parents[i] {
							t.Errorf("turn %d: websocket %t, parent %q, want %q", i+1, r.websocket, r.previous, parents[i])
						}
					}
					for i := 1; i < len(wire); i++ {
						if effortMaskedDigest(wire[i], "effort") != effortMaskedDigest(without[i], "effort") {
							t.Errorf("turn %d differs from the conversation without the update outside reasoning.effort:\n%s\n%s", i+1, wire[i].body, without[i].body)
						}
					}
				})
			}
		}
	}
}

// Where the model's record takes configuration_update items, the update goes out as the client sent it and the
// upstream holds it for the conversation: the gateway restores nothing, and each continuation goes out byte for
// byte as it would without the update.
func TestCodexPersistentEffortUpdateHeldUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	route := effortGatewayOptions{updates: true}
	for _, transport := range []string{"serial", "duplex", "execute"} {
		for _, httpToWebsockets := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/http-to-websockets=%t", route.route(), transport, httpToWebsockets), func(t *testing.T) {
				var without []effortReceived
				t.Run("without-update", func(t *testing.T) {
					without, _, _ = persistentConversation(t, route, transport, httpToWebsockets, "")
				})
				wire, _, dials := persistentConversation(t, route, transport, httpToWebsockets, "disabled")
				if got := effortGot(wire); !slices.Equal(got, []string{"low+disabled", "low", "low"}) {
					t.Fatalf("upstream got %v", got)
				}
				if dials != 1 {
					t.Errorf("got %d upstream dials, want 1", dials)
				}
				if len(without) != 3 || effortDigest(wire[1:]) != effortDigest(without[1:]) {
					t.Errorf("the continuations differ from the conversation without the update")
				}
			})
		}
	}
}

// HTTP requests take "disabled" too, and with the HTTP-to-WebSocket option they go out over a WebSocket of their
// own, one per request. The carry lives with an upstream socket's answers, so it does not reach a continuation
// sent over HTTP, with the option or without it: the continuation goes out at its own request-level effort.
func TestCodexPersistentEffortOverHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range effortRemovingRoutes {
		for _, httpToWebsockets := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/http-to-websockets=%t", route.route(), httpToWebsockets), func(t *testing.T) {
				g := newPersistentEffortGateway(t, route, httpToWebsockets)
				g.turnOverSSE(t, effortProbe(g.model, "", "low", "disabled", "root"))
				g.turnOverSSE(t, effortProbe(g.model, "resp_a_1", "low", "", "child"))
				wire := g.upstream.all()
				if got := effortGot(wire); !slices.Equal(got, []string{"disabled", "low"}) {
					t.Fatalf("upstream got %v", got)
				}
				for i, r := range wire {
					if r.websocket != httpToWebsockets {
						t.Errorf("request %d: websocket %t, want %t", i+1, r.websocket, httpToWebsockets)
					}
				}
				g.upstream.mu.Lock()
				dials := g.upstream.dials
				g.upstream.mu.Unlock()
				if want := map[bool]int{false: 0, true: 2}[httpToWebsockets]; dials != want {
					t.Errorf("got %d upstream dials, want %d", dials, want)
				}
				t.Logf("PERSISTENT-HTTP %s: %v, previous %q", t.Name(), effortGot(wire), wire[1].previous)
			})
		}
	}
}
