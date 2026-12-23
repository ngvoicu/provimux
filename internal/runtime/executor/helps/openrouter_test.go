package helps

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const testOpenRouterBaseURL = "https://openrouter.ai/api/v1"

func openRouterCacheControlTestDoc(payload, baseURL string, claudeSource bool, original string) []byte {
	doc := ojson.NewDoc([]byte(payload))
	ApplyOpenRouterCacheControlDoc(doc, baseURL, claudeSource, []byte(original))
	return doc.Bytes()
}

func TestOpenRouterCacheControlMarksSystemAndLatestTurn(t *testing.T) {
	out := openRouterCacheControlTestDoc(`{"messages":[
		{"role":"system","content":"You are \"helpful\"."},
		{"role":"user","content":"first"},
		{"role":"assistant","content":"ok","tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"file contents"}]}`, testOpenRouterBaseURL, false, "")

	if got := ojson.GetBytes(out, "messages.0.content.0.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("system not marked: %s", out)
	}
	if got := ojson.GetBytes(out, "messages.0.content.0.text").String(); got != `You are "helpful".` {
		t.Fatalf("system text lost or mangled: %s", out)
	}
	if got := ojson.GetBytes(out, "messages.0.content.0.type").String(); got != "text" || len(ojson.GetBytes(out, "messages.0.content").Array()) != 1 {
		t.Fatalf("string content must become one text part: %s", out)
	}
	if ojson.GetBytes(out, "messages.1.content.0.cache_control").Exists() || ojson.GetBytes(out, "messages.1.content").Type != ojson.String {
		t.Fatalf("earlier user message changed: %s", out)
	}
	if got := ojson.GetBytes(out, "messages.3.content.0.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("latest tool message not marked: %s", out)
	}
	if ojson.GetBytes(out, "messages.3.content.0.cache_control.ttl").Exists() {
		t.Fatalf("unexpected ttl without a client request: %s", out)
	}
}

func TestOpenRouterCacheControlMarksLastTextPart(t *testing.T) {
	out := openRouterCacheControlTestDoc(`{"messages":[{"role":"user","content":[
		{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:x"}},{"type":"text","text":"  "}]}]}`, testOpenRouterBaseURL, false, "")
	if !ojson.GetBytes(out, "messages.0.content.1.cache_control").Exists() {
		t.Fatalf("expected the last non-empty part (image) to be marked: %s", out)
	}
	if ojson.GetBytes(out, "messages.0.content.2.cache_control").Exists() || ojson.GetBytes(out, "messages.0.content.0.cache_control").Exists() {
		t.Fatalf("only one part should be marked: %s", out)
	}
}

func TestOpenRouterCacheControlMarksFileParts(t *testing.T) {
	out := openRouterCacheControlTestDoc(`{"messages":[{"role":"user","content":[
		{"type":"text","text":"summarize"},{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,AA=="}}]}]}`, testOpenRouterBaseURL, false, "")
	if got := ojson.GetBytes(out, "messages.0.content.1.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("expected the trailing file part to be marked: %s", out)
	}
	if ojson.GetBytes(out, "messages.0.content.0.cache_control").Exists() {
		t.Fatalf("only the file part should be marked: %s", out)
	}

	fileOnly := openRouterCacheControlTestDoc(`{"messages":[{"role":"user","content":[
		{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,AA=="}}]}]}`, testOpenRouterBaseURL, false, "")
	if !ojson.GetBytes(fileOnly, "messages.0.content.0.cache_control").Exists() {
		t.Fatalf("a file-only turn without a system message needs a breakpoint: %s", fileOnly)
	}
}

