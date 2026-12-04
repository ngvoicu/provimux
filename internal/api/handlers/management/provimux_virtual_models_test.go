package management

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/virtualmodels"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// S1-S4, S6 and K7 (only-virtual-models.md sections 9 and 16.7): GET /v8/management/provimux/virtual-models.
// S5 is in sdk/cliproxy, beside the model-lists source it reads.

type virtualModelsAnswer struct {
	OnlyVirtualModels struct {
		Enabled    bool    `json:"enabled"`
		Applies    bool    `json:"applies"`
		NotApplied *string `json:"not_applied"`
	} `json:"only_virtual_models"`
	VirtualModels []struct {
		Name     string   `json:"name"`
		SetBy    []string `json:"set_by"`
		Accounts int      `json:"accounts"`
	} `json:"virtual_models"`
	KeepIgnored []struct{ Value, Reason string } `json:"keep_ignored"`
	Others      []struct {
		Name     string `json:"name"`
		Accounts []struct {
			AuthIndex *string `json:"auth_index"`
			Provider  string  `json:"provider"`
			Kind      *string `json:"kind"`
			Priority  int     `json:"priority"`
		} `json:"accounts"`
	} `json:"others"`
	Refused *struct {
		Since string `json:"since"`
		Names []struct {
			Name     string `json:"name"`
			Requests int    `json:"requests"`
			LastAt   string `json:"last_at"`
		} `json:"names"`
		Truncated bool `json:"truncated"`
	} `json:"refused"`
}

func virtualModelsGet(t *testing.T, h *Handler) (virtualModelsAnswer, []byte) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v8/management/provimux/virtual-models", nil)
	h.ProvimuxVirtualModels(ctx)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var answer virtualModelsAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer, recorder.Body.Bytes()
}

// virtualModelsRefuse judges a request for name as the door does, under the rule in force, and counts a refusal.
func virtualModelsRefuse(name string) bool {
	rule := virtualmodels.Current()
	if !rule.Refuses(name) {
		return false
	}
	virtualmodels.Count(rule, name)
	return true
}

// virtualModelsServes is the door's predicate under the rule in force.
func virtualModelsServes(name string) bool { return !virtualmodels.Current().Refuses(name) }

// virtualModelsFixture registers accounts with the manager and their models with the registry, as the service
// does (registration never consults the rule), and puts cfg's rule in force.
type virtualModelsAccount struct {
	auth   *coreauth.Auth
	models []*registry.ModelInfo
}

func virtualModelsFixture(t *testing.T, cfg *config.Config, accounts ...virtualModelsAccount) *Handler {
	t.Helper()
	registry.ResetProvimuxVirtualModels()
	t.Cleanup(registry.ResetProvimuxVirtualModels)
	registry.SetProvimuxVirtualModelsRule(config.ProvimuxVirtualModelsRule(cfg))
	manager := coreauth.NewManager(nil, nil, nil)
	for _, account := range accounts {
		registered, err := manager.Register(t.Context(), account.auth)
		if err != nil {
			t.Fatal(err)
		}
		if !registered.Disabled {
			registry.GetGlobalRegistry().RegisterClient(registered.ID, registered.Provider, account.models)
		}
		id := registered.ID
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}
	return &Handler{cfg: cfg, authManager: manager}
}

func virtualModelsList(ids ...string) []*registry.ModelInfo {
	out := make([]*registry.ModelInfo, 0, len(ids))
	for _, id := range ids {
		out = append(out, &registry.ModelInfo{ID: id})
	}
	return out
}

func virtualModelsCfg(enabled bool, keep ...string) *config.Config {
	cfg := &config.Config{ClaudeKey: []config.ClaudeKey{{APIKey: "sk-names", Models: []config.ClaudeModel{{Name: "claude-up", Alias: "opus"}}}}}
	cfg.Models.OnlyVirtualModels = &registry.OnlyVirtualModels{Enabled: enabled, Keep: keep}
	return cfg
}

