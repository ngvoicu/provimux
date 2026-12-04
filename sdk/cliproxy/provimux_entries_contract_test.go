package cliproxy

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	moejson "github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	claudemodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/claude/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Contract 2 (prices-and-cache.md 5.2): the entry the gateway expects for a model on an account, where its routing
// leaves no doubt. The routes where it states one are named here; on every other route of the matrix it states none.
var provimuxExpectedRoutes = map[string]bool{
	"a Claude key": true, "a Claude key, a stream": true, "a Claude key, Claude's own protocol": true,
	"a Claude key, a token count the vendor answers":                true,
	"a login's token configured as a Claude key: sent as a login's": true,
	"a Claude login": true,
	"a Codex login":  true,
	"a Codex login, the Responses API, a stream": true,
	"a Codex key on api.openai.com":              true,
	"a Gemini key":                               true, "a Gemini key, a stream": true, "a Gemini key, Gemini's token count": true,
	"an xAI key": true,
	"OpenRouter, its routing suffix taken off": true, "OpenRouter, a stream": true,
}

// The expected entry is what the answer then names, on every route where it is stated; and it is stated nowhere a
// choice is left to the executor (Antigravity's variant, Devin's effort, Vertex's route, Copilot's id, Meta's base URL)
// or the map has no row (a Meta key, a house host, Kimi).
func TestProvimuxExpectedEntryIsWhatTheAnswerNames(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	logins := sentLogins(t, h)
	logins["copilot"] = sentCopilot(t, h, "provimux-test-copilot")
	for _, tc := range sentMatrix() {
		t.Run(tc.name, func(t *testing.T) {
			h.t = t
			h.stand.reset()
			account := logins[tc.login]
			if tc.login == "" {
				account = sentKeyFor(t, h, tc.model)
			}
			expected := h.service.coreManager.ProvimuxExpectedEntry(account, tc.model)
			answer := h.post(tc.path, tc.body, nil)
			h.checkSent(answer, account, tc.host, strings.ReplaceAll(tc.entry, "{sent}", sentModelOf(h)))
			want := strings.ReplaceAll(tc.entry, "{sent}", sentModelOf(h))
			provimuxExpectedAgrees(t, expected, answer.get(logging.ProvimuxEntryHeader))
			switch {
			case provimuxExpectedRoutes[tc.name] && expected != want:
				t.Fatalf("expected %q, the answer named %q", expected, want)
			case !provimuxExpectedRoutes[tc.name] && expected != "":
				t.Fatalf("an entry is expected where the routing leaves a choice: %q (the answer named %q)", expected, want)
			}
		})
	}
}

// A payload rule that can write the model leaves every route in doubt: no entry is expected anywhere.
func TestProvimuxExpectedEntryNoneUnderAModelRule(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig+`payload:
  override:
    - models:
        - name: "*"
          headers:
            X-Client-Tier: special
      params:
        model: provimux-test-other
`)
	key := sentKeyFor(t, h, "provimux-test-claude-key")
	if got := h.service.coreManager.ProvimuxExpectedEntry(key, "provimux-test-claude-key"); got != "" {
		t.Fatalf("expected %q under a rule that writes the model", got)
	}
}

// What the gateway adds: the 1-hour cache on a Claude login and on a login's token configured as a key; nothing on a
// Claude key without Claude Code's profile, or on another provider.
func TestProvimuxAdds(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	logins := sentLogins(t, h)
	model := map[*coreauth.Auth]string{logins["claude"]: "provimux-test-claude-login", logins["claude-oat"]: "provimux-test-claude-oat", logins["codex"]: "provimux-test-codex-login"}
	for name, want := range map[*coreauth.Auth]string{
		// The harness's login holds a token that is not a Claude login's: the executor adds nothing to it.
		logins["claude"]:                             "",
		logins["claude-oat"]:                         "1h",
		sentKeyFor(t, h, "provimux-test-claude-key"): "",
		logins["codex"]:                              "",
		sentKeyFor(t, h, "provimux-test-gemini-key"): "",
		{Provider: "claude", Attributes: map[string]string{"auth_kind": "oauth"}, Metadata: map[string]any{"access_token": "sk-ant-oat01-fixture"}}: "1h",
		{Provider: "claude", Attributes: map[string]string{"auth_kind": "apikey", "fingerprint_profile": "claude-code-cli"}}:                        "1h",
	} {
		adds := h.service.coreManager.ProvimuxAdds(name, model[name])
		if adds == nil || adds["cache.retention"] != want || (want == "" && len(adds) != 0) {
			t.Fatalf("%s: adds %v, want %q", name.ID, adds, want)
		}
	}
}