func TestOpenRouterCacheControlLeavesRequestsAlone(t *testing.T) {
	plain := `{"messages":[{"role":"user","content":"hi"}]}`
	if out := openRouterCacheControlTestDoc(plain, "https://api.example.com/v1", false, ""); string(out) != plain {
		t.Fatalf("non-OpenRouter provider changed: %s", out)
	}
	if out := openRouterCacheControlTestDoc(plain, "", false, ""); string(out) != plain {
		t.Fatalf("empty base URL changed: %s", out)
	}
	for name, marked := range map[string]string{
		"message part":  `{"messages":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`,
		"tool":          `{"tools":[{"type":"function","function":{"name":"read"},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"hi"}]}`,
		"tool function": `{"tools":[{"type":"function","function":{"name":"read","cache_control":{"type":"ephemeral"}}}],"messages":[{"role":"user","content":"hi"}]}`,
	} {
		if out := openRouterCacheControlTestDoc(marked, testOpenRouterBaseURL, false, ""); string(out) != marked {
			t.Fatalf("request with its own markers on a %s changed: %s", name, out)
		}
	}
	responses := `{"input":[{"role":"user","content":"hi"}]}`
	if out := openRouterCacheControlTestDoc(responses, testOpenRouterBaseURL, false, ""); string(out) != responses {
		t.Fatalf("non chat-completions body changed: %s", out)
	}
}

func TestOpenRouterCacheControlSkipsGoogleModels(t *testing.T) {
	const (
		plain       = `{"model":"MODEL","messages":[{"role":"system","content":"rules"},{"role":"user","content":"hi"}]}`
		clientMarks = `{"model":"MODEL","messages":[{"role":"system","content":"rules"},{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`
		claudeAsks  = `{"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"hi"}]}`
	)
	body := func(template, model string) string { return strings.Replace(template, "MODEL", model, 1) }

	for _, model := range []string{
		"google/gemini-3.1-flash-lite",
		"google/gemini-4-argon",
		"~google/gemini-flash-latest",
		"Google/Gemini-4-Argon",
		"~GOOGLE/gemini-flash-latest",
		"  google/gemini-3.1-flash-lite ",
	} {
		for name, template := range map[string]string{"no markers": plain, "client markers": clientMarks} {
			want := body(template, model)
			if out := openRouterCacheControlTestDoc(want, testOpenRouterBaseURL, false, ""); string(out) != want {
				t.Errorf("%q with %s changed: %s", model, name, out)
			}
		}
		want := body(plain, model)
		if out := openRouterCacheControlTestDoc(want, testOpenRouterBaseURL, true, claudeAsks); string(out) != want {
			t.Errorf("%q from a Claude client changed: %s", model, out)
		}
	}

	for _, model := range []string{
		"anthropic/claude-haiku-5.5",
		"qwen/qwen3.8-flash",
		"openai/gpt-6-luna",
		"googleish/some-model",
	} {
		out := openRouterCacheControlTestDoc(body(plain, model), testOpenRouterBaseURL, false, "")
		for _, path := range []string{"messages.0.content.0.cache_control", "messages.1.content.0.cache_control"} {
			if got := ojson.GetBytes(out, path).Raw; got != openRouterCacheControl {
				t.Errorf("%q: %s = %q, want %s: %s", model, path, got, openRouterCacheControl, out)
			}
		}
	}
}

func TestOpenRouterCacheControlKeepsClaudeOneHourRequest(t *testing.T) {
	claude := `{"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"hi"}]}`
	out := openRouterCacheControlTestDoc(`{"messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"}]}`, testOpenRouterBaseURL, true, claude)
	for _, i := range []string{"0", "1"} {
		if got := ojson.GetBytes(out, "messages."+i+".content.0.cache_control.ttl").String(); got != "1h" {
			t.Fatalf("message %s: ttl = %q, want 1h: %s", i, got, out)
		}
	}
	// a 1h request in another source format is not inferred
	out = openRouterCacheControlTestDoc(`{"messages":[{"role":"user","content":"hi"}]}`, testOpenRouterBaseURL, false, claude)
	if ojson.GetBytes(out, "messages.0.content.0.cache_control.ttl").Exists() {
		t.Fatalf("ttl applied for a non-Claude source: %s", out)
	}
}