func virtualModelsStandardAccounts() []virtualModelsAccount {
	login := &coreauth.Auth{ID: "names-login.json", Provider: "codex", FileName: "names-login.json", Label: "office@example.com",
		Attributes: map[string]string{"auth_kind": "oauth", "path": "/auths/names-login.json", "priority": "5",
			"model_aliases": `[{"name":"gpt-5.5-codex","alias":"work-fast"}]`},
		Metadata: map[string]any{"email": "office@example.com"}}
	key := &coreauth.Auth{ID: "names-key", Provider: "claude", Label: "claude-team", Attributes: map[string]string{"api_key": "sk-names", "base_url": "https://API.example.com/v1"}}
	off := &coreauth.Auth{ID: "names-off", Provider: "claude", Disabled: true, Attributes: map[string]string{"api_key": "sk-off"}}
	return []virtualModelsAccount{
		{login, []*registry.ModelInfo{{ID: "work-fast", OAuthAlias: "work-fast"}, {ID: "gpt-5.5"}, {ID: "opus"}}},
		{key, virtualModelsList("opus", "claude-haiku-5", "gpt-5.5")},
		{off, virtualModelsList("only-on-a-disabled-account")},
	}
}

// S1: the answer validates against the contract with the switch on and off, refusals included, and
// the example in pui13/examples follows it too.
func TestProvimuxVirtualModelsFollowsTheContract(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		h := virtualModelsFixture(t, virtualModelsCfg(enabled, "claude-*", "keep-me"), virtualModelsStandardAccounts()...)
		virtualModelsRefuse("gpt-5.5")
		answer, raw := virtualModelsGet(t, h)
		provimuxValidate(t, "VirtualModelsResponse", raw)
		if answer.OnlyVirtualModels.Enabled != enabled || (answer.Refused != nil) != enabled {
			t.Fatalf("enabled %v: %s", enabled, raw)
		}
		for _, key := range []string{`"observed_at"`, `"only_virtual_models"`, `"virtual_models"`, `"keep_ignored"`, `"others"`, `"refused"`, `"not_applied":null`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("enabled %v: %s missing: %s", enabled, key, raw)
			}
		}
		for _, retired := range []string{`"only_my_names"`, `"applying"`, `"login-file"`} {
			if strings.Contains(string(raw), retired) {
				t.Fatalf("enabled %v: retired field/value %s present: %s", enabled, retired, raw)
			}
		}
		if strings.Contains(string(raw), "sk-names") {
			t.Fatal("a key in the answer")
		}
	}
	data, err := os.ReadFile(filepath.Join(provimuxDesignDir(t), "examples", "virtual-models.json"))
	if err != nil {
		t.Fatal(err)
	}
	provimuxValidate(t, "VirtualModelsResponse", data)
}

