package openai

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// The effort a client chose, as the upstream receives it, through the real Responses handlers (WebSocket, with and
// without response steering, and SSE), the auth manager and the Codex executor, against recording upstreams, on
// the ordinary Codex route and on the Sign in with ChatGPT route, each with a model record that takes
// configuration_update items and one that takes none. No model request: every upstream is local.

// effortReceived is one request as the upstream received it.
type effortReceived struct {
	websocket bool
	effort    string
	updates   []string
	previous  string
	body      []byte
}

// effortUpstream records each request and answers it: with the captured answer where given, else with
// resp_<name>_<n>, ending as endings says (completed by default).
type effortUpstream struct {
	mu       sync.Mutex
	received []effortReceived
	dials    int
	name     string
	replies  [][]string
	endings  map[int]string
	// steerOn names the requests during which the client steers: the upstream reads the steer, accepts it, ends
	// the request steered and answers a successor.
	steerOn map[int]bool
	steers  []effortReceived
}

func (u *effortUpstream) events(n int) []string {
	if len(u.replies) >= n {
		return u.replies[n-1]
	}
	id := fmt.Sprintf("resp_%s_%d", u.name, n)
	created := fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"object":"response","created_at":1,"status":"in_progress","model":"effort-model","output":[]}}`, id)
	usage := `"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}`
	message := fmt.Sprintf(`[{"id":"msg_%s_%d","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer %d","annotations":[]}]}]`, u.name, n, n)
	ending := func(kind, respID, status, output string) string {
		return fmt.Sprintf(`{"type":%q,"response":{"id":%q,"object":"response","created_at":1,"status":%q,"model":"effort-model","output":%s,%s}}`, kind, respID, status, output, usage)
	}
	switch u.endings[n] {
	case "incomplete":
		return []string{created, fmt.Sprintf(`{"type":"response.incomplete","response":{"id":%q,"object":"response","created_at":1,"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"model":"effort-model","output":%s,%s}}`, id, message, usage)}
	case "failed":
		return []string{created, fmt.Sprintf(`{"type":"response.failed","response":{"id":%q,"object":"response","created_at":1,"status":"failed","error":{"code":"context_length_exceeded","message":"failed"},"model":"effort-model","output":[]}}`, id)}
	case "failed-without-created":
		return []string{fmt.Sprintf(`{"type":"response.failed","response":{"id":%q,"object":"response","created_at":1,"status":"failed","error":{"code":"context_length_exceeded","message":"failed"},"model":"effort-model","output":[]}}`, id)}
	case "cancelled":
		return []string{created, ending("response.done", id, "cancelled", message)}
	case "cancelled-without-created":
		return []string{ending("response.done", id, "cancelled", message)}
	case "other-id":
		return []string{created, ending("response.completed", id+"_other", "completed", message)}
	}
	return []string{created, ending("response.completed", id, "completed", message)}
}

func (u *effortUpstream) record(body []byte, overSocket bool) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	got := effortReceived{websocket: overSocket, body: bytes.Clone(body)}
	got.effort = ojson.GetBytes(body, "reasoning.effort").String()
	got.previous = ojson.GetBytes(body, "previous_response_id").String()
	for _, item := range ojson.GetBytes(body, "input").Array() {
		if item.Get("type").String() == "configuration_update" {
			got.updates = append(got.updates, item.Get("reasoning.effort").String())
		}
	}
	u.received = append(u.received, got)
	return len(u.received)
}

// serveSteer answers request n's creation, reads the client's steer, accepts it, ends n steered and answers its
// successor.
func (u *effortUpstream) serveSteer(conn *websocket.Conn, n int, write func(...string) bool) bool {
	id := fmt.Sprintf("resp_%s_%d", u.name, n)
	successor := id + "_successor"
	if !write(fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"status":"in_progress","output":[]}}`, id)) {
		return false
	}
	for {
		_, message, errRead := conn.ReadMessage()
		if errRead != nil {
			return false
		}
		if ojson.GetBytes(message, "type").String() != "response.steer" {
			continue
		}
		u.mu.Lock()
		steer := effortReceived{websocket: true, body: bytes.Clone(message), effort: ojson.GetBytes(message, "reasoning.effort").String()}
		for _, item := range ojson.GetBytes(message, "input").Array() {
			if item.Get("type").String() == "configuration_update" {
				steer.updates = append(steer.updates, item.Get("reasoning.effort").String())
			}
		}
		u.steers = append(u.steers, steer)
		u.mu.Unlock()
		break
	}
	usage := `"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}`
	return write(
		fmt.Sprintf(`{"type":"response.steer.accepted","steer":{"id":"steer_%d","previous_response_id":%q}}`, n, id),
		fmt.Sprintf(`{"type":"response.incomplete","response":{"id":%q,"status":"incomplete","incomplete_details":{"reason":"steered"},"output":[],%s}}`, id, usage),
		fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"status":"in_progress","output":[]}}`, successor),
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"steered"}]}}`,
		fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","output":[],%s}}`, successor, usage),
	)
}