func TestClaudeRequestAsksOneHourCache(t *testing.T) {
	for name, payload := range map[string]string{
		"top level": `{"cache_control":{"type":"ephemeral","ttl":"1h"},"messages":[]}`,
		"tool":      `{"tools":[{"name":"t","cache_control":{"type":"ephemeral","ttl":"1H"}}]}`,
		"system":    `{"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`,
		"message":   `{"messages":[{"role":"user","content":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`,
	} {
		if !ClaudeRequestAsksOneHourCache([]byte(payload)) {
			t.Errorf("%s: want true", name)
		}
	}
	for name, payload := range map[string]string{
		"5m":      `{"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}]}`,
		"none":    `{"messages":[{"role":"user","content":"hi"}]}`,
		"invalid": `{"system":`,
	} {
		if ClaudeRequestAsksOneHourCache([]byte(payload)) {
			t.Errorf("%s: want false", name)
		}
	}
	if !ClaudeRequestAsksOneHourCache(nil, []byte(`{"system":[{"cache_control":{"ttl":"1h"}}]}`)) {
		t.Error("a later payload must be checked when the first is empty")
	}
}

func TestApplyOpenRouterSessionHeader(t *testing.T) {
	header := func(baseURL string, clientHeaders http.Header, preset string, metadata ...map[string]any) string {
		r, _ := http.NewRequest(http.MethodPost, baseURL+"/chat/completions", nil)
		if preset != "" {
			r.Header.Set("X-Session-Id", preset)
		}
		ApplyOpenRouterSessionHeader(r, baseURL, "openai-compatibility", clientHeaders, metadata...)
		return r.Header.Get("X-Session-Id")
	}
	execution := map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: "conversation-1"}
	canonical := map[string]any{cliproxyexecutor.CanonicalSessionIDMetadataKey: "pi-session-42"}

	fromExecution := header(testOpenRouterBaseURL, nil, "", execution)
	if fromExecution == "" || fromExecution != header(testOpenRouterBaseURL, nil, "", execution) {
		t.Fatalf("execution session: %q, want a stable id", fromExecution)
	}
	// A client that names its own session has no derived or execution session, only the canonical one.
	fromCanonical := header(testOpenRouterBaseURL, nil, "", nil, canonical)
	if fromCanonical == "" || fromCanonical != header(testOpenRouterBaseURL, nil, "", canonical) || fromCanonical == fromExecution {
		t.Fatalf("canonical session: %q, want a stable id of its own", fromCanonical)
	}
	if other := header(testOpenRouterBaseURL, nil, "", map[string]any{cliproxyexecutor.CanonicalSessionIDMetadataKey: "pi-session-43"}); other == fromCanonical {
		t.Fatal("different conversations must get different ids")
	}
	if got := header(testOpenRouterBaseURL, http.Header{"X-Session-Id": []string{"client-chosen"}}, "", execution); got != "client-chosen" {
		t.Fatalf("client header = %q, want it forwarded", got)
	}
	if got := header(testOpenRouterBaseURL, http.Header{"X-Session-Id": []string{"client-chosen"}}, "configured", execution); got != "configured" {
		t.Fatalf("header already on the request = %q, want it kept", got)
	}
	if got := header("https://api.example.com/v1", http.Header{"X-Session-Id": []string{"client-chosen"}}, "", execution); got != "" {
		t.Fatalf("other providers must not get the header, got %q", got)
	}
	if got := header(testOpenRouterBaseURL, nil, ""); got != "" {
		t.Fatalf("no session known: got %q, want none", got)
	}
}