// S2: virtual_models are the config's (alias rows and keep), each with who set it, compared exactly.
func TestProvimuxVirtualModelsOnTheSharedFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(provimuxDesignDir(t), "examples", "virtual-models-fixture.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseConfigBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	h := virtualModelsFixture(t, cfg)
	answer, raw := virtualModelsGet(t, h)
	got := map[string][]string{}
	var order []string
	for _, vm := range answer.VirtualModels {
		got[vm.Name] = vm.SetBy
		order = append(order, vm.Name)
	}
	want := map[string][]string{
		"claude-opus-5-5": {"keep"}, "devin/claude-opus-4.6": {"keep"}, "Fast": {"alias"}, "gpt-5.5": {"alias"}, "GPT-5.5": {"keep"},
		"my-opus": {"alias"}, "team-sonnet": {"alias"}, "vertex-flash": {"alias"}, "work-fast": {"alias"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("virtual_models:\n got %v\nwant %v\n%s", got, want, raw)
	}
	if !slices.Equal(order, []string{"claude-opus-5-5", "devin/claude-opus-4.6", "Fast", "GPT-5.5", "gpt-5.5", "my-opus", "team-sonnet", "vertex-flash", "work-fast"}) {
		t.Fatalf("order %v", order)
	}
	if len(answer.KeepIgnored) != 3 || answer.KeepIgnored[0].Value != "claude-*" || answer.KeepIgnored[0].Reason != "pattern" || answer.KeepIgnored[1].Reason != "empty" ||
		answer.KeepIgnored[2].Value != "auto" || answer.KeepIgnored[2].Reason != "reserved" {
		t.Fatalf("keep_ignored %+v", answer.KeepIgnored)
	}
	provimuxValidate(t, "VirtualModelsResponse", raw)

	// A (section 17): an alias in a login's own file is not a virtual model the config sets. my-opus is the
	// config's (an oauth-model-alias row); own-sonnet, only in the login's file, is under others, to be kept in
	// one click.
	login := &coreauth.Auth{ID: "fixture-login", Provider: "claude", Attributes: map[string]string{"auth_kind": "oauth",
		"model_aliases": `[{"name":"claude-opus-5-5","alias":"my-opus"},{"name":"claude-sonnet-5","alias":"own-sonnet"}]`}}
	h = virtualModelsFixture(t, cfg, virtualModelsAccount{login, []*registry.ModelInfo{{ID: "my-opus", OAuthAlias: "my-opus"}, {ID: "own-sonnet", OAuthAlias: "own-sonnet"}}})
	answer, raw = virtualModelsGet(t, h)
	for _, vm := range answer.VirtualModels {
		switch vm.Name {
		case "my-opus":
			if !slices.Equal(vm.SetBy, []string{"alias"}) || vm.Accounts != 1 {
				t.Fatalf("my-opus %+v", vm)
			}
		case "own-sonnet":
			t.Fatalf("a login-file alias is a virtual model: %s", raw)
		case "team-sonnet":
			if vm.Accounts != 0 {
				t.Fatalf("a virtual model nothing answers: %+v", vm)
			}
		}
	}
	if len(answer.Others) != 1 || answer.Others[0].Name != "own-sonnet" {
		t.Fatalf("others: %s", raw)
	}
	if strings.Contains(string(raw), "login-file") {
		t.Fatalf("set_by login-file is no longer given: %s", raw)
	}
}

// S3: others plus the served virtual models is every name an enabled account offers; a disabled account
// contributes nothing. Others carries the accounts as model-routes names them, in its order.
func TestProvimuxVirtualModelsOthersAndServedCoverEveryOfferedName(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		h := virtualModelsFixture(t, virtualModelsCfg(enabled), virtualModelsStandardAccounts()...)
		answer, raw := virtualModelsGet(t, h)
		offered := map[string]bool{}
		for _, account := range virtualModelsStandardAccounts() {
			if account.auth.Disabled {
				continue
			}
			for _, model := range account.models {
				offered[model.ID] = true
			}
		}
		covered := map[string]bool{}
		for _, other := range answer.Others {
			covered[other.Name] = true
		}
		for _, vm := range answer.VirtualModels {
			if vm.Accounts > 0 {
				covered[vm.Name] = true
			}
		}
		if !reflect.DeepEqual(covered, offered) {
			t.Fatalf("enabled %v: covered %v, offered %v\n%s", enabled, covered, offered, raw)
		}
		if strings.Contains(string(raw), "only-on-a-disabled-account") {
			t.Fatal("a disabled account contributes a name")
		}
		var gpt []string
		for _, other := range answer.Others {
			if other.Name == "gpt-5.5" {
				for _, account := range other.Accounts {
					gpt = append(gpt, account.Provider+"/"+*account.Kind)
				}
			}
		}
		// Priority 5 (the login) first, then the key (priority 0).
		if !slices.Equal(gpt, []string{"codex/oauth", "claude/apikey"}) {
			t.Fatalf("gpt-5.5 accounts %v", gpt)
		}
		var models []string
		for _, vm := range answer.VirtualModels {
			models = append(models, vm.Name+":"+strings.Join(vm.SetBy, ","))
		}
		if !slices.Equal(models, []string{"opus:alias"}) {
			t.Fatalf("virtual_models %v", models)
		}
		if answer.VirtualModels[0].Accounts != 2 {
			t.Fatalf("opus is registered on both enabled accounts, whatever the switch: %+v", answer.VirtualModels[0])
		}
	}
}