// What `adds` says is what the wire carries: on an account that states the 1-hour cache, an ordinary turn sends it,
// streamed or not, and a probe, a title helper and a subagent without the 1-hour opt-in do not (the review's eight
// captures). On an account that states nothing, an ordinary turn carries no 1-hour ttl either.
func TestProvimuxAddsOnTheWire(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	logins := sentLogins(t, h)
	var sent []string
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if strings.HasSuffix(r.URL.Path, "/v1/messages") {
			sent = append(sent, string(body))
		}
		return h.stand.RoundTrip(r)
	}))
	carries1h := func() bool {
		for _, body := range sent {
			if strings.Contains(body, `"ttl":"1h"`) {
				return true
			}
		}
		return false
	}
	turns := []struct {
		name, fields, content string
		headers               http.Header
		ordinary              bool
	}{
		{"an ordinary turn", `"max_tokens":20,`, "hello", nil, true},
		{"a probe", `"max_tokens":1,`, "probe", nil, false},
		{"a title helper", `"system":"Return a short title summarizing this conversation","max_tokens":20,`, "hello", nil, false},
		{"a subagent without the 1-hour opt-in", `"max_tokens":20,`, "hello", http.Header{"X-Claude-Code-Agent-Id": []string{"subagent-123"}}, false},
	}
	for _, account := range []struct {
		id   string
		auth *coreauth.Auth
	}{{"provimux-test-claude-oat", logins["claude-oat"]}, {"provimux-test-claude-login", logins["claude"]}} {
		states := h.service.coreManager.ProvimuxAdds(account.auth, account.id)["cache.retention"] == "1h"
		for _, stream := range []bool{false, true} {
			for _, turn := range turns {
				sent = nil
				body := fmt.Sprintf(`{"model":%q,"stream":%t,%s"messages":[{"role":"user","content":%q}]}`, account.id, stream, turn.fields, turn.content)
				answer := h.post("/v1/messages", body, turn.headers)
				if answer.status != http.StatusOK || len(sent) == 0 {
					t.Fatalf("%s, %s, stream %v: HTTP %d, %d requests", account.id, turn.name, stream, answer.status, len(sent))
				}
				if want := states && turn.ordinary; carries1h() != want {
					t.Fatalf("%s, %s, stream %v: the wire carries the 1-hour ttl: %v, want %v (adds states it: %v)", account.id, turn.name, stream, carries1h(), want, states)
				}
			}
		}
		if account.id == "provimux-test-claude-oat" && !states {
			t.Fatal("fixture: the login's token configured as a key states the 1-hour cache")
		}
	}
}

