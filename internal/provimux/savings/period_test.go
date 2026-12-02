package savings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// A request is priced by the instant it was answered, in UTC, never by the local day it is counted under or by when it
// is saved (the review's cases). The summaries are the pinned worked examples' (modellists/testdata): Gemini 3.8 Flash,
// introductory 0.75 and 3.75 until its list_from 2027-01-01, then 1.50 and 7.50; acme/acme-large, 2 then 3 from its
// next_change at 2027-02-01T00:00:00Z; acme/acme-small, one price and no change. The zone is Bucharest (UTC+2).

const (
	flashRef = "google/gemini-3.8-flash"
	largeRef = "acme/acme-large"
	smallRef = "acme/acme-small"
)

// pinnedSummaries holds the worked examples' summaries of refs as the held document.
func pinnedSummaries(t *testing.T, refs ...string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "modellists", "testdata", "reading-examples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Dataset struct {
			Summaries []json.RawMessage `json:"summaries"`
		} `json:"dataset"`
	}
	if err = json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	held := map[string]json.RawMessage{}
	for _, summary := range examples.Dataset.Summaries {
		var head struct {
			Ref string `json:"ref"`
		}
		if json.Unmarshal(summary, &head) == nil {
			for _, ref := range refs {
				if head.Ref == ref {
					held[ref] = summary
				}
			}
		}
	}
	if len(held) != len(refs) {
		t.Fatalf("fixture: %d of %v in the worked examples", len(held), refs)
	}
	doc := &modellists.FiguresDocument{Summaries: held}
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return doc })
	t.Cleanup(func() { modellists.SetFiguresHeld(nil) })
}

// periodEnv is a recorder on a store, priced by the held summaries as the gateway prices (modellists.PriceOf and
// PriceChanges), its clock at start.
func periodEnv(t *testing.T, start time.Time) *testEnv {
	t.Helper()
	env := &testEnv{clock: &testClock{now: start}, prices: &testPrices{}, store: openTestStore(t, "")}
	env.r = newRecorder(options{
		now:          env.clock.Now,
		location:     bucharest,
		store:        func() (localStore, error) { return env.store, nil },
		priceOf:      modellists.PriceOf,
		priceChanges: modellists.PriceChanges,
		dataset:      func() (string, time.Time) { return "example000000001", start },
		entryOf:      func(_ context.Context, record coreusage.Record) string { return record.Model },
		interval:     time.Hour,
		flushTimeout: 200 * time.Millisecond,
	})
	return env
}

// uncached is one million uncached input tokens on entry, answered at the instant at (latency 0).
func uncached(entry string, at time.Time) coreusage.Record {
	return coreusage.Record{Provider: "gemini", Model: entry, AuthType: "apikey", RequestedAt: at,
		Detail: coreusage.Detail{InputTokens: 1_000_000}}
}

func (e *testEnv) costOf(t *testing.T, raw string) float64 {
	t.Helper()
	answer := e.query(t, raw)
	if answer.Totals.Estimate.PricedRequests != answer.Totals.Requests {
		t.Fatalf("%s: %d of %d requests priced", raw, answer.Totals.Estimate.PricedRequests, answer.Totals.Requests)
	}
	return answer.Totals.Estimate.CostUSD
}

// The review's first case: 1M uncached input answered at 23:59Z on 31 December and 1M at 00:01Z on 1 January are one
// local day in Bucharest (1 January), and cost 0.75 + 1.50 = $2.25, not $1.50 (one price for the day). Saved after
// both, and read before the save from memory alike.
func TestSavingsPricesEachRequestAtItsInstantAcrossAChange(t *testing.T) {
	pinnedSummaries(t, flashRef)
	// date-safe: the instants either side of the entry's list_from; the clock is set to them, never read from today.
	before, after := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, after)
	env.record(uncached(flashRef, before))
	env.record(uncached(flashRef, after))
	if got := env.costOf(t, "from=2027-01-01&to=2027-01-01"); !near(got, 2.25) { // date-safe: the local day of both
		t.Fatalf("from memory: $%v, want $2.25", got)
	}
	env.clock.Set(after.Add(5 * time.Minute))
	env.round()
	if got := env.costOf(t, "from=2027-01-01&to=2027-01-01"); !near(got, 2.25) { // date-safe: the same day
		t.Fatalf("saved: $%v, want $2.25", got)
	}
	day := storedDay(t, env.store, "2027-01-01") // date-safe: the same day
	if len(day.rows) != 2 || len(day.prices) != 2 || !near(day.prices[flashRef].In, 0.75) ||
		!near(day.prices[priceKey(flashRef, "2027-01-01T00:00:00Z")].In, 1.5) {
		t.Fatalf("the stored day: %d rows, prices %+v", len(day.rows), day.prices)
	}
}

