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
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: adds is stated only where no cache-reaching payload rule can apply to any request the account answers,
// judged by the account's kind and the protocols its executor passes, never by model names
// (provimuxPayloadMayReachCache). Each case puts its rules in force by a reload, reads adds for every row in both
// lists (include=entries and model-routes, which must agree), then sends one ordinary request per row and compares
// the cache fields the gateway sends upstream with those of the same request sent before any rule was in force:
//
//   - a row that states a value: the cache fields on the wire are exactly those of the request with no rule (no rule
//     touched them), and a row stating the hour carries it on every breakpoint;
//   - a row that states null: the rule really changed them, unless the case lists the row as one the rule leaves on
//     this request (null because the statement cannot rest on a model name or on a kind not proven on the wire).

// reachConfig adds to the matrix a Claude key with Claude Code's fingerprint whose token is the Claude login's (the
// login then takes the fingerprint: within the plan it states the hour).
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
	return cfg + "models:\n  answered-by: true\n"
}

// reachRow is one row of the list: its model, the ordinary request sent for it, and its account's kind.
type reachRow struct {
	model, path, kind string
}

var reachRows = map[string]reachRow{
	"Claude login":   {"provimux-test-claude-login", "/v1/messages", "claude"},
	"Anthropic key":  {"provimux-test-claude-key", "/v1/messages", "claude"},
	"Codex login":    {"provimux-test-codex-login", "/v1/responses", "codex"},
	"OpenAI key":     {"provimux-test-codex-key", "/v1/responses", "codex"},
	"OpenRouter key": {"provimux-test-router", "/v1/responses", "openai-compatibility"},
	"Meta login":     {"muse-provimux-test", "/v1/responses", "meta"},
	"Meta key":       {"provimux-test-meta-key", "/v1/responses", "meta"},
	"Gemini key":     {"provimux-test-gemini-key", "/v1/chat/completions", "gemini"},
}

// reachOrdinaryProtocol is the protocol each kind's executor passes on the ordinary request reachRows sends (proven
// in TestProvimuxAddsProtocolSetsOnTheWire).
var reachOrdinaryProtocol = map[string]string{"claude": "claude", "codex": "codex", "openai-compatibility": "openai", "meta": "meta", "gemini": "gemini"}

// reachSets are the protocol sets the test expects of the listed kinds, written out here, not read from the code.
var reachSets = map[string][]string{
	"claude":               {"claude"},
	"codex":                {"codex", "openai-response", "openai"},
	"openai-compatibility": {"openai", "openai-response"},
	"meta":                 {"meta"},
}

