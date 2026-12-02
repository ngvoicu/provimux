package cliproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: adds is null only on the rows a request of which a payload rule that can reach the cache fields can apply
// to (provimuxPayloadMayReachCache). Each case puts its rules in force by a reload, reads adds for every row in both
// lists (include=entries and model-routes, which must agree), then sends one ordinary request per row and compares
// the cache fields the gateway sends upstream with those of the same request sent before any rule was in force:
//
//   - a row that states a value: the cache fields on the wire are exactly those of the request with no rule (no rule
//     touched them), and a row stating the hour carries it on every breakpoint;
//   - a row that states null: the rule really changed them, unless the case lists the row as one where the statement
//     is null because the gateway cannot tell in advance (then the test says which request form the rule reaches).

// reachAccounts adds to the matrix a Claude key with Claude Code's fingerprint whose token is the Claude login's (the
// login then takes the fingerprint: within the plan it states the hour), and two Meta key models: one whose name in
// the list is not a Muse model's but whose upstream model is, one the reverse.
func reachConfig() string {
	cfg := strings.Replace(sentMatrixConfig, "api-keys:\n  claude:\n", `api-keys:
  claude:
    - name: provimux-test-claude-fp
      models:
        - name: provimux-test-claude-fp-sent
          alias: provimux-test-claude-fp
      keys:
        - api-key: provimux-test-claude-token
          fingerprint-profile: claude-code-cli
`, 1)
	return strings.Replace(cfg, `        - name: provimux-test-meta-key-sent
          alias: provimux-test-meta-key
`, `        - name: provimux-test-meta-key-sent
          alias: provimux-test-meta-key
        - name: muse-provimux-test-upstream
          alias: provimux-test-meta-alias
        - name: provimux-test-meta-plain-sent
          alias: muse-provimux-test-alias
`, 1) + "models:\n  answered-by: true\n"
}

// reachRow is one row of the list: its model, and the ordinary request sent for it.
type reachRow struct {
	model, path string
}

var reachRows = map[string]reachRow{
	"Claude login":            {"provimux-test-claude-login", "/v1/messages"},
	"Anthropic key":           {"provimux-test-claude-key", "/v1/messages"},
	"Codex login":             {"provimux-test-codex-login", "/v1/responses"},
	"OpenAI key":              {"provimux-test-codex-key", "/v1/responses"},
	"OpenRouter key":          {"provimux-test-router", "/v1/responses"},
	"Meta login, Muse":        {"muse-provimux-test", "/v1/responses"},
	"Meta key":                {"provimux-test-meta-key", "/v1/responses"},
	"Meta key, Muse upstream": {"provimux-test-meta-alias", "/v1/responses"},
	"Meta key, Muse alias":    {"muse-provimux-test-alias", "/v1/responses"},
}

