package cliproxy

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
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
	for _, p := range paths {
		if got := reachRetention(t, g.sendBody(p.path, p.body)); got != "" {
			t.Fatalf("%s: with no rule the wire carries a retention %q", p.name, got)
		}
	}
	for _, protocol := range table {
		g.rules(reachRule("override", reachModel("*", protocol), reachRetention24h))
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

// The executors' source, read: every call that applies payload rules (an exported function of the payload helpers
// that reaches their rule application) made by code a listed kind's executor reaches (its methods, and the package's
// functions and its own methods they call, transitively by name) passes a protocol resolved from the source (a literal,
// a translator format made from a literal in the same function, the executor's literal identifier), and every such
// protocol is in the kind's set; the kind's set is no larger than what its code passes; and that code names no other
// executor (a type or a constructor): no delegation. Fails when an executor of a listed kind gains a call with another
// protocol, one whose protocol cannot be read, or another executor.
func TestProvimuxListedKindsApplyPayloadRulesOnlyWithTheirProtocols(t *testing.T) {
	const dir = "../../internal/runtime/executor"
	parse := func(dir string) []*ast.File {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var files []*ast.File
		fset := token.NewFileSet()
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, errParse := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
			if errParse != nil {
				t.Fatal(errParse)
			}
			files = append(files, file)
		}
		return files
	}
	calledNames := func(body ast.Node) []string {
		var names []string
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, okID := call.Fun.(*ast.Ident); okID {
					names = append(names, id.Name)
				}
			}
			return true
		})
		return names
	}

	// The payload helpers: the exported functions that reach the rule application, and where each takes the protocol.
	helpers := map[string]*ast.FuncDecl{}
	for _, file := range parse(filepath.Join(dir, "helps")) {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				helpers[fn.Name.Name] = fn
			}
		}
	}
	reaches := map[string]bool{"applyPayloadConfigWithTrackedPathsForExecutorAndAuthDoc": true}
	for changed := true; changed; {
		changed = false
		for name, fn := range helpers {
			if reaches[name] {
				continue
			}
			for _, called := range calledNames(fn.Body) {
				if reaches[called] {
					reaches[name], changed = true, true
					break
				}
			}
		}
	}
	protocolArg := map[string]int{}
	for name := range reaches {
		if !ast.IsExported(name) {
			continue
		}
		index, at := -1, 0
		for _, field := range helpers[name].Type.Params.List {
			for _, param := range field.Names {
				if param.Name == "protocol" {
					index = at
				}
				at++
			}
		}
		if index < 0 {
			t.Fatalf("helps.%s applies payload rules and takes no parameter named protocol", name)
		}
		protocolArg[name] = index
	}
	if len(protocolArg) < 5 {
		t.Fatalf("fixture: payload helpers found %v", protocolArg)
	}

	// The executors' package: its functions, its methods by receiver type, its executor types.
	funcs := map[string]*ast.FuncDecl{}
	methods := map[string]map[string]*ast.FuncDecl{}
	typeDecls := map[string]*ast.TypeSpec{}
	for _, file := range parse(dir) {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				if d.Recv == nil {
					funcs[d.Name.Name] = d
					continue
				}
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					if methods[id.Name] == nil {
						methods[id.Name] = map[string]*ast.FuncDecl{}
					}
					methods[id.Name][d.Name.Name] = d
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && strings.HasSuffix(ts.Name.Name, "Executor") {
						typeDecls[ts.Name.Name] = ts
					}
				}
			}
		}
	}
	kinds := map[string][]string{
		"claude":               {"ClaudeExecutor"},
		"codex":                {"CodexAutoExecutor", "CodexExecutor", "CodexWebsocketsExecutor"},
		"openai-compatibility": {"OpenAICompatExecutor"},
		"meta":                 {"MetaExecutor"},
	}
	if len(kinds) != len(provimuxPayloadProtocols) {
		t.Fatalf("the walk covers %v, provimuxPayloadProtocols lists %v", kinds, provimuxPayloadProtocols)
	}
	for kind, own := range kinds {
		for _, typeName := range own {
			if typeDecls[typeName] == nil || len(methods[typeName]) == 0 {
				t.Fatalf("%s: no executor type %s with methods", kind, typeName)
			}
		}
		// Literal identifiers of the kind's executors, for e.Identifier() passed as the protocol.
		identifiers := map[string]bool{}
		for _, typeName := range own {
			if fn := methods[typeName]["Identifier"]; fn != nil && len(fn.Body.List) == 1 {
				if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					if lit, okLit := ret.Results[0].(*ast.BasicLit); okLit {
						value, _ := strconv.Unquote(lit.Value)
						identifiers[value] = true
					}
				}
			}
		}
		// The functions the kind's executors reach, by name.
		type visit struct {
			fn   *ast.FuncDecl
			name string
		}
		var queue []visit
		seen := map[*ast.FuncDecl]bool{}
		push := func(fn *ast.FuncDecl, name string) {
			if fn != nil && !seen[fn] {
				seen[fn] = true
				queue = append(queue, visit{fn, name})
			}
		}
		for _, typeName := range own {
			for name, fn := range methods[typeName] {
				push(fn, typeName+"."+name)
			}
		}
		passed := map[string]bool{}
		calls := 0
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			resolve := func(arg ast.Expr) []string {
				switch a := arg.(type) {
				case *ast.BasicLit:
					value, _ := strconv.Unquote(a.Value)
					return []string{value}
				case *ast.CallExpr:
					sel, ok := a.Fun.(*ast.SelectorExpr)
					if !ok || len(a.Args) != 0 {
						return nil
					}
					if sel.Sel.Name == "Identifier" && len(identifiers) == 1 {
						for value := range identifiers {
							return []string{value}
						}
					}
					variable, okVar := sel.X.(*ast.Ident)
					if sel.Sel.Name != "String" || !okVar {
						return nil
					}
					// The translator formats assigned to the variable in this function, each from a literal.
					var values []string
					unreadable := false
					ast.Inspect(v.fn.Body, func(n ast.Node) bool {
						assign, okAssign := n.(*ast.AssignStmt)
						if !okAssign {
							return true
						}
						for i, lhs := range assign.Lhs {
							if id, okID := lhs.(*ast.Ident); !okID || id.Name != variable.Name {
								continue
							}
							if len(assign.Rhs) != len(assign.Lhs) {
								unreadable = true
								continue
							}
							call, okCall := assign.Rhs[i].(*ast.CallExpr)
							if !okCall || len(call.Args) != 1 {
								unreadable = true
								continue
							}
							fun, okFun := call.Fun.(*ast.SelectorExpr)
							lit, okLit := call.Args[0].(*ast.BasicLit)
							if !okFun || !okLit || fun.Sel.Name != "FromString" {
								unreadable = true
								continue
							}
							value, _ := strconv.Unquote(lit.Value)
							values = append(values, value)
						}
						return true
					})
					if unreadable {
						return nil
					}
					return values
				}
				return nil
			}
			ast.Inspect(v.fn, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.Ident:
					if _, isExecutor := typeDecls[node.Name]; isExecutor && !slices.Contains(own, node.Name) {
						t.Errorf("%s: %s names the executor %s (a delegation)", kind, v.name, node.Name)
					}
					if strings.HasPrefix(node.Name, "New") && strings.HasSuffix(node.Name, "Executor") && !slices.Contains(own, strings.TrimPrefix(node.Name, "New")) {
						t.Errorf("%s: %s names the constructor %s (a delegation)", kind, v.name, node.Name)
					}
				case *ast.CallExpr:
					switch fun := node.Fun.(type) {
					case *ast.Ident:
						push(funcs[fun.Name], fun.Name)
					case *ast.SelectorExpr:
						if pkg, okPkg := fun.X.(*ast.Ident); okPkg && pkg.Name == "helps" {
							index, applies := protocolArg[fun.Sel.Name]
							if !applies {
								return true
							}
							calls++
							if index >= len(node.Args) {
								t.Errorf("%s: %s calls helps.%s without its protocol", kind, v.name, fun.Sel.Name)
								return true
							}
							values := resolve(node.Args[index])
							if len(values) == 0 {
								t.Errorf("%s: %s calls helps.%s with a protocol the source does not tell: %T", kind, v.name, fun.Sel.Name, node.Args[index])
							}
							for _, value := range values {
								passed[value] = true
								if !slices.Contains(provimuxPayloadProtocols[kind], value) {
									t.Errorf("%s: %s calls helps.%s with the protocol %q, not in %v", kind, v.name, fun.Sel.Name, value, provimuxPayloadProtocols[kind])
								}
							}
							return true
						}
						for _, typeName := range own {
							push(methods[typeName][fun.Sel.Name], typeName+"."+fun.Sel.Name)
						}
					}
				}
				return true
			})
		}
		// Each type declaration of the kind names no other executor (an embedded one, a field).
		for _, typeName := range own {
			ast.Inspect(typeDecls[typeName].Type, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if _, isExecutor := typeDecls[id.Name]; isExecutor && !slices.Contains(own, id.Name) {
						t.Errorf("%s: the type %s holds the executor %s (a delegation)", kind, typeName, id.Name)
					}
				}
				return true
			})
		}
		if calls == 0 {
			t.Errorf("%s: no call that applies payload rules found", kind)
		}
		for _, protocol := range provimuxPayloadProtocols[kind] {
			if !passed[protocol] {
				t.Errorf("%s: %q is in its set, and its code passes %v", kind, protocol, passed)
			}
		}
		t.Logf("%s: %d calls, protocols %v", kind, calls, passed)
	}
}