// S4 at the endpoint: refused counts per name, keeps the last time, says since when, and is null
// while the switch is off.
func TestProvimuxVirtualModelsRefused(t *testing.T) {
	// date-safe: the rule's clock is set to it (virtualmodels.SetClock).
	clock := time.Date(2026, 11, 25, 10, 4, 0, 0, time.UTC)
	t.Cleanup(virtualmodels.SetClock(func() time.Time { return clock }))
	h := virtualModelsFixture(t, virtualModelsCfg(true), virtualModelsStandardAccounts()...)
	virtualModelsRefuse("gpt-5.5")
	clock = clock.Add(90 * time.Second)
	virtualModelsRefuse("gpt-5.5")
	virtualModelsRefuse("nobody-offers-this")
	answer, raw := virtualModelsGet(t, h)
	// Every refused request is counted (section 18: the door reads no registration, so it cannot tell a name
	// some account registers from one nobody does).
	// date-safe: clock is fixed via virtualmodels.SetClock above.
	if answer.Refused == nil || answer.Refused.Since != "2026-11-25T10:04:00Z" || len(answer.Refused.Names) != 2 ||
		answer.Refused.Names[0].Name != "gpt-5.5" || answer.Refused.Names[0].Requests != 2 || answer.Refused.Names[0].LastAt != "2026-11-25T10:05:30Z" ||
		answer.Refused.Names[1].Name != "nobody-offers-this" || answer.Refused.Truncated {
		t.Fatalf("refused: %s", raw)
	}
	h = virtualModelsFixture(t, virtualModelsCfg(false), virtualModelsStandardAccounts()...)
	if answer, raw := virtualModelsGet(t, h); answer.Refused != nil {
		t.Fatalf("off: %s", raw)
	}
}

// S6: Home mode: applies false, not_applied "home", refused null.
func TestProvimuxVirtualModelsHome(t *testing.T) {
	cfg := virtualModelsCfg(true)
	cfg.Home.Enabled = true
	h := virtualModelsFixture(t, cfg, virtualModelsStandardAccounts()...)
	answer, raw := virtualModelsGet(t, h)
	if answer.OnlyVirtualModels.Applies || answer.OnlyVirtualModels.NotApplied == nil || *answer.OnlyVirtualModels.NotApplied != "home" || !answer.OnlyVirtualModels.Enabled || answer.Refused != nil {
		t.Fatalf("home: %s", raw)
	}
	provimuxValidate(t, "VirtualModelsResponse", raw)
}

// The endpoint sits behind the management key like the other Provimux endpoints.
func TestProvimuxVirtualModelsNeedsManagementKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := virtualModelsFixture(t, virtualModelsCfg(true))
	h.cfg.RemoteManagement.SecretKey = ""
	router := gin.New()
	group := router.Group("/v8/management", h.Middleware())
	group.GET("/provimux/virtual-models", h.ProvimuxVirtualModels)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v8/management/provimux/virtual-models", nil))
	if recorder.Code == http.StatusOK {
		t.Fatalf("answered without a management key: %d", recorder.Code)
	}
}

// A (section 17, the review's first case of finding 3): a login's own alias work-fast, and a key that
// registers the same spelling. Not a virtual model of the config, so it is under others with both accounts,
// never also in virtual_models, and refused; kept, it is a virtual model with both accounts, and served.
func TestProvimuxVirtualModelsLoginFileAliasIsAnOther(t *testing.T) {
	for _, keep := range [][]string{nil, {"work-fast"}} {
		accounts := virtualModelsStandardAccounts()
		accounts[1].models = append(accounts[1].models, &registry.ModelInfo{ID: "work-fast"})
		h := virtualModelsFixture(t, virtualModelsCfg(true, keep...), accounts...)
		answer, raw := virtualModelsGet(t, h)
		inOthers, inVirtual := 0, 0
		for _, other := range answer.Others {
			if other.Name == "work-fast" {
				inOthers = len(other.Accounts)
			}
		}
		for _, vm := range answer.VirtualModels {
			if vm.Name == "work-fast" {
				inVirtual = vm.Accounts
			}
		}
		kept := keep != nil
		if kept && (inVirtual != 2 || inOthers != 0 || !virtualModelsServes("work-fast")) ||
			!kept && (inVirtual != 0 || inOthers != 2 || virtualModelsServes("work-fast")) {
			t.Fatalf("keep %v: in virtual_models %d, in others %d, served %v: %s", keep, inVirtual, inOthers, virtualModelsServes("work-fast"), raw)
		}
	}
}