// Negotiated GET /v1/models (X-Provimux-Protocol: 3): returns gateway_protocol: 3, Cache-Control: private, no-store,
// and closed nested AccountForecast DTOs. Legacy ?include=accounts, ?include=entries, and ?include=figures are ignored
// as stock unknown query params (zero Provimux extension fields). Unsupported protocol revisions receive HTTP 406.
func TestProvimuxEntriesInclude(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	logins := sentLogins(t, h)
	get := func(path, proto string) (int, http.Header, []byte) {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, h.server.URL+path, nil)
		request.Header.Set("Authorization", "Bearer "+sentClientKey)
		if proto != "" {
			request.Header.Set(handlers.ProvimuxProtocolHeader, proto)
		}
		response, err := h.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, response.Header, body
	}
	status, hdr, body := get("/v1/models", "3")
	if status != http.StatusOK {
		t.Fatalf("GET /v1/models (protocol 3): %d %s", status, body)
	}
	if cc := hdr.Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control %q, want %q", cc, "private, no-store")
	}
	figuresValidate(t, figuresContractSchemas(t), "ModelList", body)
	var list struct {
		GatewayProtocol *int `json:"gateway_protocol"`
		Contract        *int `json:"contract"`
		Data            []struct {
			ID       string           `json:"id"`
			Accounts []map[string]any `json:"accounts"`
		} `json:"data"`
		Figures any `json:"figures"`
	}
	if err := moejson.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if list.GatewayProtocol == nil || *list.GatewayProtocol != 3 || list.Contract != nil || list.Figures != nil {
		t.Fatalf("gateway_protocol %v contract %v figures %v", list.GatewayProtocol, list.Contract, list.Figures)
	}
	for _, word := range []string{"price", "rely_on_s", "input_window", "max_output", "cache_write"} {
		if strings.Contains(string(body), `"`+word) {
			t.Fatalf("protocol 3 passes a value (%s): %s", word, body)
		}
	}
	rows := map[string]map[string]any{}
	for _, model := range list.Data {
		for _, row := range model.Accounts {
			fc, _ := row["forecast"].(map[string]any)
			if fc == nil {
				continue
			}
			account, _ := fc["account"].(string)
			if account == "" {
				continue
			}
			if _, ok := fc["expected"]; !ok {
				t.Fatalf("%s: a forecast has no expected: %v", model.ID, fc)
			}
			if _, ok := fc["adds"].(map[string]any); !ok {
				t.Fatalf("%s: a forecast has no adds: %v", model.ID, fc)
			}
			if _, ok := fc["billing_mode"]; !ok {
				t.Fatalf("%s: a forecast has no billing_mode: %v", model.ID, fc)
			}
			rows[model.ID+" "+account] = fc
		}
	}
	claudeLogin := rows["provimux-test-claude-login "+logins["claude"].ProvimuxAccountMarker()]
	if claudeLogin == nil || claudeLogin["expected"] != "claude-subscription/provimux-test-claude-login" ||
		len(claudeLogin["adds"].(map[string]any)) != 0 {
		t.Fatalf("the Claude login's forecast: %v", claudeLogin)
	}
	key := sentKeyFor(t, h, "provimux-test-claude-key")
	if row := rows["provimux-test-claude-key "+key.ProvimuxAccountMarker()]; row == nil || row["expected"] != "anthropic/provimux-test-claude-sent" ||
		len(row["adds"].(map[string]any)) != 0 {
		t.Fatalf("the Claude key's forecast: %v", row)
	}
	if row := rows["swe-2-1 "+logins["devin"].ProvimuxAccountMarker()]; row == nil || row["expected"] != nil {
		t.Fatalf("the Devin login's forecast: %v", row)
	}
	// Legacy include query values have only stock unknown-query behavior (no accounts, no gateway_protocol, no contract).
	for _, query := range []string{"", "?include=accounts", "?include=entries", "?include=figures", "?include=ENTRIES", "?include=accounts,entries", "?include=entries&include=accounts"} {
		st, _, plain := get("/v1/models"+query, "")
		if st != http.StatusOK {
			t.Fatalf("GET /v1/models%s: %d %s", query, st, plain)
		}
		for _, forbidden := range []string{`"accounts"`, `"gateway_protocol"`, `"contract"`, `"figures"`, `"forecast"`} {
			if strings.Contains(string(plain), forbidden) {
				t.Fatalf("unnegotiated /v1/models%s carries %s: %s", query, forbidden, plain)
			}
		}
	}
	// Unsupported protocol revisions receive HTTP 406.
	for _, bad := range []string{"2", "4", "abc"} {
		if st, _, b := get("/v1/models", bad); st != http.StatusNotAcceptable {
			t.Fatalf("X-Provimux-Protocol: %s got %d (%s), want 406", bad, st, b)
		}
	}
}