func TestApplyOpenRouterSessionHeaderStickyAcrossWSReconnectAndHTTP(t *testing.T) {
	sessionFor := func(clientHeaders http.Header, preset string, metadata ...map[string]any) string {
		r, _ := http.NewRequest(http.MethodPost, testOpenRouterBaseURL+"/chat/completions", nil)
		if preset != "" {
			r.Header.Set("X-Session-Id", preset)
		}
		ApplyOpenRouterSessionHeader(r, testOpenRouterBaseURL, "openai-compatibility", clientHeaders, metadata...)
		return r.Header.Get("X-Session-Id")
	}

	// Explicit client/conversation sessions must outrank per-socket execution sessions so
	// WebSocket reconnects and HTTP Keeper turns of one conversation emit the identical X-Session-Id.
	for _, canonical := range []string{
		"codex:pi-session-42",
		"clientreq:pi-session-42",
		"header:pi-session-42",
		"claude:sess-9",
		"pck:cache-key-1",
	} {
		wsTurn1 := sessionFor(nil, "", map[string]any{
			cliproxyexecutor.ExecutionSessionMetadataKey:   "ws-socket-1",
			cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical,
		})
		wsReconnect := sessionFor(nil, "", map[string]any{
			cliproxyexecutor.ExecutionSessionMetadataKey:   "ws-socket-2",
			cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical,
		})
		httpKeeper := sessionFor(nil, "", map[string]any{
			cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical,
		})
		splitMetadata := sessionFor(nil, "",
			map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: "ws-socket-3"},
			map[string]any{cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical},
		)
		if wsTurn1 == "" {
			t.Fatalf("%s: expected non-empty X-Session-Id", canonical)
		}
		if wsReconnect != wsTurn1 {
			t.Fatalf("%s: WS reconnect drifted: turn1=%q reconnect=%q", canonical, wsTurn1, wsReconnect)
		}
		if httpKeeper != wsTurn1 {
			t.Fatalf("%s: WS vs HTTP Keeper drifted: ws=%q http=%q", canonical, wsTurn1, httpKeeper)
		}
		if splitMetadata != wsTurn1 {
			t.Fatalf("%s: canonical in req.Metadata did not beat execution in opts.Metadata: got=%q want=%q", canonical, splitMetadata, wsTurn1)
		}
		execOnly := ProviderSessionUUID("openai-compatibility", map[string]any{
			cliproxyexecutor.ExecutionSessionMetadataKey: "ws-socket-1",
		})
		if wsTurn1 == execOnly {
			t.Fatalf("%s: X-Session-Id fell back to per-socket execution UUID %q", canonical, execOnly)
		}
	}

	// Distinct conversations sharing the same socket still get distinct X-Session-Id values.
	convA := sessionFor(nil, "", map[string]any{
		cliproxyexecutor.ExecutionSessionMetadataKey:   "ws-socket-1",
		cliproxyexecutor.CanonicalSessionIDMetadataKey: "codex:conv-a",
	})
	convB := sessionFor(nil, "", map[string]any{
		cliproxyexecutor.ExecutionSessionMetadataKey:   "ws-socket-1",
		cliproxyexecutor.CanonicalSessionIDMetadataKey: "codex:conv-b",
	})
	if convA == convB {
		t.Fatalf("distinct explicit conversations collided on %q", convA)
	}

	// Explicit caller X-Session-Id headers still win when both execution and canonical sessions exist.
	both := map[string]any{
		cliproxyexecutor.ExecutionSessionMetadataKey:   "ws-socket-1",
		cliproxyexecutor.CanonicalSessionIDMetadataKey: "codex:pi-session-42",
	}
	if got := sessionFor(http.Header{"X-Session-Id": []string{"caller-chosen"}}, "", both); got != "caller-chosen" {
		t.Fatalf("client X-Session-Id = %q, want caller-chosen", got)
	}
	if got := sessionFor(http.Header{"X-Session-Id": []string{"caller-chosen"}}, "preset-id", both); got != "preset-id" {
		t.Fatalf("preset X-Session-Id = %q, want preset-id", got)
	}

	// End-to-end check through cliproxysession.Enrich simulating Pi WS turn 1, WS reconnect, and HTTP Keeper.
	explicitPayload := []byte(`{"model":"anthropic/claude-haiku-5.5","input":"hi","prompt_cache_key":"pi-session-99"}`)
	piHeaders := http.Header{"X-Client-Request-Id": []string{"pi-session-99"}}
	enrichAndApply := func(headers http.Header, body []byte, execID string) string {
		var meta map[string]any
		if execID != "" {
			meta = map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: execID}
		}
		req, opts := cliproxysession.Enrich(
			cliproxyexecutor.Request{Model: "anthropic/claude-haiku-5.5", Payload: body, Metadata: meta},
			cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers, OriginalRequest: body, Metadata: meta},
		)
		return sessionFor(opts.Headers, "", opts.Metadata, req.Metadata)
	}
	ws1 := enrichAndApply(piHeaders, explicitPayload, "ws-conn-1")
	ws2 := enrichAndApply(piHeaders, explicitPayload, "ws-conn-2")
	httpTurn := enrichAndApply(piHeaders, explicitPayload, "")
	if ws1 == "" || ws1 != ws2 || ws1 != httpTurn {
		t.Fatalf("Enrich parity failed: ws1=%q ws2=%q http=%q", ws1, ws2, httpTurn)
	}

	// Without an explicit client session, WS Enrich produces "execution:<id>" and falls back to ProviderSessionUUID.
	plainPayload := []byte(`{"model":"anthropic/claude-haiku-5.5","input":"hi"}`)
	wsNoExplicit := enrichAndApply(nil, plainPayload, "ws-conn-1")
	wantWSNoExplicit := ProviderSessionUUID("openai-compatibility", map[string]any{
		cliproxyexecutor.ExecutionSessionMetadataKey: "ws-conn-1",
	})
	if wsNoExplicit != wantWSNoExplicit {
		t.Fatalf("WS without explicit session = %q, want execution ProviderSessionUUID %q", wsNoExplicit, wantWSNoExplicit)
	}

	// HTTP without an explicit client session uses the context-derived session from Enrich.
	httpNoExplicit := enrichAndApply(nil, plainPayload, "")
	if httpNoExplicit == "" || httpNoExplicit != enrichAndApply(nil, plainPayload, "") || httpNoExplicit == wsNoExplicit {
		t.Fatalf("HTTP without explicit session = %q, want stable derived session distinct from WS execution", httpNoExplicit)
	}
}

