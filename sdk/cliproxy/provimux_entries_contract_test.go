package cliproxy

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	moejson "github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	claudemodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/claude/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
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
	"Devin: its request id, the model in Devin's catalog":         true,
	"Devin, an effort variant: the same model in Devin's catalog": true,

	"a Google AI Ultra login":                              true,
	"a Google AI Ultra login, a stream":                    true,
	"a Google AI Ultra login, the Responses API, a stream": true,
	"a Google AI Ultra login, the Interactions API":        true,
}

// The expected entry is what the answer then names, on every route where it is stated (including Devin once the held
// catalog maps every standard non-fast effort variant to the same entry, as provimuxDefaultDevinCatalog does for
// swe-2-1); and it is stated nowhere a choice is left to the executor (Antigravity's variant, Vertex's route,
// Copilot's id, Meta's base URL) or the map has no row (a Meta key, a house host, Kimi).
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
	if row := rows["swe-2-1 "+logins["devin"].ProvimuxAccountMarker()]; row == nil || row["expected"] != "devin/swe-2-1" {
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

// Unnegotiated native model lists (OpenAI, Claude, Grok, Gemini, and Codex ?client_version=cpa) use stock
// serializers directly from registry/configured model metadata and are never overridden by readings lookups,
// whether readings offers are present, absent, or undisclosed. Negotiated X-Provimux-Protocol: 3 still returns
// gateway_protocol: 3 and accounts[].forecast cleanly.
func TestProvimuxUnnegotiatedNativeModelListsMatchStock(t *testing.T) {
	cfg := `api-keys:
  claude:
    - name: provimux-test-claude
      models:
        - name: provimux-test-claude-sent
          alias: provimux-test-claude-key
          max-context-length: 123456
      keys:
        - api-key: sk-provimux-test-claude-key
  openai-compatibility:
    - name: provimux-test-house
      base-url: https://llm.provimux-test.example/v1
      models:
        - name: provimux-test-house-sent
          alias: provimux-test-house
          max-context-length: 123456
      keys:
        - api-key: sk-provimux-test-house
models:
  answered-by: true
  published-lists: true
`
	g := newFiguresGatewayWith(t, cfg)
	reg := registry.GetGlobalRegistry()
	const explicitClient = "provimux-parity-explicit-client"
	reg.RegisterClient(explicitClient, "openai", []*registry.ModelInfo{{
		ID:                  "provimux-parity-explicit",
		DisplayName:         "Explicit Parity Model",
		Object:              "model",
		Created:             1700000000,
		OwnedBy:             "fixture",
		ContextLength:       123456,
		MaxContextLength:    123456,
		MaxCompletionTokens: 4567,
		Thinking:            &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}},
	}})
	t.Cleanup(func() { reg.UnregisterClient(explicitClient) })

	getRaw := func(path string, header http.Header) (int, []byte) {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, g.server.URL+path, nil)
		for k, vs := range header {
			request.Header[k] = vs
		}
		request.Header.Set("Authorization", "Bearer "+sentClientKey)
		response, err := g.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, body
	}

	type probe struct {
		name   string
		path   string
		header http.Header
	}
	probes := []probe{
		{name: "openai", path: "/v1/models"},
		// date-safe: Anthropic's API version string, not a time.
		{name: "claude", path: "/v1/models", header: http.Header{"Anthropic-Version": []string{"2023-06-01"}}},
		{name: "grok", path: "/v1/models", header: http.Header{"User-Agent": []string{"grok-shell/0.2.119 (macos; aarch64)"}}},
		{name: "gemini", path: "/v1beta/models"},
		{name: "gemini_get", path: "/v1beta/models/provimux-parity-explicit"},
		{name: "codex_cpa", path: "/v1/models?client_version=cpa"},
	}

	// Build a conflicting readings catalog (999999/88888, levels=["minimal"]) so any readings override
	// on an unnegotiated response would immediately diverge from stock registry/config values.
	altWin, altOut := 999999, 88888
	altReading := provimuxTestReading("anthropic", "provimux-test-claude-sent", &altWin, &altOut)
	altReading.APIs = map[string]readings.API{"responses": {EffortLevels: []string{"minimal"}}}
	altReading.Modalities.Input = []string{"text"}
	altCatalog := provimuxBuildTestCatalog(t, readings.ProviderReadings{
		Provider: "anthropic",
		Readings: []readings.Reading{altReading},
	})

	captured := map[string]map[string][]byte{}
	for _, state := range []struct {
		name  string
		setup func()
	}{
		{
			name: "offers_present",
			setup: func() {
				g.apply(func(m *config.ModelCatalogs) {
					m.PublishedLists = new(true)
					m.AnsweredBy = new(true)
				})
				provimuxSetTestCatalog(t, g.sentHarness, altCatalog)
			},
		},
		{
			name: "offers_absent",
			setup: func() {
				g.apply(func(m *config.ModelCatalogs) {
					m.PublishedLists = new(true)
					m.AnsweredBy = new(true)
				})
				provimuxSetTestCatalog(t, g.sentHarness, nil)
			},
		},
		{
			name: "undisclosed",
			setup: func() {
				g.apply(func(m *config.ModelCatalogs) {
					m.PublishedLists = new(false)
					m.AnsweredBy = new(false)
				})
				provimuxSetTestCatalog(t, g.sentHarness, altCatalog)
			},
		},
	} {
		state.setup()
		captured[state.name] = map[string][]byte{}
		for _, p := range probes {
			status, body := getRaw(p.path, p.header)
			if status != http.StatusOK {
				t.Fatalf("%s/%s: HTTP %d %s", state.name, p.name, status, body)
			}
			captured[state.name][p.name] = body
		}

		// Negotiated X-Provimux-Protocol: 3 keeps gateway_protocol: 3 and accounts[].forecast in every state.
		v3Status, v3Body := getRaw("/v1/models", http.Header{handlers.ProvimuxProtocolHeader: []string{"3"}})
		if v3Status != http.StatusOK {
			t.Fatalf("%s/protocol3: HTTP %d %s", state.name, v3Status, v3Body)
		}
		var v3 struct {
			GatewayProtocol int `json:"gateway_protocol"`
			Data            []struct {
				ID       string `json:"id"`
				Accounts []struct {
					Provider string         `json:"provider"`
					Forecast map[string]any `json:"forecast"`
				} `json:"accounts"`
			} `json:"data"`
		}
		if err := moejson.Unmarshal(v3Body, &v3); err != nil || v3.GatewayProtocol != 3 {
			t.Fatalf("%s/protocol3: decode %v, body=%s", state.name, err, v3Body)
		}
		foundClaudeV3 := false
		for _, m := range v3.Data {
			if m.ID != "provimux-test-claude-key" {
				continue
			}
			for _, acct := range m.Accounts {
				if acct.Provider == "claude" {
					foundClaudeV3 = true
					if state.name == "undisclosed" {
						if acct.Forecast != nil {
							t.Fatalf("%s/protocol3: expected forecast=null when undisclosed, got %v", state.name, acct.Forecast)
						}
					} else if acct.Forecast == nil || acct.Forecast["expected"] != "anthropic/provimux-test-claude-sent" {
						t.Fatalf("%s/protocol3: forecast=%v", state.name, acct.Forecast)
					}
				}
			}
		}
		if !foundClaudeV3 {
			t.Fatalf("%s/protocol3: missing provimux-test-claude-key claude account row: %s", state.name, v3Body)
		}
	}

	// Unnegotiated native lists must match across offers_present, offers_absent, and undisclosed.
	// OpenAI and Gemini build from a Go map so canonicalize slice order by ID/name while comparing
	// every field byte-for-byte; Claude, Grok, Gemini detail, and Codex are deterministic.
	canonicalize := func(name string, raw []byte) string {
		t.Helper()
		var listKey, itemKey string
		switch name {
		case "openai":
			listKey, itemKey = "data", "id"
		case "gemini":
			listKey, itemKey = "models", "name"
		case "codex_cpa":
			listKey, itemKey = "models", "slug"
		default:
			return string(raw)
		}
		var doc map[string]any
		if err := moejson.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", name, err)
		}
		items, _ := doc[listKey].([]any)
		sort.Slice(items, func(i, j int) bool {
			mi, _ := items[i].(map[string]any)
			mj, _ := items[j].(map[string]any)
			si, _ := mi[itemKey].(string)
			sj, _ := mj[itemKey].(string)
			return si < sj
		})
		out, err := moejson.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		return string(out)
	}
	// The config's own models take their created time from the clock each time the config is applied, and every
	// state above applies it again: a run that crosses a second boundary sees them differ there and nowhere else.
	// Mask that one stamp (created, or Claude's created_at) on those entries in every probe; the registry fixture's
	// fixed created value is still compared byte for byte.
	configModels := map[string]bool{}
	for _, id := range []string{"provimux-test-claude-key", "provimux-test-house"} {
		configModels[id] = true
		configModels[claudemodels.EnsureClaudeModelIDPrefix(id)] = true
		configModels["models/"+id] = true
	}
	maskConfigClock := func(name string, raw []byte) []byte {
		t.Helper()
		doc := ojson.NewDoc(raw)
		for _, listKey := range []string{"data", "models"} {
			for i, item := range ojson.GetBytes(raw, listKey).Array() {
				configModel := false
				for _, key := range []string{"id", "slug", "name"} {
					configModel = configModel || configModels[item.Get(key).String()]
				}
				if !configModel {
					continue
				}
				for _, field := range []string{"created", "created_at"} {
					if !item.Get(field).Exists() {
						continue
					}
					if err := doc.Set(fmt.Sprintf("%s.%d.%s", listKey, i, field), "clock"); err != nil {
						t.Fatalf("mask %s %s.%d.%s: %v", name, listKey, i, field, err)
					}
				}
			}
		}
		return doc.Bytes()
	}
	for _, p := range probes {
		base := canonicalize(p.name, maskConfigClock(p.name, captured["offers_present"][p.name]))
		for _, other := range []string{"offers_absent", "undisclosed"} {
			if got := canonicalize(p.name, maskConfigClock(p.name, captured[other][p.name])); got != base {
				t.Fatalf("%s diverged between offers_present and %s:\npresent: %s\n%s: %s", p.name, other, base, other, got)
			}
		}
	}

	findItem := func(body []byte, listField, key, want string) map[string]any {
		t.Helper()
		var parsed map[string]any
		if err := moejson.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("unmarshal %s: %v", listField, err)
		}
		items, _ := parsed[listField].([]any)
		for _, item := range items {
			if m, ok := item.(map[string]any); ok && m[key] == want {
				return m
			}
		}
		t.Fatalf("missing %s=%q in %s", key, want, body)
		return nil
	}

	// OpenAI: plain stock model entries with no Provimux extension fields.
	openaiModel := findItem(captured["offers_present"]["openai"], "data", "id", "provimux-test-claude-key")
	for _, forbidden := range []string{"accounts", "forecast", "gateway_protocol"} {
		if _, exists := openaiModel[forbidden]; exists {
			t.Fatalf("unnegotiated openai model contains %s: %v", forbidden, openaiModel)
		}
	}

	// Claude: retains configured 123456 input and stock 64000 default output, plus explicit 4567 output.
	claudeConfigured := findItem(captured["offers_present"]["claude"], "data", "id", claudemodels.EnsureClaudeModelIDPrefix("provimux-test-claude-key"))
	if claudeConfigured["max_input_tokens"] != float64(123456) || claudeConfigured["max_tokens"] != float64(registry.DefaultClaudeMaxOutputTokens) {
		t.Fatalf("claude configured limits = %v/%v, want 123456/%d", claudeConfigured["max_input_tokens"], claudeConfigured["max_tokens"], registry.DefaultClaudeMaxOutputTokens)
	}
	claudeHouse := findItem(captured["offers_present"]["claude"], "data", "id", claudemodels.EnsureClaudeModelIDPrefix("provimux-test-house"))
	if claudeHouse["max_input_tokens"] != float64(123456) || claudeHouse["max_tokens"] != float64(registry.DefaultClaudeMaxOutputTokens) {
		t.Fatalf("claude house limits = %v/%v, want 123456/%d", claudeHouse["max_input_tokens"], claudeHouse["max_tokens"], registry.DefaultClaudeMaxOutputTokens)
	}
	claudeExplicit := findItem(captured["offers_present"]["claude"], "data", "id", claudemodels.EnsureClaudeModelIDPrefix("provimux-parity-explicit"))
	if claudeExplicit["max_input_tokens"] != float64(123456) || claudeExplicit["max_tokens"] != float64(4567) {
		t.Fatalf("claude explicit limits = %v/%v, want 123456/4567", claudeExplicit["max_input_tokens"], claudeExplicit["max_tokens"])
	}

	// Codex (?client_version=cpa): retains configured max-context-length: 123456 on context_window & max_context_window,
	// plus explicit max_tokens and reasoning levels.
	for _, slug := range []string{"provimux-test-claude-key", "provimux-test-house", "provimux-parity-explicit"} {
		codexModel := findItem(captured["offers_present"]["codex_cpa"], "models", "slug", slug)
		if codexModel["context_window"] != float64(123456) || codexModel["max_context_window"] != float64(123456) {
			t.Fatalf("codex %s windows = %v/%v, want 123456/123456", slug, codexModel["context_window"], codexModel["max_context_window"])
		}
	}
	codexExplicit := findItem(captured["offers_present"]["codex_cpa"], "models", "slug", "provimux-parity-explicit")
	if codexExplicit["max_tokens"] != float64(4567) {
		t.Fatalf("codex explicit max_tokens = %v, want 4567", codexExplicit["max_tokens"])
	}
	if levels, _ := codexExplicit["supported_reasoning_levels"].([]any); len(levels) != 3 {
		t.Fatalf("codex explicit reasoning levels = %v, want 3 levels (low/medium/high)", codexExplicit["supported_reasoning_levels"])
	}

	// Grok: retains context_window and reasoning_efforts from registry.
	grokExplicit := findItem(captured["offers_present"]["grok"], "data", "id", "provimux-parity-explicit")
	if grokExplicit["context_window"] != float64(123456) {
		t.Fatalf("grok context_window = %v, want 123456", grokExplicit["context_window"])
	}
	if efforts, _ := grokExplicit["reasoning_efforts"].([]any); len(efforts) != 3 {
		t.Fatalf("grok reasoning_efforts = %v, want 3 efforts", grokExplicit["reasoning_efforts"])
	}
	grokConfigured := findItem(captured["offers_present"]["grok"], "data", "id", "provimux-test-claude-key")
	if grokConfigured["context_window"] != float64(123456) {
		t.Fatalf("grok configured context_window = %v, want 123456", grokConfigured["context_window"])
	}

	// Gemini list & detail: retains inputTokenLimit and outputTokenLimit from registry.
	geminiExplicit := findItem(captured["offers_present"]["gemini"], "models", "name", "models/provimux-parity-explicit")
	if geminiExplicit["inputTokenLimit"] != float64(123456) || geminiExplicit["outputTokenLimit"] != float64(4567) {
		t.Fatalf("gemini list limits = %v/%v, want 123456/4567", geminiExplicit["inputTokenLimit"], geminiExplicit["outputTokenLimit"])
	}
	var geminiDetail map[string]any
	if err := moejson.Unmarshal(captured["offers_present"]["gemini_get"], &geminiDetail); err != nil {
		t.Fatal(err)
	}
	if geminiDetail["inputTokenLimit"] != float64(123456) || geminiDetail["outputTokenLimit"] != float64(4567) {
		t.Fatalf("gemini detail limits = %v/%v, want 123456/4567", geminiDetail["inputTokenLimit"], geminiDetail["outputTokenLimit"])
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

// R8 in management model-routes: a name served by the Claude key (whose entry is expected) and by the house key (no
// entry) has unknown model-level limits in GET /v8/management/provimux/model-routes while the Claude key's own route
// keeps its entry's readings window. Unnegotiated native client lists keep their stock/registry serialization.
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
	// Unnegotiated Claude list uses stock defaults (200K/64K) when routes do not disagree on declared limits.
	// date-safe: Anthropic's API version string, not a time.
	claude := find(get("/v1/models", http.Header{"Anthropic-Version": []string{"2023-06-01"}})["data"], "id", claudemodels.EnsureClaudeModelIDPrefix(name))
	if claude["max_input_tokens"] != float64(registry.DefaultClaudeMaxInputTokens) || claude["max_tokens"] != float64(registry.DefaultClaudeMaxOutputTokens) {
		t.Fatalf("Claude format: %v", claude)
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