// reachBody is an ordinary turn for model in the protocol of path; the Responses one asks for a 12-hour cache.
func reachBody(model, path string) string {
	if path == "/v1/messages" {
		return fmt.Sprintf(`{"model":%q,"max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, model)
	}
	return fmt.Sprintf(`{"model":%q,"input":"provimux-test question","prompt_cache_options":{"ttl":"12h"}}`, model)
}

// reachGateway is the harness, its accounts, and the cache fields each row's request carried with no rule in force.
type reachGateway struct {
	*sentHarness
	t        *testing.T
	wire     []string
	baseline map[string]string
	logins   map[string]*coreauth.Auth // by the model the fixture puts on each
}

func newReachGateway(t *testing.T) *reachGateway {
	t.Helper()
	h := newSentHarness(t, reachConfig())
	logins := sentLogins(t, h)
	far := sentFar()
	muse := h.register(&coreauth.Auth{ID: "provimux-test-meta-muse.json", FileName: "provimux-test-meta-muse.json", Provider: "meta", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/provimux-test-meta-muse.json", "source": "/provimux-test/auths/provimux-test-meta-muse.json"},
		Metadata:   map[string]any{"type": "meta", "api_key": "provimux-test-meta-muse-token", "user_email": "muse@provimux-test.invalid", "expired": far}}, "muse-provimux-test")
	g := &reachGateway{sentHarness: h, t: t, logins: map[string]*coreauth.Auth{
		"provimux-test-claude-login": logins["claude"], "provimux-test-codex-login": logins["codex"], "muse-provimux-test": muse}}
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if !strings.Contains(r.URL.Path, "token") {
			g.wire = append(g.wire, string(body))
		}
		return h.stand.RoundTrip(r)
	}))
	g.rules("")
	g.baseline = map[string]string{}
	for name, row := range reachRows {
		g.baseline[name] = reachCacheFields(t, g.send(row.model, row.path))
		if name == "Claude login" && !strings.Contains(g.baseline[name], `"1h"`) {
			t.Fatalf("fixture: the Claude login's turn carries no hour: %s", g.baseline[name])
		}
	}
	return g
}

// rules puts the payload rules of yaml (a requests: block, or "" for none) in force, as a reload does.
func (g *reachGateway) rules(yaml string) {
	g.t.Helper()
	parsed, err := internalconfig.ParseConfigBytes([]byte("config-version: 8\n" + yaml))
	if err != nil {
		g.t.Fatalf("rules %q: %v", yaml, err)
	}
	next := g.service.currentConfig().CloneForRuntime()
	next.Payload = parsed.Payload
	g.service.applyWatcherConfigUpdate(next)
	// A reload registers each login's models from its provider's catalog, where the fixture's names are not: put
	// them back, as a login that serves them has them.
	for model, login := range g.logins {
		registry.GetGlobalRegistry().RegisterClient(login.ID, login.Provider, []*registry.ModelInfo{{ID: model, Object: "model", OwnedBy: "provimux-test"}})
	}
	if got := g.service.currentConfig().Payload; len(got.Default)+len(got.DefaultRaw)+len(got.Override)+len(got.OverrideRaw)+len(got.Filter)+len(got.Replace) !=
		len(parsed.Payload.Default)+len(parsed.Payload.DefaultRaw)+len(parsed.Payload.Override)+len(parsed.Payload.OverrideRaw)+len(parsed.Payload.Filter)+len(parsed.Payload.Replace) {
		g.t.Fatalf("fixture: the reload did not put the rules in force: %+v", got)
	}
}

// send sends one ordinary request for model and returns the body that left the gateway.
func (g *reachGateway) send(model, path string) string {
	g.t.Helper()
	g.wire = nil
	answer := g.post(path, reachBody(model, path), nil)
	if answer.status != http.StatusOK || len(g.wire) == 0 {
		g.t.Fatalf("%s: HTTP %d, sent %d: %s", model, answer.status, len(g.wire), answer.body)
	}
	return g.wire[len(g.wire)-1]
}

// listed is the adds both lists state on the rows of model (all of them alike), null or creditsAddsString's form.
func (g *reachGateway) listed(model string) string {
	g.t.Helper()
	text := func(raw moejson.RawMessage) string {
		if strings.TrimSpace(string(raw)) == "null" {
			return "null"
		}
		var adds map[string]string
		if err := moejson.Unmarshal(raw, &adds); err != nil {
			g.t.Fatalf("adds %s: %v", raw, err)
		}
		return creditsAddsString(adds)
	}
	var entries struct {
		Data []struct {
			ID       string `json:"id"`
			Accounts []struct {
				Account string             `json:"account"`
				Adds    moejson.RawMessage `json:"adds"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := moejson.Unmarshal(reviewGet(g.t, g.sentHarness, "/v1/models?include=entries", sentClientKey), &entries); err != nil {
		g.t.Fatal(err)
	}
	var routes struct {
		Models []struct {
			ID     string `json:"id"`
			Routes []struct {
				Account string             `json:"account"`
				Adds    moejson.RawMessage `json:"adds"`
			} `json:"routes"`
		} `json:"models"`
	}
	if err := moejson.Unmarshal(reviewGet(g.t, g.sentHarness, "/v8/management/provimux/model-routes", namesManagementKey), &routes); err != nil {
		g.t.Fatal(err)
	}
	var seen []string
	for _, m := range entries.Data {
		for _, row := range m.Accounts {
			if m.ID == model && row.Account != "" {
				seen = append(seen, text(row.Adds))
			}
		}
	}
	listed := len(seen)
	for _, m := range routes.Models {
		for _, row := range m.Routes {
			if m.ID == model && row.Account != "" {
				seen = append(seen, text(row.Adds))
			}
		}
	}
	if listed == 0 || len(seen) == listed {
		g.t.Fatalf("%s: rows missing from a list: %v", model, seen)
	}
	for _, s := range seen {
		if s != seen[0] {
			g.t.Fatalf("%s: the rows state two adds: %v", model, seen)
		}
	}
	return seen[0]
}

// check states and sends each row: want is the adds of each row ({} where not named); unproven names the null rows
// whose ordinary request the rule does not reach (null because the gateway cannot tell in advance).
func (g *reachGateway) check(want map[string]string, unproven ...string) {
	g.t.Helper()
	names := make([]string, 0, len(reachRows))
	for name := range reachRows {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		row := reachRows[name]
		expect, ok := want[name]
		if !ok {
			expect = "{}"
		}
		if got := g.listed(row.model); got != expect {
			g.t.Fatalf("%s (%s): adds %s, want %s", name, row.model, got, expect)
		}
		wire := g.send(row.model, row.path)
		fields := reachCacheFields(g.t, wire)
		switch {
		case expect != "null":
			if fields != g.baseline[name] {
				g.t.Fatalf("%s: adds states %s, yet a rule changed the cache fields on the wire:\n got  %s\n with no rule %s", name, expect, fields, g.baseline[name])
			}
			if expect == `{"cache.retention":"1h"}` {
				points := creditsBreakpoints(g.t, wire)
				if len(points) == 0 {
					g.t.Fatalf("%s: adds states the hour, the wire has no breakpoint: %s", name, wire)
				}
				for i, point := range points {
					if point != "1h" {
						g.t.Fatalf("%s: adds states the hour, breakpoint %d carries %q: %s", name, i, point, wire)
					}
				}
			}
		case contains(unproven, name):
			if fields != g.baseline[name] {
				g.t.Fatalf("%s: listed as one the rule does not reach on an ordinary request, but it changed the cache fields: %s", name, fields)
			}
		default:
			if fields == g.baseline[name] {
				g.t.Fatalf("%s: adds states null, but the rule left the cache fields as they were: %s", name, fields)
			}
		}
	}
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// reachCacheFields is every cache field of a body (provimuxCacheFields, by key at any depth), with its path, sorted.
func reachCacheFields(t *testing.T, wire string) string {
	t.Helper()
	var body any
	if err := json.Unmarshal([]byte(wire), &body); err != nil {
		t.Fatalf("the wire is no JSON: %v: %s", err, wire)
	}
	var out []string
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch typed := node.(type) {
		case map[string]any:
			for key, value := range typed {
				if provimuxCacheFields[strings.ToLower(key)] {
					raw, _ := json.Marshal(value)
					out = append(out, path+key+"="+string(raw))
					continue
				}
				walk(path+key+".", value)
			}
		case []any:
			for i, value := range typed {
				walk(fmt.Sprintf("%s%d.", path, i), value)
			}
		}
	}
	walk("", body)
	sort.Strings(out)
	return "[" + strings.Join(out, " ") + "]"
}

// reachRule is one rule of kind with its model entries and params, as YAML under requests.payload.
func reachRule(kind, models, params string) string {
	rule := "requests:\n  payload:\n    " + kind + ":\n      - "
	if models != "" {
		rule += "models:\n" + models + "        "
	}
	return rule + params
}

// reachModel is a model entry of a rule: a name pattern and, unless "", a protocol.
func reachModel(name, protocol string) string {
	entry := fmt.Sprintf("          - name: %q\n", name)
	if protocol != "" {
		entry += fmt.Sprintf("            protocol: %q\n", protocol)
	}
	return entry
}

const reachRetention24h = "params:\n          prompt_cache_retention: \"24h\"\n"

const hour = `{"cache.retention":"1h"}`

// The owner's case: one rule for Meta's Muse models. The Claude login within the plan states the hour, the Anthropic
// key, the Codex login, the OpenAI key and every other row {}; the Meta account on a Muse model states null and its
// request goes out with the rule's 24h.
func TestProvimuxAddsReachTheOwnersRule(t *testing.T) {
	g := newReachGateway(t)
	g.rules(`requests:
  payload:
    override:
      - models:
          - name: "muse-*"
            protocol: "meta"
        params:
          prompt_cache_retention: "24h"
`)
	g.check(map[string]string{"Claude login": hour, "Meta login, Muse": "null", "Meta key, Muse upstream": "null", "Meta key, Muse alias": "null"})
	if got := reachCacheFields(t, g.send("muse-provimux-test", "/v1/responses")); !strings.Contains(got, `prompt_cache_retention="24h"`) {
		t.Fatalf("the Muse request does not carry the rule's 24h: %s", got)
	}
}

// Reach by name: a pattern matches some models and not others; a model whose upstream name matches while its list
// name does not, and the reverse; a name a client can ask in another case or with a thinking suffix.
func TestProvimuxAddsReachByName(t *testing.T) {
	g := newReachGateway(t)
	t.Run("a pattern over the Codex models", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("provimux-test-codex-*", ""), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "Codex login": "null", "OpenAI key": "null"})
	})
	t.Run("the upstream name only", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("provimux-test-codex-sent", ""), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "OpenAI key": "null"})
	})
	t.Run("the list name only", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("provimux-test-codex-key", ""), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "OpenAI key": "null"})
	})
	t.Run("Muse models, upstream or list name", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("muse-*", ""), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "Meta login, Muse": "null", "Meta key, Muse upstream": "null", "Meta key, Muse alias": "null"})
	})
	t.Run("the name in another case", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("PROVIMUX-TEST-CODEX-KEY", ""), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "OpenAI key": "null"}, "OpenAI key")
		g.reachedAs("PROVIMUX-TEST-CODEX-KEY")
	})
	t.Run("the name with a thinking suffix", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("provimux-test-codex-key(*", ""), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "OpenAI key": "null"}, "OpenAI key")
		g.reachedAs("provimux-test-codex-key(high)")
	})
}

