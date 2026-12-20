package cliproxy

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func ultraPlan(ids ...string) readings.ProviderReadings {
	plan := readings.ProviderReadings{Provider: "google-ai-ultra", Readings: []readings.Reading{}}
	for _, id := range ids {
		r := provimuxTestReading(plan.Provider, id, new(1048576), new(65536))
		r.Name = "Published " + id
		r.Access = new("subscription")
		r.APIs = []string{"interactions"}
		r.EffortLevels = []string{"minimal", "low", "medium", "high", "xhigh"}
		r.Modalities.Input = []string{"text", "image", "video", "audio", "pdf"}
		r.Price.Billing = readings.Table[*string]{{Value: new("included")}}
		plan.Readings = append(plan.Readings, r)
	}
	return plan
}

func ultraDiscovery(t *testing.T, plans ...readings.ProviderReadings) (*sentHarness, *ultraWire, *provimuxV3Transport) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("WRITABLE_PATH", root)
	provimuxPublishedReset(t)
	if len(plans) > 0 {
		provimuxSeedReadingsCache(t, root, time.Now().Add(-time.Hour), plans...)
	}
	h, wire := newUltraHarness(t)
	pd := newProvimuxV3Transport()
	h.service.cfg.Models.PublishedLists = new(true)
	h.service.setTestReadingsTransport(pd)
	t.Cleanup(h.service.stopProvimuxReadings)
	return h, wire, pd
}

func ultraRegistered(t *testing.T, auth *coreauth.Auth, want ...string) []*ModelInfo {
	t.Helper()
	models := GlobalModelRegistry().GetModelsForClient(auth.ID)
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("%s registered %v, want %v", auth.ID, ids, want)
	}
	return models
}

func TestProvimuxGoogleUltraPublishedPlan(t *testing.T) {
	ids := []string{"gemini-helium", "gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-3.5-flash-lite", "gemini-future"}
	plan := ultraPlan(ids...)
	plan.Readings[1].EffortLevels = []string{"low", "medium", "high", "xhigh"}
	plan.Readings[2].EffortLevels = []string{"low", "medium", "high"}
	plan.Readings[3].EffortLevels = []string{"low", "medium", "high", "xhigh"}
	plan.Readings[4].EffortLevels = []string{"minimal", "low", "medium", "high"}
	future := &plan.Readings[5]
	future.EffortLevels, future.Modalities.Input, future.Limits = nil, nil, readings.Limits{}
	future.Modalities.Output = []string{"text"}
	future.Variants = []string{"gemini-future-low"}
	if registry.LookupStaticModelInfoByChannel(future.Model, "google-ultra") != nil {
		t.Fatal("future fixture already has a static row")
	}
	h, _, pd := ultraDiscovery(t, plan)
	auth := ultraLogin(t, h, "ultra-plan.json", nil, nil)
	models := ultraRegistered(t, auth, ids...)
	for i, m := range models {
		r := plan.Readings[i]
		if m.Name != "models/"+r.Model || m.Type != "google-ultra" || m.Object != "model" || m.OwnedBy != "google" ||
			m.DisplayName != r.Name || m.Created != 0 || !slices.Equal(m.SupportedInputModalities, r.Modalities.Input) ||
			!slices.Equal(m.SupportedOutputModalities, r.Modalities.Output) {
			t.Fatalf("metadata for %s: %+v", r.Model, m)
		}
		if r.Model == future.Model {
			if m.ContextLength != 0 || m.InputTokenLimit != 0 || m.MaxCompletionTokens != 0 || m.OutputTokenLimit != 0 || m.Thinking != nil {
				t.Fatalf("invented capabilities: %+v", m)
			}
			continue
		}
		if m.ContextLength != 1048576 || m.InputTokenLimit != m.ContextLength || m.OutputTokenLimit != 65536 ||
			m.MaxCompletionTokens != m.OutputTokenLimit || m.Thinking == nil || !slices.Equal(m.Thinking.Levels, r.EffortLevels) ||
			m.Thinking.Min != 0 || m.Thinking.Max != 0 || m.Thinking.DynamicAllowed || m.Thinking.ZeroAllowed {
			t.Fatalf("limits or effort: %+v %+v", m, m.Thinking)
		}
	}
	first := h.service.provimuxGoogleUltraModels(h.service.cfg, auth)[0]
	first.SupportedInputModalities[0], first.Thinking.Levels[0] = "changed", "changed"
	second := ultraLogin(t, h, "ultra-second.json", map[string]string{"excluded_models": "gemini-4-*,gemini-future"}, nil)
	m := ultraRegistered(t, second, ids[0], ids[4])[0]
	if m.SupportedInputModalities[0] != "text" || m.Thinking.Levels[0] != "minimal" || len(pd.requestsSnapshot()) != 0 {
		t.Fatal("snapshot mutated or registration fetched data")
	}
	ultraRegistered(t, auth, ids...)
	// The process-wide status view cannot add models to this service.
	provimuxActiveReadings.set(nil, true, provimuxBuildTestCatalog(t, ultraPlan("gemini-foreign")), false, time.Time{}, nil)
	h.service.registerModelsForAuth(t.Context(), auth)
	ultraRegistered(t, auth, ids...)
}

