package cliproxy

import (
	"fmt"
	"strings"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
)

// release_date on GET /provimux/model-routes and, while the rule applies, on GET /provimux/virtual-models' others, from
// the entry the gateway expects before any answer: an OpenRouter key (prefixed: every name also as team/<name>) names
// openrouter/<model>, a key at a house host names none. The names the switch holds back carry their dates in others.
const releaseDateConfig = `api-keys:
  openai-compatibility:
    - name: provimux-test-router
      base-url: https://openrouter.ai/api/v1
      prefix: team
      models:
        - name: lab/dated
          alias: dated
        - name: lab/month
        - name: lab/undated
      keys:
        - api-key: fixture-router-key
    - name: provimux-test-house
      base-url: https://llm.provimux-test.example/v1
      models:
        - name: lab/dated
          alias: dated
        - name: lab/month
      keys:
        - api-key: fixture-house-key
`

func releaseDateCatalog(t *testing.T) *readings.Catalog {
	t.Helper()
	// date-safe: release dates are catalog values compared as text; nothing here reads the clock.
	dates := map[string]*string{"lab/dated": new("2026-06-15"), "lab/month": new("2026-06"), "lab/undated": nil}
	list := make([]readings.Reading, 0, len(dates))
	for model, date := range dates {
		reading := provimuxTestReading("openrouter", model, nil, nil)
		reading.ReleaseDate = date
		list = append(list, reading)
	}
	return provimuxBuildTestCatalog(t, readings.ProviderReadings{Provider: "openrouter", Readings: list})
}

// releaseDates reads release_date per name from model-routes' models and from virtual-models' others; a name without
// the key maps to "".
func releaseDates(t *testing.T, h *sentHarness) (routes, others map[string]string) {
	t.Helper()
	type named struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		ReleaseDate *string `json:"release_date"`
	}
	read := func(path string) map[string]string {
		raw := reviewGet(t, h, path, namesManagementKey)
		var body struct {
			Models []named `json:"models"`
			Others []named `json:"others"`
		}
		if err := moejson.Unmarshal(raw, &body); err != nil {
			t.Fatalf("%s: %v %s", path, err, raw)
		}
		dates := map[string]string{}
		for _, item := range append(body.Models, body.Others...) {
			dates[item.ID+item.Name] = releaseDateValue(t, item.ReleaseDate, raw)
		}
		return dates
	}
	return read("/v8/management/provimux/model-routes"), read("/v8/management/provimux/virtual-models")
}

func releaseDateValue(t *testing.T, date *string, raw []byte) string {
	t.Helper()
	if date == nil {
		return ""
	}
	if *date == "" {
		t.Fatalf("an empty release_date: %s", raw)
	}
	return *date
}

func TestProvimuxReleaseDateOfExpectedEntries(t *testing.T) {
	// date-safe: the dates releaseDateCatalog states, as text.
	want := map[string]string{
		"dated": "2026-06-15", "team/dated": "2026-06-15", "lab/month": "2026-06", "team/lab/month": "2026-06",
		"lab/undated": "", "team/lab/undated": "",
	}
	for _, only := range []bool{false, true} {
		t.Run(fmt.Sprintf("only-virtual-models %v", only), func(t *testing.T) {
			h := newSentHarness(t, releaseDateConfig+fmt.Sprintf("models:\n  answered-by: true\n  only-virtual-models:\n    enabled: %v\n", only))
			provimuxSetTestCatalog(t, h, releaseDateCatalog(t))
			routes, others := releaseDates(t, h)
			// dated and team/dated are the virtual model and its copy: model-routes lists them, others never.
			for _, name := range []string{"dated", "team/dated"} {
				if got, ok := routes[name]; !ok || got != want[name] {
					t.Fatalf("model-routes %s: %q (listed %v), want %q", name, got, ok, want[name])
				}
				if _, ok := others[name]; ok {
					t.Fatalf("others lists the virtual model's %s", name)
				}
			}
			for _, name := range []string{"lab/month", "team/lab/month", "lab/undated", "team/lab/undated"} {
				// Off, others is dated nowhere: the console reads the dates from model-routes.
				wantOther := ""
				if only {
					wantOther = want[name]
				}
				if got, ok := others[name]; !ok || got != wantOther {
					t.Fatalf("others %s: %q (listed %v), want %q", name, got, ok, wantOther)
				}
				// Off, model-routes lists the name too, with the same date; on, it lists only what the switch serves.
				if got, ok := routes[name]; ok != !only || ok && got != want[name] {
					t.Fatalf("model-routes %s: %q (listed %v)", name, got, ok)
				}
			}
			if len(others) != 4 {
				t.Fatalf("others %v", others)
			}

			// models.answered-by off: no route names an entry and neither list carries a date.
			next := h.service.currentConfig().CloneForRuntime()
			next.Models.AnsweredBy = new(false)
			h.service.applyWatcherConfigUpdate(next)
			for _, path := range []string{"/v8/management/provimux/model-routes", "/v8/management/provimux/virtual-models"} {
				if raw := reviewGet(t, h, path, namesManagementKey); strings.Contains(string(raw), "release_date") {
					t.Fatalf("%s with models.answered-by off: %s", path, raw)
				}
			}
		})
	}
}