// reachBody is an ordinary request for model in the protocol of path; the Responses one asks for a 12-hour cache.
func reachBody(model, path string) string {
	switch path {
	case "/v1/messages", "/v1/messages/count_tokens":
		return fmt.Sprintf(`{"model":%q,"max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, model)
	case "/v1/chat/completions":
		return chatBody(model, false, "")
	case "/v1/images/generations":
		return fmt.Sprintf(`{"model":%q,"prompt":"provimux-test picture"}`, model)
	}
	return fmt.Sprintf(`{"model":%q,"input":"provimux-test question","prompt_cache_options":{"ttl":"12h"}}`, model)
}

// reachGateway is the harness, its accounts, and the cache fields each row's request carried with no rule in force.
type reachGateway struct {
	*sentHarness
	t        *testing.T
	wire     []reachSent
	baseline map[string]string
	logins   map[string]*coreauth.Auth // by the model the fixture puts on each
}

// reachSent is one request that left the gateway: its path and body.
type reachSent struct{ path, body string }

func newReachGateway(t *testing.T) *reachGateway {
	t.Helper()
	g := newReachHarness(t, reachConfig())
	logins := sentLogins(t, g.sentHarness)
	far := sentFar()
	muse := g.register(&coreauth.Auth{ID: "provimux-test-meta-muse.json", FileName: "provimux-test-meta-muse.json", Provider: "meta", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/provimux-test-meta-muse.json", "source": "/provimux-test/auths/provimux-test-meta-muse.json"},
		Metadata:   map[string]any{"type": "meta", "api_key": "provimux-test-meta-muse-token", "user_email": "muse@provimux-test.invalid", "expired": far}}, "muse-provimux-test")
	g.logins = map[string]*coreauth.Auth{"provimux-test-claude-login": logins["claude"], "provimux-test-codex-login": logins["codex"], "muse-provimux-test": muse}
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

// newReachHarness is a harness on configBody whose stand-in also answers an image request and a hosted image's turn,
// and records every request that leaves the gateway.
func newReachHarness(t *testing.T, configBody string) *reachGateway {
	t.Helper()
	h := newSentHarness(t, configBody)
	g := &reachGateway{sentHarness: h, t: t}
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if strings.HasSuffix(r.URL.Path, "/token") {
			return h.stand.RoundTrip(r)
		}
		g.wire = append(g.wire, reachSent{r.URL.Path, string(body)})
		var fields struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &fields)
		switch {
		case strings.HasSuffix(r.URL.Path, "/images/generations"):
			return reviewOK(r, `{"created":10,"data":[{"b64_json":"AA=="}]}`, "application/json"), nil
		case strings.HasSuffix(r.URL.Path, "/responses") && fields.Model == "gpt-5.4-mini":
			return reviewOK(r, "data: "+`{"type":"response.completed","response":{"id":"provimux-test","object":"response","status":"completed","output":[{"type":"image_generation_call","result":"AA=="}]}}`+"\n\n", "text/event-stream"), nil
		}
		return h.stand.RoundTrip(r)
	}))
	return g
}

// reachParse reads the payload rules of yaml (a requests: block, or "" for none).
func reachParse(t *testing.T, yaml string) internalconfig.PayloadConfig {
	t.Helper()
	parsed, err := internalconfig.ParseConfigBytes([]byte("config-version: 8\n" + yaml))
	if err != nil {
		t.Fatalf("rules %q: %v", yaml, err)
	}
	return parsed.Payload
}

// rules puts the payload rules of yaml in force, as a reload does.
func (g *reachGateway) rules(yaml string) {
	g.t.Helper()
	next := g.service.currentConfig().CloneForRuntime()
	next.Payload = reachParse(g.t, yaml)
	g.service.applyWatcherConfigUpdate(next)
	g.relist()
}

// relist puts back the fixture's names on its logins: a reload registers each login's models from its provider's
// catalog, where they are not.
func (g *reachGateway) relist() {
	for model, login := range g.logins {
		registry.GetGlobalRegistry().RegisterClient(login.ID, login.Provider, []*registry.ModelInfo{{ID: model, Object: "model", OwnedBy: "provimux-test"}})
	}
}

// send sends the ordinary request for model on path and returns the last body that left the gateway.
func (g *reachGateway) send(model, path string) string {
	g.t.Helper()
	return g.sendBody(path, reachBody(model, path))
}

func (g *reachGateway) sendBody(path, body string) string {
	g.t.Helper()
	g.wire = nil
	answer := g.post(path, body, nil)
	if answer.status != http.StatusOK || len(g.wire) == 0 {
		g.t.Fatalf("%s %s: HTTP %d, sent %d: %s", path, body, answer.status, len(g.wire), answer.body)
	}
	return g.wire[len(g.wire)-1].body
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
				Forecast *struct {
					Account string             `json:"account"`
					Adds    moejson.RawMessage `json:"adds"`
				} `json:"forecast"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := moejson.Unmarshal(reviewGetV3(g.t, g.sentHarness, "/v1/models", sentClientKey), &entries); err != nil {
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
			if m.ID == model && row.Forecast != nil && row.Forecast.Account != "" {
				seen = append(seen, text(row.Forecast.Adds))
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
// whose ordinary request the rule leaves.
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
			if expect == hour {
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
				g.t.Fatalf("%s: listed as one the rule leaves, but it changed the cache fields: %s", name, fields)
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

// reachRetention is the prompt_cache_retention a body carries, "" for none.
func reachRetention(t *testing.T, wire string) string {
	t.Helper()
	var body struct {
		Retention string `json:"prompt_cache_retention"`
	}
	if err := json.Unmarshal([]byte(wire), &body); err != nil {
		t.Fatalf("the wire is no JSON: %v: %s", err, wire)
	}
	return body.Retention
}

// reachRule is one rule of kind with its model entries and params, as YAML under requests.payload.
func reachRule(kind, models, params string) string {
	rule := "requests:\n  payload:\n    " + kind + ":\n      - "
	if models != "" {
		rule += "models:\n" + models + "        "
	}
	return rule + params
}

// reachModel is a model entry of a rule: a name pattern and, unless "", a protocol (quoted as given).
func reachModel(name, protocol string) string {
	entry := fmt.Sprintf("          - name: %q\n", name)
	if protocol != "" {
		entry += fmt.Sprintf("            protocol: %q\n", protocol)
	}
	return entry
}

const reachRetention24h = "params:\n          prompt_cache_retention: \"24h\"\n"

const hour = `{"cache.retention":"1h"}`

// reachAll is every row null.
func reachAll() map[string]string {
	all := map[string]string{}
	for name := range reachRows {
		all[name] = "null"
	}
	return all
}

// The owner's case: one rule for Meta's Muse models, limited to Meta's protocol. The Claude login within the plan
// states the hour; the Anthropic key, the Codex login, the OpenAI key and OpenRouter {}; both Meta accounts null on
// every model (the Muse request goes out with the rule's 24h; the other Meta model's does not, a name being no limit);
// the Gemini key null (its kind is not one proven on the wire).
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
	g.check(map[string]string{"Claude login": hour, "Meta login": "null", "Meta key": "null", "Gemini key": "null"}, "Meta key", "Gemini key")
	if got := reachRetention(t, g.send("muse-provimux-test", "/v1/responses")); got != "24h" {
		t.Fatalf("the Muse request does not carry the rule's 24h: %q", got)
	}
}

// A model name is no limit: a rule limited only by a name reaches every account, as in pmx.4; given a protocol, only
// the accounts whose executor passes it, whatever the name.
func TestProvimuxAddsReachANameIsNoLimit(t *testing.T) {
	g := newReachGateway(t)
	t.Run("a name only", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("muse-*", ""), reachRetention24h))
		g.check(reachAll(), "Claude login", "Anthropic key", "Codex login", "OpenAI key", "OpenRouter key", "Meta key", "Gemini key")
	})
	t.Run("a name that matches nothing, with a protocol", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("provimux-test-nothing", "codex"), reachRetention24h))
		g.check(map[string]string{"Claude login": hour, "Codex login": "null", "OpenAI key": "null", "Gemini key": "null"}, "Codex login", "OpenAI key", "Gemini key")
	})
}