func TestProvimuxGoogleUltraEligibility(t *testing.T) {
	plan := ultraPlan("gemini-ok", "gemini-list", "gemini-api", "gemini-unknown", "gemini-other", "gemini-no-api",
		"gemini-image", "gemini-mixed", "gemini-empty", "gemini-fold", "GEMINI-FOLD", "gemini-collision", "gemini-case",
		"gemini-variant-owner", "gemini-foo(high)", "gemini-one/two", "models/gemini-foo", "auto", "gemini-", "gemini-foo:bar", "gemini-foo ", "gemini-foo[1m]", "gemma-1")
	r := plan.Readings
	r[0].EffortLevels = []string{"low", "low", "auto", "unknown", "high"}
	r[0].Limits.MaxOutput = r[0].Limits.InputWindow
	r[0].APIs = []string{"generate-content", "interactions"}
	r[1].ListingOnly = true
	r[2].Access = new("api")
	r[3].Access = nil
	r[4].APIs = []string{"generate-content"}
	r[5].APIs = nil
	r[6].Modalities.Output = []string{"image"}
	r[7].Modalities.Output = []string{"text", "audio"}
	r[8].Modalities.Output = []string{}
	r[13].Variants = []string{"gemini-collision", "GEMINI-CASE"}
	google := ultraPlan("gemini-only-on-key")
	google.Provider = "google"
	h, _, _ := ultraDiscovery(t, plan, google)
	auth := ultraLogin(t, h, "ultra-eligibility.json", nil, nil)
	m := ultraRegistered(t, auth, "gemini-ok", "gemini-variant-owner")[0]
	if m.MaxCompletionTokens != 0 || m.OutputTokenLimit != 0 || m.Thinking == nil || !slices.Equal(m.Thinking.Levels, []string{"low", "high"}) {
		t.Fatalf("output guard or supported levels: %+v %+v", m, m.Thinking)
	}
}

func TestProvimuxGoogleUltraOriginAndPolicy(t *testing.T) {
	h, _, _ := ultraDiscovery(t, ultraPlan("gemini-helium"))
	const base = "https://generativelanguage.googleapis.com"
	for _, tc := range []struct {
		name, attribute, metadata, kind string
		native                          bool
	}{
		{"default", "", "", "oauth", true},
		{"metadata", "", base + "/v1beta/", "oauth", true},
		{"attribute", base, "https://relay.invalid", "oauth", true},
		{"relay", "https://relay.invalid", base, "oauth", false},
		{"metadata-relay", "", "https://relay.invalid", "oauth", false},
		{"plain", "http://generativelanguage.googleapis.com", "", "oauth", false},
		{"port", base + ":443", "", "oauth", false},
		{"path", base + "/proxy", "", "oauth", false},
		{"query", base + "?x=1", "", "oauth", false},
		{"key", "", "", "apikey", false},
	} {
		a := ultraLogin(t, h, "ultra-"+tc.name+".json", map[string]string{"auth_kind": tc.kind, "base_url": tc.attribute}, map[string]any{"base_url": tc.metadata})
		if tc.native {
			ultraRegistered(t, a, "gemini-helium")
			continue
		}
		if provimuxRegisteredModel(a, "gemini-helium") != nil || provimuxRegisteredModel(a, "gemini-flash-lite-latest") == nil {
			t.Fatalf("%s did not use the stock list", tc.name)
		}
	}
	cfg := h.service.cfg
	cfg.Home.Enabled = true
	home := ultraLogin(t, h, "ultra-home.json", nil, nil)
	cfg.Home.Enabled = false
	cfg.Models.PublishedLists = new(false)
	off := ultraLogin(t, h, "ultra-off.json", nil, nil)
	for _, a := range []*coreauth.Auth{home, off} {
		if provimuxRegisteredModel(a, "gemini-flash-lite-latest") == nil || provimuxRegisteredModel(a, "gemini-helium") != nil {
			t.Fatalf("bypass ignored for %s", a.ID)
		}
	}
	cfg.Models.PublishedLists = new(true)
	cfg.GoogleUltra = config.GoogleUltraConfig{}
	ultraRegistered(t, ultraLogin(t, h, "ultra-disabled.json", nil, nil))
}