// D (section 17): one rule for the whole answer. A commit that lands while an answer is being built (the clock
// is read after the view) does not leak into it: ETag, enabled, applies and refused are all the first rule's.
func TestProvimuxVirtualModelsOneRulePerAnswer(t *testing.T) {
	cfgA := virtualModelsCfg(true)
	cfgA.SourceHash = "aaaa"
	h := virtualModelsFixture(t, cfgA, virtualModelsStandardAccounts()...)
	virtualModelsRefuse("gpt-5.5")
	cfgB := virtualModelsCfg(false)
	cfgB.SourceHash = "bbbb"
	previous := provimuxNow
	t.Cleanup(func() { provimuxNow = previous })
	committed := false
	provimuxNow = func() time.Time {
		if !committed {
			committed = true
			registry.SetProvimuxVirtualModelsRule(config.ProvimuxVirtualModelsRule(cfgB))
		}
		return previous()
	}
	answer, raw := virtualModelsGet(t, h)
	if !committed || !answer.OnlyVirtualModels.Enabled || answer.Refused == nil || len(answer.Refused.Names) != 1 || !strings.Contains(string(raw), `aaaa`) {
		t.Fatalf("an answer mixes two rules: %s", raw)
	}
	answer, raw = virtualModelsGet(t, h)
	if answer.OnlyVirtualModels.Enabled || answer.Refused != nil || !strings.Contains(string(raw), `bbbb`) {
		t.Fatalf("the next answer: %s", raw)
	}
}

