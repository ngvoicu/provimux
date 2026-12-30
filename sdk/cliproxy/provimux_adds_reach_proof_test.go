package cliproxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: the proofs behind provimuxPayloadProtocols, the review's seven findings as regressions, and a reload
// paused between the commit and the executors' replacement.

// reachPath is one request path of a listed kind: the account's model, the gateway path and body, and the protocol its
// executor passes to the payload rules there.
type reachPath struct {
	kind, name, model, path, body, protocol string
}

// reachProofConfig is reachConfig with an image model name behind the Codex key, whose image request the Codex
// executor sends as a hosted image's turn (gpt-5.4-mini), and an image model on OpenRouter.
func reachProofConfig() string {
	cfg := strings.Replace(reachConfig(), "          alias: provimux-test-codex-key\n",
		"          alias: provimux-test-codex-key\n        - name: image-backend\n          alias: grok-imagine-image\n", 1)
	return strings.Replace(cfg, "          alias: provimux-test-router\n",
		"          alias: provimux-test-router\n        - name: provimux-test-lab/provimux-test-picture\n          alias: provimux-test-router-image\n          image: true\n", 1)
}

// v8.1.33 requires image capability on a non-native Codex alias. Declare it on
// the fixture's registered model after each reload, keeping the hosted image path.
func registerHostedImageAlias(t *testing.T, g *reachGateway) {
	t.Helper()
	catalog := registry.GetGlobalRegistry()
	for _, auth := range g.service.coreManager.List() {
		if auth.Provider != "codex" {
			continue
		}
		models := catalog.GetModelsForClient(auth.ID)
		for _, model := range models {
			if model.ID == "grok-imagine-image" {
				model.Type = registry.OpenAIImageModelType
				catalog.RegisterClient(auth.ID, auth.Provider, models)
				return
			}
		}
	}
	t.Fatal("missing hosted image alias")
}