// The Claude-format list tells a model's window and output limit from the entries its routes name, and null where none
// is named: never the catalog's or a default. Before an answer the Claude key's model has the entry the gateway
// expects; a model of the house key has none.
func TestProvimuxClaudeListTellsTheEntrysLimits(t *testing.T) {
	g := newFiguresGatewayWith(t, strings.Replace(figuresContractConfig, "payload:", "unused-payload:", 1))
	g.hold()
	request, _ := http.NewRequest(http.MethodGet, g.server.URL+"/v1/models", nil)
	request.Header.Set("Authorization", "Bearer "+sentClientKey)
	// date-safe: Anthropic's API version string, not a time.
	request.Header.Set("Anthropic-Version", "2023-06-01")
	response, err := g.server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err = moejson.Unmarshal(body, &list); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	want := g.service.coreManager.ProvimuxCatalog().ValuesOf([]string{"anthropic/provimux-test-claude-sent"})
	if want.Window == nil {
		t.Fatal("fixture: the summary states a window")
	}
	seen := map[string]bool{}
	for _, model := range list.Data {
		id, _ := model["display_name"].(string) // the id is cloaked; the name is the route's
		switch {
		case id == "provimux-test-claude-sent":
			seen["key"] = true
			if window, _ := model["max_input_tokens"].(float64); int(window) != *want.Window {
				t.Fatalf("%s: max_input_tokens %v, want %d", id, model["max_input_tokens"], *want.Window)
			}
		case id == "provimux-test-house":
			seen["house"] = true
			if model["max_input_tokens"] != nil || model["max_tokens"] != nil {
				t.Fatalf("%s: limits without an entry: %v", id, model)
			}
		}
	}
	if !seen["key"] || !seen["house"] {
		t.Fatalf("fixture: %s", body)
	}
}

// provimuxExpectedAgrees fails where the expected entry is not the one the answer named, or is stated where the answer
// named none: `expected` never names a wrong entry.
func provimuxExpectedAgrees(t *testing.T, expected, named string) {
	t.Helper()
	if expected != "" && expected != named {
		t.Fatalf("expected %q, the answer named %q", expected, named)
	}
}

// The review's four routes where something between the route and the wire changes the model, the signer or the host,
// or the request sends no model: the expected entry is null on each, and the answer agrees.
func TestProvimuxExpectedEntryReviewCases(t *testing.T) {
	check := func(t *testing.T, h *sentHarness, auth *coreauth.Auth, model, path, body string) {
		t.Helper()
		expected := h.service.coreManager.ProvimuxExpectedEntry(auth, model)
		answer := h.post(path, body, nil)
		if answer.status != http.StatusOK {
			t.Fatalf("fixture: HTTP %d %s", answer.status, answer.body)
		}
		named := answer.get(logging.ProvimuxEntryHeader)
		t.Logf("expected %q, the answer named %q", expected, named)
		provimuxExpectedAgrees(t, expected, named)
		if expected != "" {
			t.Fatalf("an entry is expected where the route leaves a choice: %q", expected)
		}
	}
	t.Run("a second signer header", func(t *testing.T) {
		h := newSentHarness(t, strings.Replace(answeredClaudeConfig, "      models:", "      headers:\n        Authorization: Bearer fixture-second\n      models:", 1))
		check(t, h, sentKeyFor(t, h, "provimux-test-claude-key"), "provimux-test-claude-key", "/v1/chat/completions", chatBody("provimux-test-claude-key", false, ""))
	})
	t.Run("a payload rule whose wildcard path reaches the model", func(t *testing.T) {
		h := newSentHarness(t, answeredClaudeConfig+`payload:
  replace:
    - models:
        - name: "*"
      target:
        paths: ["mod*"]
      replacements:
        - "provimux-test-claude-sent": "fixture-alternate"
`)
		check(t, h, sentKeyFor(t, h, "provimux-test-claude-key"), "provimux-test-claude-key", "/v1/chat/completions", chatBody("provimux-test-claude-key", false, ""))
	})
	t.Run("a Host override", func(t *testing.T) {
		h := newSentHarness(t, strings.Replace(reviewRouter, "      models:", "      headers:\n        Host: routing.fixture.invalid\n      models:", 1))
		check(t, h, sentKeyFor(t, h, "review-public"), "review-public", "/v1/chat/completions", chatBody("review-public", false, ""))
	})
	t.Run("xAI speech sends no model", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		key := h.register(&coreauth.Auth{ID: "media-xai", FileName: "media-xai.json", Provider: "xai", Status: coreauth.StatusActive,
			Attributes: map[string]string{"auth_kind": "apikey", "base_url": "https://api.x.ai/v1", "api_key": "media-key"}}, "grok-tts")
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			return reviewOK(r, "fixture audio", "audio/mpeg"), nil
		}))
		check(t, h, key, "grok-tts", "/v1/audio/speech", `{"model":"grok-tts","input":"fixture"}`)
	})
	t.Run("a path that cannot reach the model leaves the entry expected", func(t *testing.T) {
		for _, rulePath := range []string{"model", "mod*", "m?del", "@this", "", "#(x)"} {
			if !provimuxPathMayReachModel(rulePath) {
				t.Fatalf("%q can reach the model", rulePath)
			}
		}
		for _, rulePath := range []string{"max_tokens", "metadata.model", "messages.0.content", "temperature"} {
			if provimuxPathMayReachModel(rulePath) {
				t.Fatalf("%q cannot reach the model", rulePath)
			}
		}
	})
}