// What the gateway reads of an executor's configuration is the configuration it was built with, for every built-in
// executor; a Claude executor rebound with another configuration holds that one.
func TestProvimuxExecutorConfigsAreTheirs(t *testing.T) {
	cfg, other := &internalconfig.Config{}, &internalconfig.Config{}
	for name, exec := range map[string]coreauth.ProviderExecutor{
		"claude":               executor.NewClaudeExecutor(cfg),
		"codex":                executor.NewCodexAutoExecutor(cfg),
		"openai-compatibility": executor.NewOpenAICompatExecutor("provimux-test", cfg),
		"meta":                 executor.NewMetaExecutor(cfg),
		"kimi":                 executor.NewKimiExecutor(cfg),
		"gemini":               executor.NewGeminiExecutor(cfg),
		"gemini-interactions":  executor.NewGeminiInteractionsExecutor(cfg),
		"vertex":               executor.NewGeminiVertexExecutor(cfg),
		"xai":                  executor.NewXAIAutoExecutor(cfg),
		"copilot":              executor.NewCopilotExecutor(cfg),
		"devin":                executor.NewDevinExecutor(cfg),
		"antigravity":          executor.NewAntigravityExecutor(cfg),
	} {
		if got := provimuxExecutorConfigs(exec); len(got) != 1 || got[0] != cfg {
			t.Errorf("%s: read %v, built with %p", name, got, cfg)
		}
	}
	if got := provimuxExecutorConfigs(executor.NewClaudeExecutor(cfg).WithConfig(other)); len(got) != 1 || got[0] != other {
		t.Errorf("a rebound Claude executor: read %v, rebound with %p", got, other)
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

// The review's seven findings, each sent: the row states null, and the request that leaves carries the rule's change.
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
	t.Run("6 an explicitly listed auto resolving to another upstream", func(t *testing.T) {
		cfg := strings.Replace(reviewRouter, "alias: review-public", "alias: aaa-review\n        - name: zz-unused\n          alias: auto", 1) + "models:\n  answered-by: true\n"
		g := newReachHarness(t, cfg)
		g.rules(reachRule("override", reachModel("lab/native", "openai"), reachRetention24h))
		if got := g.listed("auto"); got != "null" {
			t.Fatalf("adds %s", got)
		}
		if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody("auto", false, "")); got != "24h" {
			t.Fatalf("the wire carries %q", got)
		}
	})
	t.Run("7 a list read between the commit and the executors' replacement", TestProvimuxAddsReachHoldsThroughAPausedReload)
}

