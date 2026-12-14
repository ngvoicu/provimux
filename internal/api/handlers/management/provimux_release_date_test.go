package management

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: release_date on GET /provimux/model-routes (models[]) and, while the rule applies, on GET
// /provimux/virtual-models (others[]): the providers.dev date of the entries a model's routes name. The expected entry needs sdk/cliproxy's routing, so here the
// entries are named by the record of answers; sdk/cliproxy's TestProvimuxReleaseDateOfExpectedEntries covers the rest.

// date-safe: release dates are catalog values compared as text; nothing here reads the clock.
var releaseDateTestReadings = map[string]*string{"day": provimuxStringOf("2026-06-15"), "month": provimuxStringOf("2026-06"), "earlier-month": provimuxStringOf("2026-05"), "undated": nil}

func provimuxStringOf(value string) *string { return &value }

func releaseDateTestCatalog(t *testing.T) *readings.Catalog {
	t.Helper()
	list := make([]readings.Reading, 0, len(releaseDateTestReadings))
	for model, date := range releaseDateTestReadings {
		list = append(list, readings.Reading{Provider: "p", Model: model, Name: model, Entry: true, ReleaseDate: date})
	}
	return provimuxTestCatalog(t, readings.ProviderReadings{Provider: "p", Readings: list})
}

// A model's date over its routes: every route's entries, the earliest date, a day before its month; a route that names
// no entry, or whose entry states none, is passed over. Without a catalog or a named entry there is none.
func TestProvimuxModelReleaseDate(t *testing.T) {
	catalog := releaseDateTestCatalog(t)
	answered := func(refs ...string) provimuxRoute {
		items := make([]provimuxRouteAnswered, 0, len(refs))
		for _, ref := range refs {
			items = append(items, provimuxRouteAnswered{Entry: provimuxStringOf(ref)})
		}
		return provimuxRoute{Answered: &items, Expected: &modellists.ExpectedEntry{}}
	}
	expected := func(ref string) provimuxRoute {
		return provimuxRoute{Answered: &[]provimuxRouteAnswered{}, Expected: &modellists.ExpectedEntry{Ref: ref}}
	}
	for _, tc := range []struct {
		name   string
		routes []provimuxRoute
		want   string
	}{
		{"an expected entry", []provimuxRoute{expected("p/day")}, "2026-06-15"}, // date-safe: a catalog value
		{"a month", []provimuxRoute{answered("p/month")}, "2026-06"},
		{"a day before its month, over two routes", []provimuxRoute{answered("p/month"), expected("p/day")}, "2026-06-15"}, // date-safe: a catalog value
		{"the earliest, over one route's answers", []provimuxRoute{answered("p/day", "p/earlier-month")}, "2026-05"},
		{"a route naming none leaves it", []provimuxRoute{{}, expected("p/day"), expected("")}, "2026-06-15"}, // date-safe: a catalog value
		{"an undated entry leaves it", []provimuxRoute{answered("p/undated"), answered("p/month")}, "2026-06"},
		{"undated", []provimuxRoute{answered("p/undated"), expected("p/missing")}, ""},
		{"no entry named", []provimuxRoute{{}, expected("")}, ""},
	} {
		got := provimuxValue(provimuxModelReleaseDate(catalog, tc.routes))
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := provimuxModelReleaseDate(nil, []provimuxRoute{expected("p/day")}); got != nil {
		t.Fatalf("without a catalog: %q", *got)
	}
}

// releaseDateFixture is the gateway as shipped with models.answered-by on (cfg: the switch) and two keys whose
// answers named entries of the held catalog: key A for every name, key B for "rd-dated" (the day's month) and
// "rd-earliest" (an earlier month). "rd-half" is named on A only; "rd-undated" names an entry without a date;
// "rd-unnamed" names none. "opus" is the config's virtual model.
func releaseDateFixture(t *testing.T, cfg *config.Config) *Handler {
	t.Helper()
	t.Cleanup(origin.ShippedGatewayForTests(true))
	was := logging.SetProvimuxAnsweredBy(true)
	coreauth.SetProvimuxMarkerKey([]byte("provimux-test-release-date-key-32"))
	named := map[string]string{
		"rd-key-a rd-dated": "p/day", "rd-key-a team/rd-dated": "p/day", "rd-key-a rd-earliest": "p/day",
		"rd-key-a rd-half": "p/day", "rd-key-a rd-undated": "p/undated", "rd-key-a opus": "p/day",
		"rd-key-b rd-dated": "p/month", "rd-key-b rd-earliest": "p/earlier-month",
	}
	coreauth.SetProvimuxAnswered(func(string, string) string { return "" }, func(_ string, all bool, authID, _, model string) []coreauth.ProvimuxAnsweredItem {
		if !all {
			t.Errorf("the management lists read one client's record (%s %s)", authID, model)
		}
		if entry, ok := named[authID+" "+model]; ok {
			return []coreauth.ProvimuxAnsweredItem{{Entry: entry, At: provimuxTestNow}}
		}
		return nil
	})
	t.Cleanup(func() {
		coreauth.SetProvimuxAnswered(nil, nil)
		coreauth.SetProvimuxMarkerKey(nil)
		logging.SetProvimuxAnsweredBy(was)
	})
	keyA := &coreauth.Auth{ID: "rd-key-a", Provider: "claude", Attributes: map[string]string{"api_key": "sk-rd-a"}}
	keyB := &coreauth.Auth{ID: "rd-key-b", Provider: "claude", Attributes: map[string]string{"api_key": "sk-rd-b"}}
	h := virtualModelsFixture(t, cfg,
		virtualModelsAccount{keyA, virtualModelsList("opus", "rd-dated", "team/rd-dated", "rd-earliest", "rd-half", "rd-undated", "rd-unnamed")},
		virtualModelsAccount{keyB, virtualModelsList("rd-dated", "rd-earliest", "rd-half")})
	catalog := releaseDateTestCatalog(t)
	h.authManager.SetProvimuxUsageHooks(&coreauth.ProvimuxUsageHooks{Catalog: func() *readings.Catalog { return catalog }})
	return h
}

// date-safe: the dates releaseDateFixture's entries state, as text.
var releaseDateFixtureWant = map[string]string{"opus": "2026-06-15", "rd-dated": "2026-06-15", "team/rd-dated": "2026-06-15", "rd-earliest": "2026-05", "rd-half": "2026-06-15"}

type releaseDateBody struct {
	Models []struct {
		ID          string  `json:"id"`
		ReleaseDate *string `json:"release_date"`
	} `json:"models"`
	Others []struct {
		Name        string  `json:"name"`
		ReleaseDate *string `json:"release_date"`
	} `json:"others"`
}

func releaseDateModelRoutes(t *testing.T, h *Handler) (map[string]*string, []byte) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v8/management/provimux/model-routes", nil)
	h.ProvimuxModelRoutes(ctx)
	var body releaseDateBody
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &body) != nil {
		t.Fatalf("model-routes: %d %s", recorder.Code, recorder.Body.String())
	}
	dates := map[string]*string{}
	for _, model := range body.Models {
		dates[model.ID] = model.ReleaseDate
	}
	return dates, recorder.Body.Bytes()
}