func TestApplyOpenRouterSessionHeaderNonExplicitCanonicalFallsBackToProviderSession(t *testing.T) {
	sessionFor := func(metadata ...map[string]any) string {
		r, _ := http.NewRequest(http.MethodPost, testOpenRouterBaseURL+"/chat/completions", nil)
		ApplyOpenRouterSessionHeader(r, testOpenRouterBaseURL, "openai-compatibility", nil, metadata...)
		return r.Header.Get("X-Session-Id")
	}

	execMeta := map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: "ws-socket-1"}
	wantExec := ProviderSessionUUID("openai-compatibility", execMeta)
	derivedMeta := map[string]any{cliproxyexecutor.DerivedSessionIDMetadataKey: "ctx:v1:root-hash"}
	wantDerived := ProviderSessionUUID("openai-compatibility", derivedMeta)

	nonExplicit := []string{
		"execution:ws-socket-1",
		"lcp:v1:0123456789abcdef",
		"lcp:legacy-route",
		"derived:ctx:v1:root-hash",
		"ctx:v1:root-hash",
		"ctx:legacy-root",
		"msg:0123456789abcdef",
	}
	for _, canonical := range nonExplicit {
		gotExec := sessionFor(map[string]any{
			cliproxyexecutor.ExecutionSessionMetadataKey:   "ws-socket-1",
			cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical,
		})
		if gotExec != wantExec {
			t.Fatalf("%s with execution session: got %q, want ProviderSessionUUID %q", canonical, gotExec, wantExec)
		}

		gotDerived := sessionFor(map[string]any{
			cliproxyexecutor.DerivedSessionIDMetadataKey:   "ctx:v1:root-hash",
			cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical,
		})
		if gotDerived != wantDerived {
			t.Fatalf("%s with derived session: got %q, want ProviderSessionUUID %q", canonical, gotDerived, wantDerived)
		}

		if gotAlone := sessionFor(map[string]any{
			cliproxyexecutor.CanonicalSessionIDMetadataKey: canonical,
		}); gotAlone != "" {
			t.Fatalf("%s without execution or derived session: got %q, want empty", canonical, gotAlone)
		}
	}

	// Missing canonical session still falls back to ProviderSessionUUID (execution or derived).
	if got := sessionFor(execMeta); got != wantExec {
		t.Fatalf("missing canonical with execution: got %q, want %q", got, wantExec)
	}
	if got := sessionFor(derivedMeta); got != wantDerived {
		t.Fatalf("missing canonical with derived: got %q, want %q", got, wantDerived)
	}
}