// Every request path of every listed kind that applies payload rules and reaches the wire, proven: a rule for every
// model on the path's protocol puts the 24h on the request, a rule on each other protocol of the table leaves it
// without. The protocols proven per kind are exactly provimuxPayloadProtocols' (a token count of a Codex or OpenAI-
// compatible account is counted locally and never sent: TestProvimuxListedKindsApplyPayloadRulesOnlyWithTheirProtocols
// reads its protocol from the source; a WebSocket turn: TestProvimuxAddsCodexWebSocketProtocol).
func TestProvimuxAddsProtocolSetsOnTheWire(t *testing.T) {
	g := newReachHarness(t, reachProofConfig())
	logins := sentLogins(t, g.sentHarness)
	far := sentFar()
	muse := g.register(&coreauth.Auth{ID: "provimux-test-meta-muse.json", FileName: "provimux-test-meta-muse.json", Provider: "meta", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/provimux-test-meta-muse.json"},
		Metadata:   map[string]any{"type": "meta", "api_key": "provimux-test-meta-muse-token", "expired": far}}, "muse-provimux-test")
	images := g.register(&coreauth.Auth{ID: "provimux-test-codex-images.json", FileName: "provimux-test-codex-images.json", Provider: "codex", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/provimux-test-codex-images.json"},
		Metadata:   map[string]any{"type": "codex", "access_token": "provimux-test-codex-images-token", "account_id": "provimux-test-images", "plan_type": "plus", "expired": far}}, "gpt-image-2")
	g.logins = map[string]*coreauth.Auth{"provimux-test-claude-login": logins["claude"], "provimux-test-codex-login": logins["codex"], "muse-provimux-test": muse, "gpt-image-2": images}
	stream := func(body string) string { return strings.Replace(body, "{", `{"stream":true,`, 1) }
	paths := []reachPath{
		{"claude", "a Claude login's turn", "provimux-test-claude-login", "/v1/messages", reachBody("provimux-test-claude-login", "/v1/messages"), "claude"},
		{"claude", "an Anthropic key's turn", "provimux-test-claude-key", "/v1/messages", reachBody("provimux-test-claude-key", "/v1/messages"), "claude"},
		{"claude", "an Anthropic key's turn, streamed", "provimux-test-claude-key", "/v1/messages", stream(reachBody("provimux-test-claude-key", "/v1/messages")), "claude"},
		{"claude", "an Anthropic key's turn in OpenAI's format", "provimux-test-claude-key", "/v1/chat/completions", reachBody("provimux-test-claude-key", "/v1/chat/completions"), "claude"},
		{"claude", "an Anthropic key's token count", "provimux-test-claude-key", "/v1/messages/count_tokens", reachBody("provimux-test-claude-key", "/v1/messages"), "claude"},
		{"codex", "a Codex login's turn", "provimux-test-codex-login", "/v1/responses", reachBody("provimux-test-codex-login", "/v1/responses"), "codex"},
		{"codex", "a Codex login's turn, streamed", "provimux-test-codex-login", "/v1/responses", stream(reachBody("provimux-test-codex-login", "/v1/responses")), "codex"},
		{"codex", "a Codex login's turn in OpenAI's chat format", "provimux-test-codex-login", "/v1/chat/completions", reachBody("provimux-test-codex-login", "/v1/chat/completions"), "codex"},
		{"codex", "a Codex login's image request", "gpt-image-2", "/v1/images/generations", reachBody("gpt-image-2", "/v1/images/generations"), "openai"},
		{"codex", "an OpenAI key's turn", "provimux-test-codex-key", "/v1/responses", reachBody("provimux-test-codex-key", "/v1/responses"), "codex"},
		{"codex", "an OpenAI key's compaction", "provimux-test-codex-key", "/v1/responses/compact", reachBody("provimux-test-codex-key", "/v1/responses"), "openai-response"},
		{"codex", "an OpenAI key's hosted image", "grok-imagine-image", "/v1/images/generations", reachBody("grok-imagine-image", "/v1/images/generations"), "codex"},
		{"openai-compatibility", "OpenRouter's turn", "provimux-test-router", "/v1/chat/completions", reachBody("provimux-test-router", "/v1/chat/completions"), "openai"},
		{"openai-compatibility", "OpenRouter's turn, streamed", "provimux-test-router", "/v1/chat/completions", chatBody("provimux-test-router", true, ""), "openai"},
		{"openai-compatibility", "OpenRouter's turn in the Responses format", "provimux-test-router", "/v1/responses", reachBody("provimux-test-router", "/v1/responses"), "openai"},
		{"openai-compatibility", "OpenRouter's compaction", "provimux-test-router", "/v1/responses/compact", reachBody("provimux-test-router", "/v1/responses"), "openai-response"},
		{"openai-compatibility", "OpenRouter's image request", "provimux-test-router-image", "/v1/images/generations", reachBody("provimux-test-router-image", "/v1/images/generations"), "openai"},
		{"meta", "a Meta login's turn", "muse-provimux-test", "/v1/responses", reachBody("muse-provimux-test", "/v1/responses"), "meta"},
		{"meta", "a Meta login's turn in OpenAI's chat format", "muse-provimux-test", "/v1/chat/completions", reachBody("muse-provimux-test", "/v1/chat/completions"), "meta"},
		{"meta", "a Meta login's turn, streamed", "muse-provimux-test", "/v1/chat/completions", chatBody("muse-provimux-test", true, ""), "meta"},
		{"meta", "a Meta key's turn", "provimux-test-meta-key", "/v1/responses", reachBody("provimux-test-meta-key", "/v1/responses"), "meta"},
	}
	table := []string{"claude", "codex", "openai-response", "openai", "meta"}
	g.rules("")
	registerHostedImageAlias(t, g)
	for _, p := range paths {
		if got := reachRetention(t, g.sendBody(p.path, p.body)); got != "" {
			t.Fatalf("%s: with no rule the wire carries a retention %q", p.name, got)
		}
	}
	for _, protocol := range table {
		g.rules(reachRule("override", reachModel("*", protocol), reachRetention24h))
		registerHostedImageAlias(t, g)
		for _, p := range paths {
			got := reachRetention(t, g.sendBody(p.path, p.body))
			if want := p.protocol == protocol; (got == "24h") != want {
				t.Errorf("%s (%s): a rule on %q: the wire carries %q, the path passes %q", p.name, p.kind, protocol, got, p.protocol)
			}
		}
	}
	proven := map[string][]string{}
	for _, p := range paths {
		if !slices.Contains(proven[p.kind], p.protocol) {
			proven[p.kind] = append(proven[p.kind], p.protocol)
		}
	}
	for kind, set := range provimuxPayloadProtocols {
		got, want := slices.Clone(proven[kind]), slices.Clone(set)
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the paths prove %v, provimuxPayloadProtocols says %v", kind, got, want)
		}
	}
	if len(proven) != len(provimuxPayloadProtocols) {
		t.Errorf("kinds proven %v, listed %v", proven, provimuxPayloadProtocols)
	}
}