// The review's second case: a request answered before the change and first saved after it is priced before it ($0.75),
// not at the price in effect when it is saved ($1.50).
func TestSavingsPricesARequestSavedAfterAChangeAtItsOwnInstant(t *testing.T) {
	pinnedSummaries(t, flashRef)
	// date-safe: an instant before the entry's list_from, and the clock after it; never compared with today.
	before := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	env := periodEnv(t, before.Add(2*time.Minute))
	env.record(uncached(flashRef, before))
	env.round()
	if got := env.costOf(t, "from=2027-01-01&to=2027-01-01"); !near(got, 0.75) { // date-safe: its local day
		t.Fatalf("$%v, want $0.75", got)
	}
	// And the latency counts: a request sent before the change and answered after it is priced after it.
	env.record(coreusage.Record{Provider: "gemini", Model: flashRef, AuthType: "apikey", RequestedAt: before, Latency: 2 * time.Minute,
		Detail: coreusage.Detail{InputTokens: 1_000_000}})
	env.round()
	if got := env.costOf(t, "from=2027-01-01&to=2027-01-01"); !near(got, 2.25) { // date-safe: its local day
		t.Fatalf("answered after the change: $%v, want $0.75 + $1.50", got)
	}
}

// A next_change is a change like a list_from: 1M either side of acme/acme-large's change at 2027-02-01T00:00:00Z costs
// 2 + 3 = $5.
func TestSavingsPricesEachRequestAtItsInstantAcrossANextChange(t *testing.T) {
	pinnedSummaries(t, largeRef)
	// date-safe: instants either side of the entry's next_change.at; the clock is set to them.
	change := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	env := periodEnv(t, change.Add(time.Hour))
	env.record(uncached(largeRef, change.Add(-time.Second)))
	env.record(uncached(largeRef, change))
	env.round()
	if got := env.costOf(t, "from=2027-02-01&to=2027-02-01"); !near(got, 5) { // date-safe: the local day of both
		t.Fatalf("$%v, want $5", got)
	}
}

// A day with no change is as before: the same cost, one row and one price per entry, stored under the entry alone and
// with no period.
func TestSavingsADayWithoutAChangeIsUnchanged(t *testing.T) {
	pinnedSummaries(t, flashRef, smallRef)
	// date-safe: a day well before the entry's list_from, and one for an entry with no change; the clock is set.
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	env := periodEnv(t, at.Add(time.Hour))
	env.record(uncached(flashRef, at))
	env.record(uncached(flashRef, at.Add(time.Hour)))
	env.record(uncached(smallRef, at))
	env.clock.Set(at.Add(2 * time.Hour))
	env.round()
	if got := env.costOf(t, "from=2026-12-15&to=2026-12-15"); !near(got, 2*0.75+0.5) { // date-safe: the day above
		t.Fatalf("$%v, want $2.00", got)
	}
	raw := string(env.store.raw(t, dayKey("2026-12-15"))) // date-safe: the day above
	day := storedDay(t, env.store, "2026-12-15")          // date-safe: the day above
	if len(day.rows) != 2 || len(day.prices) != 2 || day.prices[flashRef].In != 0.75 || day.prices[smallRef].In != 0.5 ||
		strings.Contains(raw, `"pp"`) || strings.Contains(raw, "@") {
		t.Fatalf("the stored day: %s", raw)
	}
}

// periodOf: the latest change at or before the instant, and "" before the first.
func TestPeriodOf(t *testing.T) {
	// date-safe: fixed instants of a pure function.
	a, b := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	for at, want := range map[time.Time]string{
		a.Add(-time.Nanosecond): "",
		a:                       "2027-01-01T00:00:00Z",
		b.Add(-time.Second):     "2027-01-01T00:00:00Z",
		b.Add(time.Hour):        "2027-02-01T00:00:00Z",
	} {
		if got := periodOf([]time.Time{a, b}, at); got != want {
			t.Errorf("%s: %q, want %q", at, got, want)
		}
	}
	if periodOf(nil, a) != "" {
		t.Error("no change, no period")
	}
}
