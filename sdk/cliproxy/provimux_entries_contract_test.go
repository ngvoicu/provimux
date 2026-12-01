package cliproxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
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
	for name, want := range map[*coreauth.Auth]string{
		logins["claude"]:                             "1h",
		logins["claude-oat"]:                         "1h",
		sentKeyFor(t, h, "provimux-test-claude-key"): "",
		logins["codex"]:                              "",
		sentKeyFor(t, h, "provimux-test-gemini-key"): "",
		{Provider: "claude", Attributes: map[string]string{"auth_kind": "apikey", "fingerprint_profile": "claude-code-cli"}}: "1h",
	} {
		adds := coreauth.ProvimuxAdds(name)
		if adds == nil || adds["cache.retention"] != want || (want == "" && len(adds) != 0) {
			t.Fatalf("%s: adds %v, want %q", name.ID, adds, want)
		}
	}
}

// GET /v1/models?include=entries: contract 2. Every row with a marker has expected and adds; the answer says contract
// 2 and carries no figures and no value; include=accounts is unchanged.
func TestProvimuxEntriesInclude(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	logins := sentLogins(t, h)
	get := func(path string) []byte {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, h.server.URL+path, nil)
		request.Header.Set("Authorization", "Bearer "+sentClientKey)
		response, err := h.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.StatusCode, body)
		}
		return body
	}
	body := get("/v1/models?include=entries")
	figuresValidate(t, figuresContractSchemas(t), "ModelList", body)
	var list struct {
		Contract *int `json:"contract"`
		Data     []struct {
			ID       string           `json:"id"`
			Accounts []map[string]any `json:"accounts"`
		} `json:"data"`
		Figures any `json:"figures"`
	}
	if err := moejson.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if list.Contract == nil || *list.Contract != 2 || list.Figures != nil {
		t.Fatalf("contract %v figures %v", list.Contract, list.Figures)
	}
	for _, word := range []string{"price", "rely_on_s", "input_window", "max_output", "cache_write"} {
		if strings.Contains(string(body), `"`+word) {
			t.Fatalf("contract 2 passes a value (%s): %s", word, body)
		}
	}
	rows := map[string]map[string]any{}
	for _, model := range list.Data {
		for _, row := range model.Accounts {
			if _, marked := row["account"]; !marked {
				continue
			}
			if _, ok := row["expected"]; !ok {
				t.Fatalf("%s: a row with a marker has no expected: %v", model.ID, row)
			}
			if _, ok := row["adds"].(map[string]any); !ok {
				t.Fatalf("%s: a row with a marker has no adds: %v", model.ID, row)
			}
			rows[model.ID+" "+row["account"].(string)] = row
		}
	}
	claudeLogin := rows["provimux-test-claude-login "+logins["claude"].ProvimuxAccountMarker()]
	if claudeLogin == nil || claudeLogin["expected"] != "claude-subscription/provimux-test-claude-login" ||
		claudeLogin["adds"].(map[string]any)["cache.retention"] != "1h" {
		t.Fatalf("the Claude login's row: %v", claudeLogin)
	}
	key := sentKeyFor(t, h, "provimux-test-claude-key")
	if row := rows["provimux-test-claude-key "+key.ProvimuxAccountMarker()]; row == nil || row["expected"] != "anthropic/provimux-test-claude-sent" ||
		len(row["adds"].(map[string]any)) != 0 {
		t.Fatalf("the Claude key's row: %v", row)
	}
	if row := rows["swe-2-1 "+logins["devin"].ProvimuxAccountMarker()]; row == nil || row["expected"] != nil {
		t.Fatalf("the Devin login's row: %v", row)
	}
	if accounts := get("/v1/models?include=accounts"); strings.Contains(string(accounts), `"expected"`) || strings.Contains(string(accounts), `"adds"`) ||
		strings.Contains(string(accounts), `"contract"`) {
		t.Fatalf("include=accounts changed: %s", accounts)
	}
	for _, query := range []string{"include=ENTRIES", "include=accounts,entries", "include=entries&include=accounts"} {
		if other := get("/v1/models?" + query); string(other) != string(body) {
			t.Fatalf("?%s differs from include=entries:\n%s\n%s", query, other, body)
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
	want := modellists.ValuesOf([]string{"anthropic/provimux-test-claude-sent"})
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