func (u *effortUpstream) steered() []effortReceived {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]effortReceived(nil), u.steers...)
}

func (u *effortUpstream) all() []effortReceived {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]effortReceived(nil), u.received...)
}

func (u *effortUpstream) serve(t *testing.T) *httptest.Server {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			conn, errUpgrade := upgrader.Upgrade(w, r, nil)
			if errUpgrade != nil {
				t.Errorf("upgrade: %v", errUpgrade)
				return
			}
			defer func() { _ = conn.Close() }()
			u.mu.Lock()
			u.dials++
			u.mu.Unlock()
			write := func(events ...string) bool {
				for _, event := range events {
					if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(event)); errWrite != nil {
						return false
					}
				}
				return true
			}
			for {
				_, message, errRead := conn.ReadMessage()
				if errRead != nil {
					return
				}
				if ojson.GetBytes(message, "type").String() != "response.create" {
					continue
				}
				n := u.record(message, true)
				if u.steerOn[n] {
					if !u.serveSteer(conn, n, write) {
						return
					}
					continue
				}
				if !write(u.events(n)...) {
					return
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		n := u.record(body, false)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range u.events(n) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// effortGateway is the gateway under test: one Codex login (two where asked), on the route asked for.
type effortGateway struct {
	upstream   *effortUpstream
	manager    *coreauth.Manager
	downstream *httptest.Server
	model      string
	// secondModel is a second model of the account, or of the second account where there is one.
	secondModel string
	// second is the second account's upstream, where there is one.
	second *effortUpstream
}

type effortGatewayOptions struct {
	siwc bool
	// updates is what the model's gateway record says about configuration_update items.
	updates bool
	payload config.PayloadConfig
	// steering turns on response steering, which serves a downstream WebSocket through the duplex path.
	steering bool
	// replies are the answers' events, in turn (a captured conversation's).
	replies [][]string
	endings map[int]string
	steerOn map[int]bool
	// secondThinkingOff gives the second model a record with thinking off.
	secondThinkingOff    bool
	secondThinkingLevels []string
	// otherAccount serves the second model from a second login on the same route, with its own upstream, whose
	// answers have the same ids as the first's where sameIDs is set.
	otherAccount, sameIDs bool
	// websockets is the accounts' websockets attribute ("true" unless set).
	websockets string
	// afterAuth names the prompt on which the plugin adds a medium update.
	afterAuth string
	// mixedModels gives the second model the other record: it takes updates where the first takes none.
	mixedModels bool
}

func (o effortGatewayOptions) route() string {
	return fmt.Sprintf("siwc=%t/record-updates=%t", o.siwc, o.updates)
}

// removes reports whether the route removes a client's updates.
func (o effortGatewayOptions) removes() bool { return o.siwc || !o.updates }

// effortRoutes are the two routes, each with both model records.
var effortRoutes = []effortGatewayOptions{{siwc: true, updates: true}, {siwc: true, updates: false}, {siwc: false, updates: true}, {siwc: false, updates: false}}

// effortRemovingRoutes are the route and record combinations that remove updates.
var effortRemovingRoutes = []effortGatewayOptions{{siwc: false, updates: false}, {siwc: true, updates: false}, {siwc: true, updates: true}}

func effortAccount(t *testing.T, manager *coreauth.Manager, id, baseURL, websockets string, siwc bool, suffix string) {
	t.Helper()
	metadata := map[string]any{"type": "codex", "access_token": "outer-test-token" + suffix, "account_id": "acct-test" + suffix, "expired": time.Now().Add(240 * time.Hour).Format(time.RFC3339)}
	if siwc {
		metadata["use_siwc"] = true
		metadata["siwc"] = map[string]any{"access_token": "siwc-test-token" + suffix, "client_id": "oaiapp_test"}
	}
	if _, errRegister := manager.Register(context.Background(), &coreauth.Auth{
		ID:         id,
		Provider:   "codex",
		Status:     coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "base_url": baseURL, "websockets": websockets},
		Metadata:   metadata,
	}); errRegister != nil {
		t.Fatal(errRegister)
	}
}

func newEffortGateway(t *testing.T, opts effortGatewayOptions) *effortGateway {
	t.Helper()
	g := &effortGateway{upstream: &effortUpstream{name: "a", replies: opts.replies, endings: opts.endings, steerOn: opts.steerOn}, model: "effort-model", secondModel: "effort-second-model"}
	server := g.upstream.serve(t)
	websockets := opts.websockets
	if websockets == "" {
		websockets = "true"
	}
	cfg := &config.Config{Payload: opts.payload}
	cfg.Codex.ResponseSteering = opts.steering
	cfg.CodexResponseSteering = opts.steering
	manager := coreauth.NewManager(nil, nil, nil)
	g.manager = manager
	manager.SetConfig(cfg)
	manager.RegisterExecutor(runtimeexecutor.NewCodexAutoExecutor(cfg))
	authID := "effort-" + strings.NewReplacer("/", "-", " ", "-", "=", "-").Replace(t.Name())
	effortAccount(t, manager, authID, server.URL+"/v1", websockets, opts.siwc, "")
	first := &registry.ModelInfo{
		ID:                         g.model,
		Object:                     "model",
		OwnedBy:                    "openai",
		Type:                       "openai",
		Thinking:                   &registry.ThinkingSupport{Levels: []string{"minimal", "low", "medium", "high", "xhigh"}},
		SupportConfigurationUpdate: opts.updates,
	}
	second := *first
	second.ID = g.secondModel
	if opts.secondThinkingOff {
		second.Thinking, second.SupportConfigurationUpdate = nil, false
	}
	if len(opts.secondThinkingLevels) > 0 {
		second.Thinking = &registry.ThinkingSupport{Levels: opts.secondThinkingLevels}
	}
	if opts.mixedModels {
		second.SupportConfigurationUpdate = !opts.updates
	}
	models := []*registry.ModelInfo{first}
	if opts.otherAccount {
		name := "b"
		if opts.sameIDs {
			name = "a"
		}
		g.second = &effortUpstream{name: name}
		otherServer := g.second.serve(t)
		otherID := authID + "-b"
		effortAccount(t, manager, otherID, otherServer.URL+"/v1", websockets, opts.siwc, "-b")
		registry.GetGlobalRegistry().RegisterClient(otherID, "codex", []*registry.ModelInfo{&second})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(otherID) })
	} else {
		models = append(models, &second)
	}
	registry.GetGlobalRegistry().RegisterClient(authID, "codex", models)
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(authID) })
	h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
	if opts.afterAuth != "" {
		h.SetPluginHost(&effortAfterAuthHost{prompt: opts.afterAuth})
	}
	router := gin.New()
	router.GET("/v1/responses", h.ResponsesWebsocket)
	router.POST("/v1/responses", h.Responses)
	g.downstream = httptest.NewServer(router)
	t.Cleanup(g.downstream.Close)
	return g
}