func TestOpenRouterPromptCacheOptionsCarryClientTTL(t *testing.T) {
	// Responses client asking for 12h: the translated chat body has no prompt_cache_options.
	out := openRouterCacheControlTestDoc(`{"model":"openai/gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`,
		testOpenRouterBaseURL, false, `{"model":"gpt-6.1-sol","input":"hi","prompt_cache_options":{"ttl":"12h"}}`)
	if got := ojson.GetBytes(out, "prompt_cache_options.ttl").String(); got != "12h" {
		t.Fatalf("ttl = %q, want 12h: %s", got, out)
	}
	if got := ojson.GetBytes(out, "prompt_cache_options.mode").String(); got != "explicit" {
		t.Fatalf("mode = %q, want explicit (OpenRouter ignores the ttl otherwise): %s", got, out)
	}
	if !ojson.GetBytes(out, "messages.0.content.0.cache_control").Exists() {
		t.Fatalf("explicit mode needs a breakpoint: %s", out)
	}

	// Chat client sending the ttl itself without a mode, and its own breakpoint.
	out = openRouterCacheControlTestDoc(`{"model":"openai/gpt-6.1-terra","prompt_cache_options":{"ttl":"12h"},
		"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`,
		testOpenRouterBaseURL, false, "")
	if got := ojson.GetBytes(out, "prompt_cache_options.mode").String(); got != "explicit" {
		t.Fatalf("mode = %q, want explicit: %s", got, out)
	}
}

func TestOpenRouterPromptCacheOptionsLeftAlone(t *testing.T) {
	cases := map[string]struct{ payload, original string }{
		"no ttl asked":        {`{"model":"openai/gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`, `{"input":"hi"}`},
		"not an OpenAI model": {`{"model":"anthropic/claude-opus-5.5","messages":[{"role":"user","content":"hi"}]}`, `{"prompt_cache_options":{"ttl":"12h"}}`},
		"nothing to mark":     {`{"model":"openai/gpt-6.1-sol","messages":[{"role":"user","content":"  "}]}`, `{"prompt_cache_options":{"ttl":"12h"}}`},
	}
	for name, c := range cases {
		out := openRouterCacheControlTestDoc(c.payload, testOpenRouterBaseURL, false, c.original)
		if ojson.GetBytes(out, "prompt_cache_options").Exists() {
			t.Fatalf("%s: unexpected prompt_cache_options: %s", name, out)
		}
	}
	// A mode the client chose is kept.
	out := openRouterCacheControlTestDoc(`{"model":"openai/gpt-6.1-sol","prompt_cache_options":{"mode":"implicit","ttl":"30m"},
		"messages":[{"role":"user","content":"hi"}]}`, testOpenRouterBaseURL, false, "")
	if got := ojson.GetBytes(out, "prompt_cache_options.mode").String(); got != "implicit" {
		t.Fatalf("client mode replaced: %s", out)
	}
	// Other base URLs are never touched.
	out = openRouterCacheControlTestDoc(`{"model":"openai/gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`,
		"https://api.openai.com/v1", false, `{"prompt_cache_options":{"ttl":"12h"}}`)
	if ojson.GetBytes(out, "prompt_cache_options").Exists() {
		t.Fatalf("non-OpenRouter request changed: %s", out)
	}
}