// Reading the list moves no routing: a pool on one key answers a, b, a, b whether or not the list is read between the
// requests (the review's case).
func TestProvimuxListReadMovesNoPool(t *testing.T) {
	cfg, _, _ := strings.Cut(rowConfig, "    - name: other-vendor")
	cfg = strings.Replace(cfg, "      prefix: team\n", "", 1)
	for _, read := range []bool{false, true} {
		t.Run(fmt.Sprint("read=", read), func(t *testing.T) {
			h := newSentHarness(t, cfg)
			var got []string
			for range 4 {
				if read {
					request, _ := http.NewRequest(http.MethodGet, h.server.URL+"/v1/models", nil)
					request.Header.Set("Authorization", "Bearer "+sentClientKey)
					request.Header.Set(handlers.ProvimuxProtocolHeader, "3")
					response, err := h.server.Client().Do(request)
					if err != nil {
						t.Fatal(err)
					}
					_, _ = io.ReadAll(response.Body)
					_ = response.Body.Close()
				}
				answer := h.post("/v1/chat/completions", chatBody("pool", false, ""), nil)
				if answer.status != http.StatusOK {
					t.Fatalf("HTTP %d %s", answer.status, answer.body)
				}
				got = append(got, answer.get(logging.ProvimuxEntryHeader))
			}
			if want := []string{"openrouter/lab/a", "openrouter/lab/b", "openrouter/lab/a", "openrouter/lab/b"}; strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("answers %v, want %v", got, want)
			}
		})
	}
}