// A Codex WebSocket turn passes "codex" (the WebSocket executor is the Codex kind's): a rule on it puts the 24h on the
// frame, a rule on each other protocol of the table leaves it without. Built on the review's probe.
func TestProvimuxAddsCodexWebSocketProtocol(t *testing.T) {
	logs, errLogs := os.MkdirTemp("", "provimux-test-ws-logs-")
	if errLogs != nil {
		t.Fatal(errLogs)
	}
	t.Cleanup(func() { _ = os.RemoveAll(logs) })
	t.Setenv("WRITABLE_PATH", logs)
	g := newReachHarness(t, "models:\n  answered-by: true\n")
	useAnsweredBook(t, newSentClock())
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var mu sync.Mutex
	var frames []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			_, message, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			model := ojson.GetBytes(message, "model").String()
			mu.Lock()
			frames = append(frames, ojson.GetBytes(message, "prompt_cache_retention").String())
			mu.Unlock()
			for _, event := range []string{
				fmt.Sprintf(`{"type":"response.created","response":{"id":"resp_provimux_ws","object":"response","created_at":1,"status":"in_progress","model":%q,"output":[]}}`, model),
				fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_provimux_ws","object":"response","created_at":1,"status":"completed","model":%q,"output":[{"id":"msg_ws","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"provimux-test-answer","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`, model),
			} {
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(event)); errWrite != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(upstream.Close)
	login := g.register(&coreauth.Auth{ID: "provimux-test-codex-ws.json", FileName: "provimux-test-codex-ws.json", Provider: "codex", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "websockets": "true", "base_url": upstream.URL + "/backend-api/codex", "path": "/provimux-test/auths/provimux-test-codex-ws.json"},
		Metadata:   map[string]any{"type": "codex", "access_token": "provimux-test-ws-token", "account_id": "provimux-test-ws", "expired": sentFar()}}, "provimux-test-codex-ws")
	g.logins = map[string]*coreauth.Auth{"provimux-test-codex-ws": login}
	turn := func() string {
		t.Helper()
		mu.Lock()
		frames = nil
		mu.Unlock()
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(g.server.URL, "http")+"/v1/responses", http.Header{"Authorization": {"Bearer " + sentClientKey}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"provimux-test-codex-ws","input":[{"type":"message","role":"user","content":"provimux-test question"}]}`)); errWrite != nil {
			t.Fatal(errWrite)
		}
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		for {
			_, message, errRead := conn.ReadMessage()
			if errRead != nil {
				t.Fatalf("the WebSocket turn: %v", errRead)
			}
			if kind := ojson.GetBytes(message, "type").String(); kind == "response.completed" {
				break
			} else if kind == "error" {
				t.Fatalf("the WebSocket turn: %s", message)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(frames) != 1 {
			t.Fatalf("frames upstream: %v", frames)
		}
		return frames[0]
	}
	for _, protocol := range []string{"claude", "codex", "openai-response", "openai", "meta"} {
		g.rules(reachRule("override", reachModel("*", protocol), reachRetention24h))
		if got := turn(); (got == "24h") != (protocol == "codex") {
			t.Errorf("a rule on %q: the frame carries %q", protocol, got)
		}
		if got := g.listed("provimux-test-codex-ws"); got != map[bool]string{true: "null", false: "{}"}[slices.Contains(reachSets["codex"], protocol)] {
			t.Errorf("a rule on %q: adds %s", protocol, got)
		}
	}
}

// reachRetentionOf sends body to path on g and returns the retention of the last request that left, and the status.
func reachRetentionOf(t *testing.T, g *reachGateway, path, body string) string {
	t.Helper()
	g.wire = nil
	answer := g.post(path, body, nil)
	if answer.status != http.StatusOK || len(g.wire) == 0 {
		t.Fatalf("%s %s: HTTP %d, sent %d: %s", path, body, answer.status, len(g.wire), answer.body)
	}
	return reachRetention(t, g.wire[len(g.wire)-1].body)
}

// The review's findings 1 to 6, each sent: the row states null, and the request that leaves carries the rule's change.
// (Finding 7, a list read during a reload, is the documented limit: a statement is as fresh as the list it was read
// from. TestProvimuxAddsReachAfterAReload covers a reload once completed.)
func TestProvimuxAddsReachReviewFindings(t *testing.T) {
	t.Run("1 a space before a thinking suffix, Codex", func(t *testing.T) {
		g := newReachGateway(t)
		g.rules(reachRule("override", reachModel("provimux-test-codex-key (high)", "codex"), reachRetention24h))
		if got := g.listed("provimux-test-codex-key"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if got := reachRetentionOf(t, g, "/v1/responses", reachBody("provimux-test-codex-key (high)", "/v1/responses")); got != "24h" {
			t.Fatalf("the wire carries %q", got)
		}
	})
	t.Run("1 a space before a thinking suffix, Claude", func(t *testing.T) {
		g := newReachGateway(t)
		const asked = "provimux-test-claude-login (high)"
		before := creditsBreakpoints(t, g.send(asked, "/v1/messages"))
		g.rules(reachRule("filter", reachModel(asked, "claude"), "params:\n          - ':system.1.cache_control.ttl'\n          - ':messages.0.content.1.cache_control.ttl'\n"))
		if got := g.listed("provimux-test-claude-login"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if after := creditsBreakpoints(t, g.send(asked, "/v1/messages")); fmt.Sprint(before) == fmt.Sprint(after) {
			t.Fatalf("the rule left the breakpoints %v", after)
		}
	})
	vertex := strings.Replace(sentMatrixConfig, "https://aiplatform.googleapis.com", "https://openrouter.ai/api/v1", 1)
	vertex = strings.Replace(vertex, "name: provimux-test-vertex-sent", "name: publishers/acme/models/vertex-native\n          openapi: true", 1) + "models:\n  answered-by: true\n"
	for _, c := range []struct{ name, pattern, protocol string }{
		{"2 a Vertex alias delegated to the OpenAI-compatible executor, on protocol openai", "*", "openai"},
		{"3 the same, by the name Vertex normalises to", "acme/vertex-native", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newReachHarness(t, vertex)
			g.rules(reachRule("override", reachModel(c.pattern, c.protocol), reachRetention24h))
			if got := g.listed("provimux-test-vertex-key"); got != "null" {
				t.Fatalf("adds %s", got)
			}
			if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody("provimux-test-vertex-key", false, "")); got != "24h" {
				t.Fatalf("the wire carries %q", got)
			}
		})
	}
	t.Run("4 Codex hosted images: the executor chooses gpt-5.4-mini", func(t *testing.T) {
		cfg := strings.ReplaceAll(sentMatrixConfig, "provimux-test-codex-sent", "image-backend")
		cfg = strings.ReplaceAll(cfg, "alias: provimux-test-codex-key", "alias: grok-imagine-image") + "models:\n  answered-by: true\n"
		g := newReachHarness(t, cfg)
		g.rules(reachRule("override", reachModel("gpt-5.4-mini", "codex"), reachRetention24h))
		registerHostedImageAlias(t, g)
		if got := g.listed("grok-imagine-image"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if got := reachRetentionOf(t, g, "/v1/images/generations", reachBody("grok-imagine-image", "/v1/images/generations")); got != "24h" {
			t.Fatalf("the wire carries %q", got)
		}
	})
	t.Run("5 xAI images: the unprefixed model in the body", func(t *testing.T) {
		cfg := strings.ReplaceAll(sentMatrixConfig, "provimux-test-xai-sent", "image-backend")
		cfg = strings.ReplaceAll(cfg, "alias: provimux-test-xai-key", "alias: acme/grok-imagine-image") + "models:\n  answered-by: true\n"
		g := newReachHarness(t, cfg)
		g.rules(reachRule("override", reachModel("grok-imagine-image", "openai"), reachRetention24h))
		if got := g.listed("acme/grok-imagine-image"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if got := reachRetentionOf(t, g, "/v1/images/generations", reachBody("acme/grok-imagine-image", "/v1/images/generations")); got != "24h" {
			t.Fatalf("the wire carries %q", got)
		}
	})
	t.Run("6 an explicitly listed auto resolves to its own upstream from 8.1.17; unlisted auto resolves to the first model", func(t *testing.T) {
		cfg := strings.Replace(reviewRouter, "alias: review-public", "alias: aaa-review\n        - name: zz-unused\n          alias: auto", 1) + "models:\n  answered-by: true\n"
		g := newReachHarness(t, cfg)
		g.rules(reachRule("override", reachModel("lab/native", "openai"), reachRetention24h))
		if got := g.listed("auto"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody("auto", false, "")); got != "" {
			t.Fatalf("explicit auto with rule on lab/native: the wire carries %q", got)
		}
		if got := ojson.Get(g.wire[len(g.wire)-1].body, "model").String(); got != "zz-unused" {
			t.Fatalf("explicit auto sent model %q, want zz-unused", got)
		}
		g.rules(reachRule("override", reachModel("zz-unused", "openai"), reachRetention24h))
		if got := g.listed("auto"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody("auto", false, "")); got != "24h" {
			t.Fatalf("explicit auto with rule on zz-unused: the wire carries %q", got)
		}
		unlisted := strings.Replace(reviewRouter, "alias: review-public", "alias: aaa-review", 1) + "models:\n  answered-by: true\n"
		g2 := newReachHarness(t, unlisted)
		g2.rules(reachRule("override", reachModel("lab/native", "openai"), reachRetention24h))
		if got := g2.listed("aaa-review"); got != "null" {
			t.Fatalf("unlisted auto target adds %s", got)
		}
		if got := reachRetentionOf(t, g2, "/v1/chat/completions", chatBody("auto", false, "")); got != "24h" {
			t.Fatalf("unlisted auto: the wire carries %q", got)
		}
	})
}

// A reload, once completed, both ways: a rule that goes away leaves {} and a request without the 24h; a rule that
// arrives leaves null and a request with it. Nothing is asserted of the instant between the configuration's commit
// and the executors' replacement (a statement is as fresh as the list it was read from).
func TestProvimuxAddsReachAfterAReload(t *testing.T) {
	const row = "review-public"
	rule := reachRule("override", reachModel(row, "openai"), reachRetention24h)
	for _, c := range []struct {
		name, before, after, listed, wire string
	}{
		{"a rule that goes away", rule, "", "{}", ""},
		{"a rule that arrives", "", rule, "null", "24h"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newReachHarness(t, reviewRouter+"models:\n  answered-by: true\n")
			g.rules(c.before)
			want := map[bool]string{true: "null", false: "{}"}[c.before != ""]
			if got := g.listed(row); got != want {
				t.Fatalf("before the reload: adds %s, want %s", got, want)
			}
			g.rules(c.after)
			if got := g.listed(row); got != c.listed {
				t.Fatalf("after the reload: adds %s, want %s", got, c.listed)
			}
			if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody(row, false, "")); got != c.wire {
				t.Fatalf("after the reload: the wire carries %q, want %q", got, c.wire)
			}
		})
	}
}

// The review's concurrent probe: lists read, over and over, while an account's first request runs (Antigravity with
// one sensitive word configured, whose executor builds its matcher on that request). Under -race it must be clean:
// the statement reads the committed configuration, never an executor's fields.
func TestProvimuxAddsListDuringAFirstRequest(t *testing.T) {
	g := newReachHarness(t, "models:\n  answered-by: true\n")
	cfg := g.service.currentConfig().CloneForRuntime()
	cfg.Antigravity.SensitiveWords = []string{"provimux-test-term"}
	g.service.applyWatcherConfigUpdate(cfg)
	if words := g.service.currentConfig().Antigravity.SensitiveWords; len(words) != 1 {
		t.Fatalf("fixture: sensitive words %v", words)
	}
	logins := sentLogins(t, g.sentHarness)
	const name = "provimux-test-antigravity"
	manager := g.service.coreManager
	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { // the statement, as tightly as it can be read
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = manager.ProvimuxAdds(logins["antigravity"], name)
			}
		}
	}()
	go func() { // and the list over HTTP
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			request, _ := http.NewRequest(http.MethodGet, g.server.URL+"/v1/models?include=entries", nil)
			request.Header.Set("Authorization", "Bearer "+sentClientKey)
			if response, err := g.server.Client().Do(request); err == nil {
				_ = response.Body.Close()
			}
		}
	}()
	answer := g.post("/v1/chat/completions", chatBody(name, false, ""), nil)
	close(stop)
	readers.Wait()
	if answer.status != http.StatusOK || len(g.wire) == 0 {
		t.Fatalf("the first request: HTTP %d, sent %d: %s", answer.status, len(g.wire), answer.body)
	}
	if got := g.listed(name); got != "{}" {
		t.Fatalf("adds %s with no payload rule", got)
	}
}