// reachedAs sends the OpenAI key's request under the name a client asked (another case, a thinking suffix): the
// gateway routes it to the row's account and the rule reaches it, so the row's null is a real one.
func (g *reachGateway) reachedAs(model string) {
	g.t.Helper()
	g.wire = nil
	answer := g.post("/v1/responses", reachBody(model, "/v1/responses"), nil)
	if answer.status != http.StatusOK || len(g.wire) == 0 {
		g.t.Fatalf("%s: not routed (HTTP %d): %s", model, answer.status, answer.body)
	}
	if fields := reachCacheFields(g.t, g.wire[len(g.wire)-1]); !strings.Contains(fields, `prompt_cache_retention="24h"`) {
		g.t.Fatalf("%s: routed, and the rule did not reach it: %s", model, fields)
	}
}

// Reach by protocol: the same pattern with and without a protocol; an account kind whose protocol differs from the
// rule's states its own value. Codex's image paths pass "openai": a rule for "openai" is null on the Codex rows,
// though an ordinary turn passes "codex".
func TestProvimuxAddsReachByProtocol(t *testing.T) {
	g := newReachGateway(t)
	for _, c := range []struct {
		protocol string
		want     map[string]string
		unproven []string
	}{
		// The Meta key's Muse alias stands for provimux-test-meta-plain-sent, which the pattern matches.
		{"", map[string]string{"Claude login": "null", "Anthropic key": "null", "Codex login": "null", "OpenAI key": "null", "OpenRouter key": "null",
			"Meta key": "null", "Meta key, Muse upstream": "null", "Meta key, Muse alias": "null"}, nil},
		{"claude", map[string]string{"Claude login": "null", "Anthropic key": "null"}, nil},
		{"codex", map[string]string{"Claude login": hour, "Codex login": "null", "OpenAI key": "null"}, nil},
		{"openai", map[string]string{"Claude login": hour, "OpenRouter key": "null", "Codex login": "null", "OpenAI key": "null"}, []string{"Codex login", "OpenAI key"}},
		{"meta", map[string]string{"Claude login": hour, "Meta key": "null", "Meta key, Muse upstream": "null", "Meta key, Muse alias": "null"}, nil},
		{"gemini", map[string]string{"Claude login": hour}, nil},
	} {
		t.Run("protocol "+c.protocol, func(t *testing.T) {
			g.t = t
			g.rules(reachRule("override", reachModel("provimux-test-*", c.protocol), reachRetention24h))
			g.check(c.want, c.unproven...)
		})
	}
}