// R8 in every client format: a name served by the Claude key (whose entry is expected) and by the house key (no
// entry) has no window and no output limit in the Claude, Gemini, Codex and Grok Shell lists, nor in the console's
// model-level limits; the Claude key's own route keeps its entry's (the review's case).
func TestProvimuxUnnamedAccountMakesLimitsUnknown(t *testing.T) {
	cfg := strings.Replace(figuresContractConfig, "alias: provimux-test-house", "alias: provimux-test-claude-key", 1)
	g := newFiguresGatewayWith(t, strings.Replace(cfg, "payload:", "unused-payload:", 1))
	g.hold()
	const name = "provimux-test-claude-key"
	window := g.service.coreManager.ProvimuxCatalog().ValuesOf([]string{"anthropic/provimux-test-claude-sent"}).Window
	if window == nil {
		t.Fatal("fixture: the Claude key's entry states a window")
	}
	get := func(path string, header http.Header) map[string]any {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, g.server.URL+path, nil)
		for key, values := range header {
			request.Header[key] = values
		}
		request.Header.Set("Authorization", "Bearer "+sentClientKey)
		response, err := g.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		var out map[string]any
		if response.StatusCode != http.StatusOK || moejson.Unmarshal(body, &out) != nil {
			t.Fatalf("GET %s: %d %s", path, response.StatusCode, body)
		}
		return out
	}
	find := func(list any, key, value string) map[string]any {
		t.Helper()
		items, _ := list.([]any)
		for _, item := range items {
			if model, ok := item.(map[string]any); ok && model[key] == value {
				return model
			}
		}
		t.Fatalf("no %s %q in %v", key, value, list)
		return nil
	}
	// date-safe: Anthropic's API version string, not a time.
	claude := find(get("/v1/models", http.Header{"Anthropic-Version": []string{"2023-06-01"}})["data"], "id", claudemodels.EnsureClaudeModelIDPrefix(name))
	if claude["max_input_tokens"] != nil || claude["max_tokens"] != nil {
		t.Fatalf("Claude format: %v", claude)
	}
	codex := find(get("/v1/models?client_version=0.149.1", nil)["models"], "slug", name)
	if codex["context_window"] != nil || codex["max_tokens"] != nil || len(codex["supported_reasoning_levels"].([]any)) != 0 {
		t.Fatalf("Codex format: %v", codex)
	}
	grok := find(get("/v1/models?client_version", http.Header{"User-Agent": []string{"grok-shell/0.2.119 (macos; aarch64)"}})["data"], "id", name)
	if _, told := grok["context_window"]; told {
		t.Fatalf("Grok Shell format: %v", grok)
	}
	gemini := find(get("/v1beta/models", nil)["models"], "name", "models/"+name)
	if _, told := gemini["inputTokenLimit"]; told {
		t.Fatalf("Gemini format: %v", gemini)
	}
	var routes struct {
		Models []struct {
			ID     string
			Limits map[string]any
			Routes []map[string]any
		}
	}
	if err := moejson.Unmarshal(g.get("/v8/management/provimux/model-routes?model="+name, namesManagementKey), &routes); err != nil || len(routes.Models) != 1 {
		t.Fatalf("model-routes: %v %+v", err, routes)
	}
	model := routes.Models[0]
	if model.Limits["context"] != nil || model.Limits["output"] != nil {
		t.Fatalf("model-routes model limits: %v", model.Limits)
	}
	for _, route := range model.Routes {
		limits, _ := route["limits"].(map[string]any)
		if _, ok := route["adds"].(map[string]any); !ok {
			t.Fatalf("a route without adds: %v", route)
		}
		switch route["expected"] {
		case "anthropic/provimux-test-claude-sent":
			if got, _ := limits["context"].(float64); int(got) != *window {
				t.Fatalf("the Claude key's route: %v", route)
			}
		case nil:
			if limits["context"] != nil || limits["output"] != nil || route["reasoning"] != nil {
				t.Fatalf("the house route tells values: %v", route)
			}
		}
	}
}

// What is sent upstream stays as in pmx.3: a learned model whose vendor's list states no output limit takes the
// shaping listing's (8,192 or 65,536 here) in what the gateway registers, so the executor's default max_tokens is that
// limit, not its own default (the review's two cases). Clients are never told it: the lists read the entries.
func TestProvimuxLearnedModelShapesWhatIsSent(t *testing.T) {
	for _, limit := range []int{8192, 65536} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			h := newSentHarness(t, sentMatrixConfig)
			provimuxPublishedReset(t)
			login := sentLogins(t, h)["claude"]
			const id = "provimux-test-claude-login"
			win64, lim64 := int64(131072), int64(limit)
			r := provimuxTestReading("claude-subscription", id, nil, nil)
			r.Offers = []readings.Offer{{ID: id, Position: 0, ContextWindow: &win64, MaxOutput: &lim64}}
			cat := provimuxBuildTestCatalog(t, readings.ProviderReadings{
				Provider: "claude-subscription",
				Listing:  &readings.Listing{Basis: "api"},
				Readings: []readings.Reading{r},
			})
			provimuxActiveReadings.set(nil, true, cat, false, time.Time{}, nil)
			info := provimuxComposeLearned("claude", &registry.ModelInfo{ID: id, Object: "model", Type: "claude"})
			if info.MaxCompletionTokens != limit {
				t.Fatalf("registered output limit %d, want %d", info.MaxCompletionTokens, limit)
			}
			registry.GetGlobalRegistry().RegisterClient(login.ID, "claude", []*registry.ModelInfo{info})
			var sent string
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				sent = ojson.GetBytes(body, "max_tokens").String()
				return h.stand.RoundTrip(r)
			}))
			answer := h.post("/v1/chat/completions", chatBody(id, false, ""), nil)
			if answer.status != http.StatusOK || sent != fmt.Sprint(limit) {
				t.Fatalf("HTTP %d, max_tokens sent %q, want %d", answer.status, sent, limit)
			}
		})
	}
}