// effortClientHeaders are a client's headers: Pi's unless given.
var effortPiHeaders = http.Header{"User-Agent": {"pi/1.0"}, "Originator": {"pi"}}

func (g *effortGateway) dial(t *testing.T, headers ...http.Header) *websocket.Conn {
	t.Helper()
	h := effortPiHeaders
	if len(headers) > 0 {
		h = headers[0]
	}
	conn, resp, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(g.downstream.URL, "http")+"/v1/responses", h)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if errDial != nil {
		t.Fatal(errDial)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// effortAnswer is what the client read for one frame: the answer's id, or the error frame.
type effortAnswer struct {
	id, kind, raw string
}

func (a effortAnswer) refused() bool {
	return a.kind == "error" && strings.Contains(a.raw, `"previous_response_not_found"`)
}

// effortTurn sends one frame and reads until the answer ends or an error frame arrives.
func effortTurn(t *testing.T, conn *websocket.Conn, frame []byte) effortAnswer {
	t.Helper()
	answer, closed := effortTurnOrClosed(t, conn, frame)
	if closed {
		t.Fatalf("the gateway closed the socket: %s", answer.raw)
	}
	return answer
}

// effortTurnOrClosed is effortTurn, where the gateway may close the socket instead of answering.
func effortTurnOrClosed(t *testing.T, conn *websocket.Conn, frame []byte) (effortAnswer, bool) {
	t.Helper()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if errWrite := conn.WriteMessage(websocket.TextMessage, frame); errWrite != nil {
		t.Fatal(errWrite)
	}
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		_, message, errRead := conn.ReadMessage()
		if errRead != nil {
			if websocket.IsUnexpectedCloseError(errRead) || websocket.IsCloseError(errRead, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseInternalServerErr) {
				return effortAnswer{kind: "closed", raw: errRead.Error()}, true
			}
			t.Fatalf("read: %v", errRead)
		}
		kind := ojson.GetBytes(message, "type").String()
		switch kind {
		case "response.completed", "response.incomplete", "response.done", "response.failed", "error":
			return effortAnswer{id: ojson.GetBytes(message, "response.id").String(), kind: kind, raw: string(message)}, false
		}
	}
}