func TestProvimuxGoogleUltraAliasPrefixAndSharedID(t *testing.T) {
	h, _, _ := ultraDiscovery(t, ultraPlan("gemini-helium", "gemini-3.5-flash-lite"))
	h.service.cfg.OAuthModelAlias = map[string][]config.OAuthModelAlias{"google-ultra": {{Name: "gemini-3.5-flash-lite", Alias: "gemini-flash-lite-latest", Fork: true}}}
	h.service.coreManager.SetOAuthModelAlias(h.service.cfg.OAuthModelAlias)
	a := ultraLogin(t, h, "ultra-shared.json", nil, nil)
	ultraRegistered(t, a, "gemini-helium", "gemini-3.5-flash-lite", "gemini-flash-lite-latest")
	clone := a.Clone()
	clone.ID, clone.FileName, clone.Prefix = "ultra-prefix.json", "ultra-prefix.json", "team"
	clone.Attributes["excluded_models"] = "gemini-helium"
	h.service.cfg.ForceModelPrefix = true
	prefixed := h.register(clone)
	h.service.registerModelsForAuth(t.Context(), prefixed)
	ultraRegistered(t, prefixed, "team/gemini-3.5-flash-lite", "team/gemini-flash-lite-latest")
	state, _ := (provimuxLiveListSource{}).ModelListLogin(prefixed, false, true, false)
	if len(state.Models) != 2 || state.Models[0].Source != "provimux" || state.Models[1].Source != "other" || len(state.Models[1].Sources) != 0 {
		t.Fatalf("prefix or alias provenance: %+v", state)
	}
	answer := h.post("/v1/chat/completions", chatBody("team/gemini-flash-lite-latest", false, ""), nil)
	h.checkSent(answer, prefixed, "generativelanguage.googleapis.com", "google-ai-ultra/gemini-3.5-flash-lite")
	h.register(&coreauth.Auth{ID: "gemini-shared", Provider: "gemini", Status: coreauth.StatusActive, Attributes: map[string]string{"auth_kind": "apikey", "api_key": "test-key"}}, "gemini-helium")
	status, _, body := proto3Do(t, h, http.MethodGet, "/v1/models", "", sentClientKey, http.Header{"X-Provimux-Protocol": {"3"}})
	accounts := ojson.GetBytes(body, `data.#(id=="gemini-helium").accounts`)
	var key, login bool
	for _, account := range accounts.Array() {
		pins := account.Get("keeper_pin")
		switch account.Get("provider").String() {
		case "gemini":
			key = account.Get("kind").String() == "apikey" && pins.Get("0").String() == "responses"
		case "google-ultra":
			login = account.Get("kind").String() == "oauth" && pins.IsArray() && len(pins.Array()) == 0 &&
				account.Get("forecast.expected").String() == "google-ai-ultra/gemini-helium"
		}
	}
	if status != 200 || !key || !login {
		t.Fatalf("shared model accounts %d: %s", status, body)
	}
}

func registerUltraRoute(t *testing.T, h *sentHarness, model, mode string) (*coreauth.Auth, string) {
	t.Helper()
	s := h.service
	login := ultraAccount("ultra-route.json", nil, map[string]any{"account_id": "original-google-subject"})
	route := "team/" + model
	if mode == "prefix" {
		login.Prefix = "team"
		s.cfg.ForceModelPrefix = true
	} else {
		route = "ultra-only"
		s.cfg.OAuthModelAlias = map[string][]config.OAuthModelAlias{"google-ultra": {{Name: model, Alias: route, Fork: false}}}
		s.coreManager.SetOAuthModelAlias(s.cfg.OAuthModelAlias)
	}
	a := h.register(login)
	s.registerModelsForAuth(t.Context(), a)
	ultraRegistered(t, a, route)
	return a, route
}