// A Devin answer's identity: X-Provimux-Entry and protocol-3 forecast.answered follow the row of providers.dev's Devin
// readings offers and never Devin's catalog. An offer naming no entry gives none; one naming another entry gives that
// one. With no catalog held, none. Legacy ?include=accounts carries no accounts or answered.
func TestProvimuxDevinEntryByContract(t *testing.T) {
	for _, c := range []struct {
		name  string
		entry *readings.EntryLink
		held  bool
		want  string // expected entry ref, "" none
	}{
		{"no catalog held", nil, false, ""},
		{"an offer row naming no entry", nil, true, ""},
		{"an offer row naming another entry", &readings.EntryLink{Provider: "devin", Model: "explicit-declaration"}, true, "devin/explicit-declaration"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newSentHarness(t, sentMatrixConfig)
			useAnsweredBook(t, newSentClock()) // a record of this case's own
			_ = sentLogins(t, h)
			if !c.held {
				provimuxSetTestCatalog(t, h, nil)
			} else {
				targetModel := "swe-2-1"
				if c.entry != nil {
					targetModel = c.entry.Model
				}
				r := provimuxTestReading("devin", targetModel, nil, nil)
				r.Offers = []readings.Offer{{
					ID:       "swe-2-1",
					Position: 0,
					Entry:    c.entry,
					Variants: []string{"swe-2-1-high"},
				}}
				provimuxSetTestCatalog(t, h, provimuxBuildTestCatalog(t, readings.ProviderReadings{
					Provider: "devin",
					Listing:  &readings.Listing{Basis: "api"},
					Readings: []readings.Reading{r},
				}))
			}
			var model string
			for _, tc := range sentMatrix() {
				if tc.login != "devin" {
					continue
				}
				model = tc.model
				answer := h.post(tc.path, tc.body, nil)
				if answer.status != http.StatusOK || answer.get(logging.ProvimuxModelSentHeader) != "swe-2-1-high" || answer.get(logging.ProvimuxEntryHeader) != c.want {
					t.Fatalf("%s: HTTP %d, sent %q, X-Provimux-Entry %q, want %q", tc.name, answer.status,
						answer.get(logging.ProvimuxModelSentHeader), answer.get(logging.ProvimuxEntryHeader), c.want)
				}
				break
			}
			body := reviewGetV3(t, h, "/v1/models", sentClientKey)
			var list struct {
				Data []struct {
					ID       string `json:"id"`
					Accounts []struct {
						Provider string `json:"provider"`
						Forecast *struct {
							Answered []string `json:"answered"`
						} `json:"forecast"`
					} `json:"accounts"`
				} `json:"data"`
			}
			if err := moejson.Unmarshal(body, &list); err != nil {
				t.Fatalf("protocol 3: %v %s", err, body)
			}
			var got []string
			found := false
			for _, listed := range list.Data {
				for _, row := range listed.Accounts {
					if listed.ID == model && row.Provider == "devin" && row.Forecast != nil {
						got, found = row.Forecast.Answered, true
					}
				}
			}
			if !found {
				t.Fatalf("protocol 3: no Devin row for %s: %s", model, body)
			}
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("answered names %v, want []", got)
				}
			} else if len(got) != 1 || got[0] != c.want {
				t.Fatalf("answered names %v, want [%s]", got, c.want)
			}
			legacy := reviewGet(t, h, "/v1/models?include=accounts", sentClientKey)
			if strings.Contains(string(legacy), `"accounts"`) || strings.Contains(string(legacy), `"answered"`) {
				t.Fatalf("legacy ?include=accounts leaked extension fields: %s", legacy)
			}
		})
	}
}