// D and section 18: a virtual model served under a prefix the config declares is listed as a copy of the virtual
// model; a copy under a prefix only a login's own file sets is under others.
func TestProvimuxVirtualModelsPrefixedCopies(t *testing.T) {
	key := &coreauth.Auth{ID: "names-teamed", Provider: "claude", Prefix: "team-a", Attributes: map[string]string{"api_key": "sk-team"}}
	login := &coreauth.Auth{ID: "names-login-prefixed", Provider: "codex", Prefix: "solo", Attributes: map[string]string{"auth_kind": "oauth"}}
	cfg := virtualModelsCfg(true)
	cfg.ClaudeKey[0].Prefix = "team-a"
	h := virtualModelsFixture(t, cfg, virtualModelsAccount{key, virtualModelsList("opus", "team-a/opus", "team-a/other", "other")}, virtualModelsAccount{login, virtualModelsList("solo/opus")})
	answer, raw := virtualModelsGet(t, h)
	if len(answer.VirtualModels) != 1 || answer.VirtualModels[0].Name != "opus" || answer.VirtualModels[0].Accounts != 1 {
		t.Fatalf("virtual_models: %s", raw)
	}
	var body struct {
		VirtualModels []struct {
			Copies []struct {
				ID       string `json:"id"`
				Accounts int    `json:"accounts"`
			} `json:"copies"`
		} `json:"virtual_models"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if copies := body.VirtualModels[0].Copies; len(copies) != 1 || copies[0].ID != "team-a/opus" || copies[0].Accounts != 1 {
		t.Fatalf("copies: %s", raw)
	}
	var others []string
	for _, other := range answer.Others {
		others = append(others, other.Name)
	}
	if !slices.Equal(others, []string{"other", "solo/opus", "team-a/other"}) {
		t.Fatalf("others %v", others)
	}
	provimuxValidate(t, "VirtualModelsResponse", raw)
}

// Plugins: a kept plugin model counts its plugin as an account; an unloaded plugin's models leave the answer
// and the refusal message at once (nothing is remembered).
func TestProvimuxVirtualModelsPluginModels(t *testing.T) {
	h := virtualModelsFixture(t, virtualModelsCfg(true, "plugin-owned"))
	reg := registry.GetGlobalRegistry()
	id := "plugin:unit:demo:executor"
	reg.RegisterClient(id, "demo", virtualModelsList("plugin-owned", "plugin-unlisted"))
	t.Cleanup(func() { reg.UnregisterClient(id) })
	answer, raw := virtualModelsGet(t, h)
	var owned int
	for _, vm := range answer.VirtualModels {
		if vm.Name == "plugin-owned" {
			owned = vm.Accounts
		}
	}
	if owned != 1 || len(answer.Others) != 1 || answer.Others[0].Name != "plugin-unlisted" || answer.Others[0].Accounts[0].AuthIndex != nil || answer.Others[0].Accounts[0].Provider != "demo" {
		t.Fatalf("active plugin: %s", raw)
	}
	if !virtualModelsRefuse("plugin-unlisted") {
		t.Fatal("the plugin's unlisted model is served")
	}
	reg.UnregisterClient(id)
	if answer, raw := virtualModelsGet(t, h); len(answer.Others) != 0 {
		t.Fatalf("unloaded plugin: %s", raw)
	}
}

// Finding 13 of the second review: a prefixed copy that is itself on keep stays among its base virtual model's
// copies and has its own row.
func TestProvimuxVirtualModelsKeptCopyStaysACopy(t *testing.T) {
	key := &coreauth.Auth{ID: "names-teamed-13", Provider: "claude", Prefix: "team-a", Attributes: map[string]string{"api_key": "sk-team"}}
	cfg := virtualModelsCfg(true, "team-a/opus")
	cfg.ClaudeKey[0].Prefix = "team-a"
	h := virtualModelsFixture(t, cfg, virtualModelsAccount{key, virtualModelsList("opus", "team-a/opus")})
	_, raw := virtualModelsGet(t, h)
	var body struct {
		VirtualModels []struct {
			Name   string   `json:"name"`
			SetBy  []string `json:"set_by"`
			Copies []struct {
				ID string `json:"id"`
			} `json:"copies"`
		} `json:"virtual_models"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.VirtualModels) != 2 || body.VirtualModels[0].Name != "opus" || len(body.VirtualModels[0].Copies) != 1 || body.VirtualModels[0].Copies[0].ID != "team-a/opus" ||
		body.VirtualModels[1].Name != "team-a/opus" || !slices.Equal(body.VirtualModels[1].SetBy, []string{"keep"}) {
		t.Fatalf("virtual_models: %s", raw)
	}
}

// applied (16.6): the rule in force, exact: its config's ETag and generation (no applying field).
func TestProvimuxVirtualModelsAppliedIsTheRuleInForce(t *testing.T) {
	cfg := virtualModelsCfg(true)
	cfg.SourceHash = "0123abcd"
	h := virtualModelsFixture(t, cfg, virtualModelsStandardAccounts()...)
	var body struct {
		Applied struct {
			Generation uint64  `json:"generation"`
			ConfigETag *string `json:"config_etag"`
		} `json:"applied"`
	}
	_, raw := virtualModelsGet(t, h)
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Applied.ConfigETag == nil || *body.Applied.ConfigETag != configV8ETag("0123abcd") || body.Applied.Generation != 1 || strings.Contains(string(raw), `"applying"`) {
		t.Fatalf("applied: %s", raw)
	}
	next := virtualModelsCfg(false)
	next.SourceHash = "4567"
	registry.SetProvimuxVirtualModelsRule(config.ProvimuxVirtualModelsRule(next))
	_, raw = virtualModelsGet(t, h)
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if *body.Applied.ConfigETag != configV8ETag("4567") || body.Applied.Generation != 2 {
		t.Fatalf("applied after the next rule: %s", raw)
	}
}