// Reach by protocol: a rule for every model on one protocol is null on the listed accounts whose executor passes it
// (compared as the executors compare: case and surrounding space aside), and on every account of a kind not listed;
// the other listed accounts state their own value, their requests untouched.
func TestProvimuxAddsReachByProtocol(t *testing.T) {
	g := newReachGateway(t)
	for _, protocol := range []string{"claude", "codex", "openai-response", "openai", "meta", "gemini", "interactions", "provimux-test-unknown", " Claude ", "CODEX"} {
		t.Run("protocol "+protocol, func(t *testing.T) {
			g.t = t
			g.rules(reachRule("override", reachModel("*", protocol), reachRetention24h))
			want := map[string]string{"Claude login": hour}
			var unproven []string
			for name, row := range reachRows {
				set, listed := reachSets[row.kind]
				reaches := !listed
				for _, p := range set {
					reaches = reaches || strings.EqualFold(p, strings.TrimSpace(protocol))
				}
				if reaches {
					want[name] = "null"
					if !strings.EqualFold(reachOrdinaryProtocol[row.kind], strings.TrimSpace(protocol)) {
						unproven = append(unproven, name)
					}
				}
			}
			g.check(want, unproven...)
		})
	}
}

// Unrestricted: a match-all wildcard reaches every row; so do a rule with no model entry (the executors apply it to
// no request: the wire is unchanged), an entry whose protocol is only space (no protocol, as the executors read it),
// and a rule one of whose entries names no protocol.
func TestProvimuxAddsReachUnrestricted(t *testing.T) {
	g := newReachGateway(t)
	every := []string{"Claude login", "Anthropic key", "Codex login", "OpenAI key", "OpenRouter key", "Meta login", "Meta key", "Gemini key"}
	t.Run("a match-all wildcard", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("*", ""), reachRetention24h))
		g.check(reachAll())
	})
	t.Run("no model entry", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", "", reachRetention24h))
		g.check(reachAll(), every...)
	})
	t.Run("a protocol of space", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("*", "  "), reachRetention24h))
		g.check(reachAll())
	})
	t.Run("one entry with a protocol, one without", func(t *testing.T) {
		g.t = t
		g.rules(reachRule("override", reachModel("muse-*", "meta")+reachModel("provimux-test-nothing", ""), reachRetention24h))
		g.check(reachAll(), "Claude login", "Anthropic key", "Codex login", "OpenAI key", "OpenRouter key", "Meta key", "Gemini key")
	})
}