// Unrestricted: a match-all wildcard reaches every row, and every row states null. A rule with no model entry is read
// the same, though the executors apply it to no request (payloadModelRulesMatchDoc matches no entry there): the test
// shows that on the wire.
func TestProvimuxAddsReachUnrestricted(t *testing.T) {
	g := newReachGateway(t)
	all := map[string]string{}
	for name := range reachRows {
		all[name] = "null"
	}
	t.Run("a match-all wildcard", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("*", ""), reachRetention24h))
		g.check(all)
	})
	t.Run("no model entry", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", "", reachRetention24h))
		names := make([]string, 0, len(all))
		for name := range all {
			names = append(names, name)
		}
		g.check(all, names...)
	})
}

// Every kind of rule whose path can reach a cache field, limited to the Codex models over Codex's protocol: the
// Codex rows state null and their requests change; the Claude login keeps the hour and the others {}, their requests
// untouched. A rule beside the cache fields (metadata.throttle_group) on every model changes no statement.
func TestProvimuxAddsReachEveryRuleKind(t *testing.T) {
	g := newReachGateway(t)
	codex := reachModel("provimux-test-codex-*", "codex")
	// The Codex login's requests carry no prompt_cache_options (its executor sends none to ChatGPT's backend), so a rule
	// that removes or rewrites the client's has nothing to change there; the path can reach a cache field, so the
	// row states null all the same.
	for _, c := range []struct {
		name, rules string
		unproven    []string
	}{
		{"default", reachRule("default", codex, reachRetention24h), nil},
		{"default-raw", reachRule("default-raw", codex, "params:\n          prompt_cache_retention: '\"24h\"'\n"), nil},
		{"override", reachRule("override", codex, "params:\n          \"prompt_cache_options.ttl\": 30m\n"), nil},
		{"override-raw", reachRule("override-raw", codex, "params:\n          prompt_cache_options: '{\"ttl\":\"30m\"}'\n"), nil},
		{"filter", reachRule("filter", codex, "params:\n          - prompt_cache_options\n"), []string{"Codex login"}},
		{"replace by path", reachRule("replace", codex, "target:\n          paths:\n            - prompt_cache_options.ttl\n        replacements:\n          - \"12h\": \"30m\"\n"), []string{"Codex login"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g.t = t
			g.rules(c.rules)
			g.check(map[string]string{"Claude login": hour, "Codex login": "null", "OpenAI key": "null"}, c.unproven...)
		})
	}
	t.Run("metadata.throttle_group on every model", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("*", ""), "params:\n          \"metadata.throttle_group\": low\n"))
		g.check(map[string]string{"Claude login": hour})
	})
}