func (g *effortGateway) turnOverSSE(t *testing.T, frame []byte, headers ...http.Header) {
	t.Helper()
	doc := ojson.NewDoc(frame)
	_ = doc.Delete("type")
	_ = doc.Set("stream", true)
	req, errReq := http.NewRequest(http.MethodPost, g.downstream.URL+"/v1/responses", bytes.NewReader(doc.Bytes()))
	if errReq != nil {
		t.Fatal(errReq)
	}
	req.Header.Set("Content-Type", "application/json")
	h := effortPiHeaders
	if len(headers) > 0 {
		h = headers[0]
	}
	for k, v := range h {
		req.Header[k] = v
	}
	resp, errDo := http.DefaultClient.Do(req)
	if errDo != nil {
		t.Fatal(errDo)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("SSE status %d: %s", resp.StatusCode, body)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
	}
}

// effortGot is each request's effort as the upstream got it, with its updates: "low", "medium+high/low", "(none)".
func effortGot(received []effortReceived) []string {
	out := make([]string, len(received))
	for i, r := range received {
		out[i] = r.effort
		if r.effort == "" {
			out[i] = "(none)"
		}
		if len(r.updates) > 0 {
			out[i] += "+" + strings.Join(r.updates, "/")
		}
	}
	return out
}

// effortKinds is the input's shape: each item's kind, an update with its effort.
func effortKinds(body []byte) string {
	var out []string
	for _, item := range ojson.GetBytes(body, "input").Array() {
		kind := item.Get("type").String()
		switch {
		case kind == "configuration_update":
			kind = "update(" + item.Get("reasoning.effort").String() + ")"
		case kind == "" || kind == "message":
			kind = item.Get("role").String()
		}
		out = append(out, kind)
	}
	return strings.Join(out, ",")
}

// effortDigest names what an upstream received in one conversation: each request's transport and bytes.
func effortDigest(received []effortReceived) string {
	h := sha256.New()
	for _, r := range received {
		_, _ = fmt.Fprintf(h, "%t %d\n", r.websocket, len(r.body))
		_, _ = h.Write(r.body)
		_, _ = h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// effortProbe is one response.create: model, parent, request-level effort, an update, and the prompt's text.
func effortProbe(model, parent, effort, update, text string) []byte {
	doc := ojson.NewDocString(`{"type":"response.create","store":false,"prompt_cache_key":"effort-probe","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"a question"}]}]}`)
	_ = doc.Set("model", model)
	if text != "" {
		_ = doc.Set("input.0.content.0.text", text)
	}
	if parent != "" {
		_ = doc.Set("previous_response_id", parent)
	}
	if effort != "" {
		_ = doc.Set("reasoning.effort", effort)
	}
	if update != "" {
		_ = doc.Set("input.-1", map[string]any{"type": "configuration_update", "reasoning": map[string]string{"effort": update}})
	}
	return doc.Bytes()
}

// effortAfterAuthHost is a plugin whose after-auth interceptor adds a medium update to a request whose prompt is
// configured by the test.
type effortAfterAuthHost struct {
	environmentContextRewriteInterceptorHost
	prompt string
}

func (*effortAfterAuthHost) InterceptRequestBeforeAuth(context.Context, pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return pluginapi.RequestInterceptResponse{}
}

func (h *effortAfterAuthHost) InterceptRequestAfterAuth(_ context.Context, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	doc := ojson.NewDoc(req.Body)
	if doc.Get("input.0.content.0.text").String() != h.prompt {
		return pluginapi.RequestInterceptResponse{}
	}
	_ = doc.SetRaw("input.-1", `{"type":"configuration_update","reasoning":{"effort":"medium"}}`)
	return pluginapi.RequestInterceptResponse{Body: doc.Bytes()}
}