func TestOpenRouterCacheControlMarksAssistantPrefill(t *testing.T) {
	// A request ending with an assistant prefill caches the prefill too.
	out := openRouterCacheControlTestDoc(`{"messages":[
		{"role":"user","content":"write a poem"},
		{"role":"assistant","content":"Roses"}]}`, testOpenRouterBaseURL, false, "")
	if got := ojson.GetBytes(out, "messages.1.content.0.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("assistant prefill not marked: %s", out)
	}
	if ojson.GetBytes(out, "messages.0.content").Type != ojson.String {
		t.Fatalf("only the last message should be marked: %s", out)
	}

	// An assistant-only request still gets a breakpoint.
	out = openRouterCacheControlTestDoc(`{"messages":[{"role":"assistant","content":"hello"}]}`, testOpenRouterBaseURL, false, "")
	if !ojson.GetBytes(out, "messages.0.content.0.cache_control").Exists() {
		t.Fatalf("assistant-only request not marked: %s", out)
	}

	// A last message with nothing to mark falls back to the one before it.
	out = openRouterCacheControlTestDoc(`{"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]}]}`,
		testOpenRouterBaseURL, false, "")
	if !ojson.GetBytes(out, "messages.0.content.0.cache_control").Exists() {
		t.Fatalf("expected the user message to be marked: %s", out)
	}
}

func TestOpenRouterPromptCacheOptionsTildeModelsAndSourceMode(t *testing.T) {
	// ~openai/ ids are OpenAI models too.
	out := openRouterCacheControlTestDoc(`{"model":"~openai/gpt-latest","messages":[{"role":"user","content":"hi"}]}`,
		testOpenRouterBaseURL, false, `{"input":"hi","prompt_cache_options":{"ttl":"12h"}}`)
	if got := ojson.GetBytes(out, "prompt_cache_options.ttl").String(); got != "12h" {
		t.Fatalf("~openai ttl = %q, want 12h: %s", got, out)
	}
	if got := ojson.GetBytes(out, "prompt_cache_options.mode").String(); got != "explicit" {
		t.Fatalf("~openai mode = %q, want explicit: %s", got, out)
	}

	// A Responses client's own mode survives the translation, like on the Chat path.
	out = openRouterCacheControlTestDoc(`{"model":"openai/gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`,
		testOpenRouterBaseURL, false, `{"input":"hi","prompt_cache_options":{"mode":"implicit","ttl":"12h"}}`)
	if got := ojson.GetBytes(out, "prompt_cache_options.mode").String(); got != "implicit" {
		t.Fatalf("source mode = %q, want implicit: %s", got, out)
	}
	if got := ojson.GetBytes(out, "prompt_cache_options.ttl").String(); got != "12h" {
		t.Fatalf("source ttl = %q, want 12h: %s", got, out)
	}
}

func TestOpenRouterCacheControlIgnoresNullMarkers(t *testing.T) {
	out := openRouterCacheControlTestDoc(`{"tools":[{"type":"function","cache_control":null,"function":{"name":"read","cache_control":null}}],
		"messages":[{"role":"system","content":"rules","cache_control":null},{"role":"user","content":[{"type":"text","text":"hi","cache_control":null}]}]}`,
		testOpenRouterBaseURL, false, "")
	if got := ojson.GetBytes(out, "messages.0.content.0.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("system not marked when markers are null: %s", out)
	}
	if got := ojson.GetBytes(out, "messages.1.content.0.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("latest turn not marked when markers are null: %s", out)
	}
}

func TestOpenRouterCacheControlFallsBackPastEmptySystemMessage(t *testing.T) {
	out := openRouterCacheControlTestDoc(`{"messages":[
		{"role":"system","content":"static rules"},
		{"role":"developer","content":"   "},
		{"role":"user","content":"hi"}]}`, testOpenRouterBaseURL, false, "")
	if got := ojson.GetBytes(out, "messages.0.content.0.cache_control.type").String(); got != "ephemeral" {
		t.Fatalf("earlier system message not marked: %s", out)
	}
	if ojson.GetBytes(out, "messages.1.content").Type != ojson.String {
		t.Fatalf("empty developer message changed: %s", out)
	}
}