// Every kind of rule whose path can reach a cache field, on Codex's protocol: the Codex rows and the Gemini key state
// null; the Claude login keeps the hour and the others {}, their requests untouched. A rule beside the cache fields
// (metadata.throttle_group) on every model changes no statement.
func TestProvimuxAddsReachEveryRuleKind(t *testing.T) {
	g := newReachGateway(t)
	codex := reachModel("*", "codex")
	// The Codex login's requests carry no prompt_cache_options (its executor sends none to ChatGPT's backend), so a
	// rule that removes or rewrites the client's has nothing to change there; it states null all the same.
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
			g.check(map[string]string{"Claude login": hour, "Codex login": "null", "OpenAI key": "null", "Gemini key": "null"}, append(c.unproven, "Gemini key")...)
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
	g.check(map[string]string{"Claude login": hour})
	g.rules(reachRule("override", reachModel("muse-*", "meta"), reachRetention24h))
	g.check(map[string]string{"Claude login": hour, "Meta login": "null", "Meta key": "null", "Gemini key": "null"}, "Meta key", "Gemini key")
	g.rules(reachRule("override", reachModel("*", "claude"), reachRetention24h))
	g.check(map[string]string{"Claude login": "null", "Anthropic key": "null", "Gemini key": "null"}, "Gemini key")
	g.rules("")
	g.check(map[string]string{"Claude login": hour})
}

// The comparison is the executors' own: for every protocol value a configuration can hold (case, surrounding space,
// none, an unknown word) and every protocol a listed executor passes, provimuxProtocolReaches says the rule reaches
// exactly where the executors' own application of the rule (helps.ApplyPayloadConfigWithRequest, an entry naming the
// model as it is) writes it, whatever the model's name.
func TestProvimuxProtocolComparisonIsTheExecutors(t *testing.T) {
	passed := []string{"claude", "codex", "openai-response", "openai", "meta", "gemini", "interactions"}
	for _, configured := range []string{"", " ", "claude", "Claude", " CLAUDE ", "codex", "Codex", "openai", "OpenAI ", "openai-response", "responses", "meta", "gemini", "interactions", "provimux-test-unknown"} {
		for _, protocol := range passed {
			want := provimuxProtocolReaches(configured, []string{protocol})
			for _, model := range []string{"claude-opus-test", "muse-spark", "provimux-test-codex-key (high)", "acme/vertex-native"} {
				cfg := &internalconfig.Config{}
				cfg.Payload.Override = []internalconfig.PayloadRule{{Models: []internalconfig.PayloadModelRule{{Name: model, Protocol: configured}},
					Params: map[string]any{"prompt_cache_retention": "24h"}}}
				out := helps.ApplyPayloadConfigWithRequest(cfg, model, protocol, "", "", []byte(`{"model":"provimux-test"}`), nil, "", "", nil)
				if applied := strings.Contains(string(out), "24h"); applied != want {
					t.Errorf("rule protocol %q, executor protocol %q, model %q: the executors apply it: %v, provimuxProtocolReaches: %v", configured, protocol, model, applied, want)
				}
			}
		}
	}
}
