package cliproxy

import (
	"io"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

const keeperRoutingConfig = `api-keys:
  openai-compatibility:
    - name: provimux-test-router
      base-url: https://openrouter.ai/api/v1
      models:
        - name: provimux-test-lab/provimux-test-routed
          alias: provimux-test-router
      keys:
        - api-key: sk-provimux-test-router
    - name: provimux-test-kimi
      base-url: https://api.moonshot.ai/v1
      models:
        - name: provimux-test-kimi-sent
          alias: provimux-test-kimi
      keys:
        - api-key: sk-provimux-test-kimi
models:
  answered-by: true
`

// A payload rule that can choose OpenRouter's route takes the keeper pin off the OpenRouter account's row, whatever
// else the row states, and refuses a guarded request before it is sent. It leaves a Moonshot account's pin, whose
// upstream has no such field, and a rule for another protocol leaves both.
func TestProvimuxKeeperPinRoutingRules(t *testing.T) {
	const routed, direct = "provimux-test-router", "provimux-test-kimi"
	g := newReachHarness(t, keeperRoutingConfig)
	sends := 0
	reviewSet(g.sentHarness, reviewRT(func(r *http.Request) (*http.Response, error) {
		_, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
		sends++
		return reviewOK(r, `{"id":"fixture","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`, "application/json"), nil
	}))
	account := func(t *testing.T, model string) ojson.Result {
		t.Helper()
		rows := ojson.GetBytes(reviewGetV3(t, g.sentHarness, "/v1/models", sentClientKey), `data.#(id=="`+model+`").accounts`).Array()
		if len(rows) != 1 {
			t.Fatalf("%s: %d account rows", model, len(rows))
		}
		return rows[0]
	}
	every := reachModel("*", "openai")
	for _, tc := range []struct {
		name, rules string
		pinned      bool
	}{
		{"no rule", "", true},
		{"provider order", reachRule("default", every, "params:\n          provider.order: [\"anthropic\"]\n"), false},
		{"provider object", reachRule("override", every, "params:\n          provider: {\"allow_fallbacks\": false}\n"), false},
		{"provider raw", reachRule("override-raw", every, "params:\n          provider: '{\"sort\":\"price\"}'\n"), false},
		{"provider for any protocol", reachRule("default", reachModel("*", ""), "params:\n          provider.order: [\"anthropic\"]\n"), false},
		{"fallback models", reachRule("default", every, "params:\n          models: [\"lab/other\"]\n"), false},
		{"plugins", reachRule("default", every, "params:\n          plugins: [{\"id\": \"web\"}]\n"), false},
		{"preset", reachRule("default", every, "params:\n          preset: \"@preset/fixture\"\n"), false},
		{"route", reachRule("default", every, "params:\n          route: \"sort\"\n"), false},
		{"provider order after a colon", reachRule("default", every, "params:\n          \":provider.order\": [\"anthropic\"]\n"), false},
		{"preset after a colon", reachRule("override", every, "params:\n          \":preset\": \"@preset/fixture\"\n"), false},
		{"provider for another protocol", reachRule("default", reachModel("*", "claude"), "params:\n          provider.order: [\"anthropic\"]\n"), true},
		{"a rule that routes nothing", reachRule("default", every, "params:\n          metadata.provider: \"x\"\n"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.t = t
			g.rules(tc.rules)
			want := "[]"
			if tc.pinned {
				want = `["responses"]`
			}
			if row := account(t, routed); row.Get("keeper_pin").Raw != want || row.Get("forecast.adds").Raw != "{}" {
				t.Errorf("OpenRouter row %s, want keeper_pin %s", row.Raw, want)
			}
			if row := account(t, direct); row.Get("keeper_pin").Raw != `["responses"]` {
				t.Errorf("Moonshot row %s", row.Raw)
			}
			header := http.Header{"X-Client-Request-Id": {"provimux-test-routing"}, handlers.ProvimuxProtocolHeader: {"3"}}
			body := `{"model":"` + routed + `","input":"provimux-test question"}`
			answer := g.post("/v1/responses", body, header)
			receipt := ojson.Get(answer.body, handlers.ProvimuxAnsweredAttemptField)
			if answer.status != http.StatusOK || receipt.Get("entry").String() != "openrouter/provimux-test-lab/provimux-test-routed" {
				t.Fatalf("ordinary answer %d: %s", answer.status, answer.body)
			}
			header.Set(keeperpin.Header, receipt.Get("account").String()+`; entry="`+receipt.Get("entry").String()+`"`)
			before := sends
			answer = g.post(keeperpin.ResponsesPath, body, header)
			if tc.pinned && (answer.status != http.StatusOK || sends != before+1) || !tc.pinned && (answer.status != http.StatusPreconditionFailed || sends != before) {
				t.Errorf("guarded answer %d after %d sends, pinned=%v: %s", answer.status, sends-before, tc.pinned, answer.body)
			}
		})
	}
}