// A reload: the statement follows the rules in force on the next list, both ways.
func TestProvimuxAddsReachFollowsAReload(t *testing.T) {
	g := newReachGateway(t)
	owners := reachRule("override", reachModel("muse-*", "meta"), reachRetention24h)
	g.check(map[string]string{"Claude login": hour})
	g.rules(owners)
	g.check(map[string]string{"Claude login": hour, "Meta login, Muse": "null", "Meta key, Muse upstream": "null", "Meta key, Muse alias": "null"})
	g.rules(reachRule("override", reachModel("provimux-test-claude-*", "claude"), reachRetention24h))
	g.check(map[string]string{"Claude login": "null", "Anthropic key": "null"})
	g.rules("")
	g.check(map[string]string{"Claude login": hour})
}

// The selector is the executors' own (linked), and what it is asked covers the forms a client can send.
func TestProvimuxPayloadEntriesMayMatch(t *testing.T) {
	entry := func(name, protocol string) []internalconfig.PayloadModelRule {
		return []internalconfig.PayloadModelRule{{Name: name, Protocol: protocol}}
	}
	names := []string{"claude-opus-test", "provimux-test-sent"}
	for _, c := range []struct {
		entries   []internalconfig.PayloadModelRule
		protocols []string
		known     bool
		want      bool
	}{
		{entry("muse-*", "meta"), []string{"claude"}, true, false},
		{entry("muse-*", ""), []string{"claude"}, true, false},
		{entry("muse-*", "meta"), []string{"meta"}, true, false},
		{entry("claude-*", "meta"), []string{"claude"}, true, false},
		{entry("claude-*", "claude"), []string{"claude"}, true, true},
		{entry("claude-*", ""), []string{"claude"}, true, true},
		{entry("claude-*", "Claude"), []string{"claude"}, true, true},
		{entry("claude-*", "meta"), []string{""}, true, true}, // a protocol not known: any
		{entry("*-sent", ""), []string{"codex"}, true, true},  // the upstream name
		{entry("CLAUDE-OPUS-*", ""), []string{"claude"}, true, true},
		{entry("*)", ""), []string{"claude"}, true, true}, // a suffix only
		{entry("*(high)", "meta"), []string{"claude"}, true, false},
		{entry("claude-opus-test(*", ""), []string{"claude"}, true, true},
		{entry("claude-opus(*", ""), []string{"claude"}, true, false},
		{entry("claude-opus-test(high)", ""), []string{"claude"}, true, true},
		{entry("muse-*(*", ""), []string{"claude"}, true, false},
		{entry("claude-opus-test-max(high)", ""), []string{"claude"}, true, false},
		{entry("Claude-Opus-Test(*", ""), []string{"claude"}, true, true},
		{entry("claude-opus-test*high*", ""), []string{"claude"}, true, true},
		{entry("claude-opus-testhigh", ""), []string{"claude"}, true, false},
		{entry("*", ""), []string{"claude"}, true, true},
		{nil, []string{"claude"}, true, true},
		{entry("", ""), []string{"claude"}, true, true},
		{entry("gemini-*", ""), []string{"gemini"}, false, true}, // names not known: any
		{entry("gemini-*", "codex"), []string{"gemini"}, false, false},
		{[]internalconfig.PayloadModelRule{{Name: "claude-*", FromProtocol: "gemini", Headers: map[string]string{"X-Tier": "prod"}}}, []string{"claude"}, true, true},
	} {
		lower := make([]string, len(names))
		for i, n := range names {
			lower[i] = strings.ToLower(n)
		}
		if got := provimuxPayloadEntriesMayMatch(c.entries, lower, c.protocols, c.known); got != c.want {
			t.Errorf("%+v on %v: %v, want %v", c.entries, c.protocols, got, c.want)
		}
	}
}