// A reload paused between the configuration's commit and the executors' replacement (the review's probe): the list
// states a value only where the committed configuration and the one the serving executor still holds both give it.
// A rule that goes away: null during the pause, while the old executor still sends the 24h; {} after, and no 24h. A
// rule that arrives: null during the pause (the old executor does not send it yet) and after, when it does.
func TestProvimuxAddsReachHoldsThroughAPausedReload(t *testing.T) {
	const row = "review-public"
	rule := reachRule("override", reachModel(row, "openai"), reachRetention24h)
	for _, c := range []struct {
		name                      string
		before, after             string
		pausedWire, afterWire     string
		pausedListed, afterListed string
	}{
		{"a rule that goes away", rule, "", "24h", "", "null", "{}"},
		{"a rule that arrives", "", rule, "", "24h", "null", "null"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newReachHarness(t, reviewRouter+"models:\n  answered-by: true\n")
			g.rules(c.before)
			next := g.service.currentConfig().CloneForRuntime()
			next.Payload = reachParse(t, c.after)
			committed, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			g.service.updateServerClientsContextFn = func(ctx context.Context, cfg *config.Config) bool {
				ok := g.service.server.UpdateClientsContext(ctx, cfg)
				close(committed)
				<-release
				return ok
			}
			go func() { defer close(done); g.service.applyWatcherConfigUpdate(next) }()
			var once sync.Once
			resume := func() { once.Do(func() { close(release) }); <-done }
			defer resume()
			select {
			case <-committed:
			case <-time.After(5 * time.Second):
				t.Fatal("the reload did not reach the pause")
			}
			if got := g.listed(row); got != c.pausedListed {
				t.Fatalf("during the pause: adds %s, want %s", got, c.pausedListed)
			}
			if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody(row, false, "")); got != c.pausedWire {
				t.Fatalf("during the pause: the wire carries %q, want %q", got, c.pausedWire)
			}
			resume()
			g.service.updateServerClientsContextFn = nil
			if got := g.listed(row); got != c.afterListed {
				t.Fatalf("after the reload: adds %s, want %s", got, c.afterListed)
			}
			if got := reachRetentionOf(t, g, "/v1/chat/completions", chatBody(row, false, "")); got != c.afterWire {
				t.Fatalf("after the reload: the wire carries %q, want %q", got, c.afterWire)
			}
		})
	}
}