func ultraXHighBody(route, path string, stream bool) string {
	effort := `"generation_config":{"thinking_level":"xhigh"}`
	if path == "/v1/responses" {
		effort = `"reasoning":{"effort":"xhigh"}`
	}
	return fmt.Sprintf(`{"model":%q,"stream":%t,"input":"question",%s}`, route, stream, effort)
}

func TestProvimuxGoogleUltraPublicRouteWire(t *testing.T) {
	for _, mode := range []string{"prefix", "alias"} {
		for _, shared := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/shared=%t", mode, shared), func(t *testing.T) {
				testUltraPublicRouteWire(t, mode, shared)
			})
		}
	}
}

func testUltraPublicRouteWire(t *testing.T, mode string, shared bool) {
	const model = "gemini-helium"
	h, wire, pd := ultraDiscovery(t, ultraPlan(model))
	s := h.service
	a, route := registerUltraRoute(t, h, model, mode)
	var key *coreauth.Auth
	if shared {
		key = h.register(&coreauth.Auth{ID: "gemini-key", Provider: "gemini", Status: coreauth.StatusActive, Attributes: map[string]string{"auth_kind": "apikey", "api_key": "test-key"}}, model)
	}
	if s.coreManager.AuthSupportsKeeperPin(a, "responses") || s.coreManager.AuthSupportsKeeperPin(a, "messages") {
		t.Fatal("Ultra login gained a keeper pin")
	}
	const native = "/v1beta/interactions"
	send := func(path string, stream bool) (sentAnswer, ultraSeen) {
		t.Helper()
		h.stand.reset()
		wire.reset()
		answer := h.post(path, ultraXHighBody(route, path, stream), nil)
		seen, _ := wire.last()
		return answer, seen
	}
	check := func(path, want string) {
		t.Helper()
		for _, stream := range []bool{false, true} {
			answer, seen := send(path, stream)
			h.checkSent(answer, a, "generativelanguage.googleapis.com", "google-ai-ultra/"+model)
			if stream && len(parseSSEFrames([]byte(answer.body))) == 0 || !stream && !ojson.ValidBytes([]byte(answer.body)) {
				t.Fatalf("unexpected answer stream=%v: %s", stream, answer.body)
			}
			if ojson.GetBytes(seen.body, "model").String() != model || ojson.GetBytes(seen.body, "stream").Bool() != stream ||
				ojson.GetBytes(seen.body, "generation_config.thinking_level").String() != want || seen.apiKey != "" || seen.authorization != "Bearer provimux-test-ultra-token" {
				t.Fatalf("stream=%v want bare model and %s, sent %s", stream, want, seen.body)
			}
		}
	}
	check(native, "xhigh")
	check("/v1/responses", "xhigh")
	now := time.Now().Add(-time.Minute)
	changed := ultraPlan(model)
	changed.Readings[0].EffortLevels = []string{"low", "medium"}
	pd.serveListings("", now, changed)
	s.refreshProvimuxReadingsNow(t.Context(), s.currentConfig())
	ultraRegistered(t, a, route)
	// Native requests reject unsupported levels. Translated requests clamp
	// to the new maximum, which also differs from the default high.
	for _, stream := range []bool{false, true} {
		answer, seen := send(native, stream)
		if answer.status != http.StatusBadRequest || !strings.Contains(answer.body, "valid levels: low, medium") || seen.path != "" {
			t.Fatalf("withdrawn level: %d %s %s", answer.status, answer.body, seen.body)
		}
	}
	check("/v1/responses", "medium")
	pd.serveListings("", now.Add(time.Second), ultraPlan())
	s.refreshProvimuxReadingsNow(t.Context(), s.currentConfig())
	ultraRegistered(t, a)
	for _, stream := range []bool{false, true} {
		answer, seen := send(native, stream)
		if answer.status < 400 || seen.path != "" {
			t.Fatalf("removed route still served: %d %s %s", answer.status, answer.body, seen.body)
		}
	}
	if shared {
		if info := ultraRegistered(t, key, model)[0]; info.Thinking != nil || info.OwnedBy != "provimux-test" {
			t.Fatalf("Ultra capabilities leaked to Gemini: %+v", info)
		}
	}
}