// K7 (only-virtual-models.md 16.7, extended by section 17): a property test over generated registries and rules,
// with spellings that differ only in case, spellings with a thinking suffix, prefixed copies and login-file
// aliases. Every registered id is in exactly one of virtual_models (a virtual model with accounts, or a copy) and
// others; the ids under virtual_models are exactly the ids the two list loops show and the door lets through
// (virtualmodels' Refuses is the door's predicate); the ids under others are exactly the ones skipped and refused.
func TestProvimuxVirtualModelsStatusAndGateAgree(t *testing.T) {
	random := rand.New(rand.NewPCG(16, 7))
	pool := []string{"opus", "Opus", "OPUS", "opus(high)", "Opus(high)", "gpt-5.5", "GPT-5.5", "fast", "fast(low)", "sonnet",
		"devin/x", "learned-a", "team-a/opus", "work-fast", "Mixed-Case", "mixed-case", "auto"}
	// team-a and team-b are declared in the config; team-c only on accounts (as a login's own file sets it).
	prefixes := []string{"", "", "team-a", "team-b", "team-c"}
	for round := range 400 {
		t.Run(fmt.Sprintf("round-%d", round), func(t *testing.T) {
			cfg := &config.Config{}
			var rows []config.ClaudeModel
			for _, name := range pool {
				if random.IntN(4) == 0 {
					rows = append(rows, config.ClaudeModel{Name: "up-" + name, Alias: name})
				}
			}
			cfg.ClaudeKey = []config.ClaudeKey{{APIKey: "sk-k7", Models: rows}, {APIKey: "sk-k7-a", Prefix: "team-a"}, {APIKey: "sk-k7-b", Prefix: " team-b "}}
			var keep []string
			for _, name := range pool {
				if random.IntN(6) == 0 {
					keep = append(keep, name)
				}
			}
			cfg.Models.OnlyVirtualModels = &registry.OnlyVirtualModels{Enabled: true, Keep: keep}
			var accounts []virtualModelsAccount
			for a := range 1 + random.IntN(4) {
				prefix := prefixes[random.IntN(len(prefixes))]
				auth := &coreauth.Auth{ID: fmt.Sprintf("k7-%d-%d", round, a), Provider: "claude", Prefix: prefix, Attributes: map[string]string{"api_key": "sk"}}
				var models []*registry.ModelInfo
				seen := map[string]bool{}
				for _, name := range pool {
					if random.IntN(3) != 0 || name == "auto" && random.IntN(2) == 0 {
						continue
					}
					alias := ""
					if random.IntN(5) == 0 {
						alias = name // a login-file or global alias: the flag decides nothing
					}
					if !seen[name] {
						seen[name] = true
						models = append(models, &registry.ModelInfo{ID: name, OAuthAlias: alias})
					}
					if prefix != "" && !seen[prefix+"/"+name] {
						seen[prefix+"/"+name] = true
						models = append(models, &registry.ModelInfo{ID: prefix + "/" + name, OAuthAlias: alias})
					}
				}
				accounts = append(accounts, virtualModelsAccount{auth, models})
			}
			h := virtualModelsFixture(t, cfg, accounts...)
			_, raw := virtualModelsGet(t, h)
			var body struct {
				VirtualModels []struct {
					Name   string `json:"name"`
					Copies []struct {
						ID       string `json:"id"`
						Accounts int    `json:"accounts"`
					} `json:"copies"`
					Accounts int `json:"accounts"`
				} `json:"virtual_models"`
				Others []struct {
					Name     string            `json:"name"`
					Accounts []json.RawMessage `json:"accounts"`
				} `json:"others"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			registered := map[string]int{}
			for _, account := range accounts {
				for _, model := range account.models {
					registered[model.ID]++
				}
			}
			inVirtual, inOthers := map[string]int{}, map[string]int{}
			// A copy that is itself a virtual model of the config is both a copy and a row (the second review's
			// finding 13): the same accounts, shown twice.
			for _, vm := range body.VirtualModels {
				inVirtual[vm.Name] = max(inVirtual[vm.Name], vm.Accounts)
				for _, copied := range vm.Copies {
					inVirtual[copied.ID] = max(inVirtual[copied.ID], copied.Accounts)
				}
			}
			for _, other := range body.Others {
				inOthers[other.Name] += len(other.Accounts)
			}
			listed := map[string]bool{}
			for _, model := range registry.GetGlobalRegistry().GetAvailableModels("openai") {
				if id, _ := model["id"].(string); id != "" {
					listed[id] = true
				}
			}
			infos := map[string]bool{}
			for _, info := range registry.GetGlobalRegistry().GetAvailableModelInfos() {
				infos[info.ID] = true
			}
			for id, count := range registered {
				refused := virtualModelsRefuse(id)
				named, other := inVirtual[id] > 0, inOthers[id] > 0
				switch {
				case named == other:
					t.Fatalf("%s: in virtual_models %v, in others %v\n%s", id, named, other, raw)
				case inVirtual[id]+inOthers[id] != count:
					t.Fatalf("%s: %d accounts shown, %d register it\n%s", id, inVirtual[id]+inOthers[id], count, raw)
				case named != listed[id] || named != infos[id]:
					t.Fatalf("%s: in virtual_models %v, listed %v / %v\n%s", id, named, listed[id], infos[id], raw)
				case other != refused:
					t.Fatalf("%s: in others %v, refused %v\n%s", id, other, refused, raw)
				}
			}
		})
	}
}

// Note 5 of the fourth review (section 18): a model kept with its thinking suffix has its own row and stays among
// its base's copies, as a prefixed copy kept in full does (the contract's ServedCopy).
func TestProvimuxVirtualModelsKeptSuffixStaysACopy(t *testing.T) {
	key := &coreauth.Auth{ID: "names-spruce", Provider: "claude", Attributes: map[string]string{"api_key": "sk-spruce"}}
	h := virtualModelsFixture(t, virtualModelsCfg(true, "spruce", "spruce(high)"), virtualModelsAccount{key, virtualModelsList("spruce", "spruce(high)")})
	_, raw := virtualModelsGet(t, h)
	var body struct {
		VirtualModels []struct {
			Name     string `json:"name"`
			Accounts int    `json:"accounts"`
			Copies   []struct {
				ID string `json:"id"`
			} `json:"copies"`
		} `json:"virtual_models"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	rows := map[string]int{}
	var copies []string
	for _, vm := range body.VirtualModels {
		rows[vm.Name] = vm.Accounts
		if vm.Name == "spruce" {
			for _, copied := range vm.Copies {
				copies = append(copies, copied.ID)
			}
		}
	}
	if rows["spruce"] != 1 || rows["spruce(high)"] != 1 || !slices.Equal(copies, []string{"spruce(high)"}) {
		t.Fatalf("virtual_models: %s", raw)
	}
}

// Review 3 of the fourth review (section 18): the answer reads the accounts after the registrations, so a login
// that registered, and a rule committed, after the answer began are counted at the first answer that carries the
// rule's ETag.
func TestProvimuxVirtualModelsCountsAtTheFirstAnswer(t *testing.T) {
	cfgA := virtualModelsCfg(true)
	h := virtualModelsFixture(t, cfgA)
	cfgB := virtualModelsCfg(true, "late-model")
	cfgB.SourceHash = "bbbb"
	registry.SetProvimuxVirtualModelsRule(config.ProvimuxVirtualModelsRule(cfgB))
	previous := provimuxVirtualModelsBeforeAccounts
	t.Cleanup(func() { provimuxVirtualModelsBeforeAccounts = previous })
	late := &coreauth.Auth{ID: "names-late-login", Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}}
	registered := false
	// The login enters the manager before its models enter the registry (as the service registers it): here
	// its models are already in the registry, and the manager is joined after the registrations were read.
	registry.GetGlobalRegistry().RegisterClient(late.ID, "codex", virtualModelsList("late-model"))
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(late.ID) })
	provimuxVirtualModelsBeforeAccounts = func() {
		if !registered {
			registered = true
			if _, err := h.authManager.Register(t.Context(), late); err != nil {
				t.Fatal(err)
			}
		}
	}
	answer, raw := virtualModelsGet(t, h)
	accounts := -1
	for _, vm := range answer.VirtualModels {
		if vm.Name == "late-model" {
			accounts = vm.Accounts
		}
	}
	if !registered || accounts != 1 || !strings.Contains(string(raw), "bbbb") {
		t.Fatalf("first answer at the ETag: late-model accounts %d: %s", accounts, raw)
	}
}