func releaseDateOthers(t *testing.T, h *Handler) (map[string]*string, []byte) {
	t.Helper()
	_, raw := virtualModelsGet(t, h)
	var body releaseDateBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	dates := map[string]*string{}
	for _, other := range body.Others {
		dates[other.Name] = other.ReleaseDate
	}
	return dates, raw
}

// releaseDateCheck checks that dates lists exactly names, each with its date in releaseDateFixtureWant (dated) or
// with none at all (not dated).
func releaseDateCheck(t *testing.T, what string, dates map[string]*string, raw []byte, dated bool, names ...string) {
	t.Helper()
	if len(dates) != len(names) {
		t.Fatalf("%s: %d names, want %v: %s", what, len(dates), names, raw)
	}
	for _, name := range names {
		got, listed := dates[name]
		want, known := releaseDateFixtureWant[name]
		switch {
		case !listed:
			t.Fatalf("%s: %s not listed: %s", what, name, raw)
		case dated && known && (got == nil || *got != want):
			t.Fatalf("%s: %s release_date %v, want %s: %s", what, name, got, want, raw)
		case (!dated || !known) && got != nil:
			t.Fatalf("%s: %s release_date %q, want none: %s", what, name, *got, raw)
		}
	}
	// A name without a date has no key at all: null is never written.
	if strings.Contains(string(raw), `"release_date":null`) || !dated && strings.Contains(string(raw), "release_date") {
		t.Fatalf("%s: release_date written: %s", what, raw)
	}
}

// With the switch off, model-routes lists every name, a prefixed one with its entry's date, a name whose entries state
// none or that names none without the key. others (every name but the virtual model) carries no date: the console
// reads them from model-routes.
func TestProvimuxReleaseDateOnModelRoutes(t *testing.T) {
	h := releaseDateFixture(t, virtualModelsCfg(false))
	routes, raw := releaseDateModelRoutes(t, h)
	releaseDateCheck(t, "model-routes", routes, raw, true, "opus", "rd-dated", "team/rd-dated", "rd-earliest", "rd-half", "rd-undated", "rd-unnamed")
	others, raw := releaseDateOthers(t, h)
	releaseDateCheck(t, "others", others, raw, false, "rd-dated", "team/rd-dated", "rd-earliest", "rd-half", "rd-undated", "rd-unnamed")
}

// With the switch on, the names it holds back carry in others the date model-routes gives them with the switch off
// (releaseDateFixtureWant), prefixed ones included; model-routes lists only the virtual model. The answer validates
// against the contract.
func TestProvimuxReleaseDateOfHeldBackNames(t *testing.T) {
	h := releaseDateFixture(t, virtualModelsCfg(true))
	others, raw := releaseDateOthers(t, h)
	releaseDateCheck(t, "others", others, raw, true, "rd-dated", "team/rd-dated", "rd-earliest", "rd-half", "rd-undated", "rd-unnamed")
	provimuxValidate(t, "VirtualModelsResponse", raw)
	routes, raw := releaseDateModelRoutes(t, h)
	releaseDateCheck(t, "model-routes", routes, raw, true, "opus")
}

// In Home mode the switch is on but the rule does not apply: others carries no date.
func TestProvimuxReleaseDateNoneInHomeMode(t *testing.T) {
	cfg := virtualModelsCfg(true)
	cfg.Home.Enabled = true
	h := releaseDateFixture(t, cfg)
	others, raw := releaseDateOthers(t, h)
	releaseDateCheck(t, "others", others, raw, false, "rd-dated", "team/rd-dated", "rd-earliest", "rd-half", "rd-undated", "rd-unnamed")
}

// With models.answered-by off no route names an entry: neither answer carries the key, whatever the catalog states.
func TestProvimuxReleaseDateNoneWithAnsweredByOff(t *testing.T) {
	h := releaseDateFixture(t, virtualModelsCfg(true))
	logging.SetProvimuxAnsweredBy(false)
	_, routes := releaseDateModelRoutes(t, h)
	_, others := releaseDateOthers(t, h)
	for _, raw := range [][]byte{routes, others} {
		if strings.Contains(string(raw), "release_date") {
			t.Fatalf("release_date with models.answered-by off: %s", raw)
		}
	}
}
