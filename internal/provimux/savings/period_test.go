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
	if len(day.rows) != 2 || len(day.prices) != 2 || !near(day.prices[priceID{e: flashRef}].In, 0.75) ||
		!near(day.prices[priceID{e: flashRef, pp: "2027-01-01T00:00:00Z"}].In, 1.5) {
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
	if len(day.rows) != 2 || len(day.prices) != 2 || day.prices[priceID{e: flashRef}].In != 0.75 || day.prices[priceID{e: smallRef}].In != 0.5 ||
		strings.Contains(raw, `"pp"`) || strings.Contains(raw, "period_prices") {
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
		if got := periodOf([]time.Time{a, b}, true, at); got != want {
			t.Errorf("%s: %q, want %q", at, got, want)
		}
	}
	if periodOf(nil, true, a) != "" {
		t.Error("no change, no period")
	}
	if periodOf(nil, false, a) != periodUnknown || periodOf([]time.Time{a, b}, false, b) != periodUnknown {
		t.Error("no schedule held: unknown, whatever the instant")
	}
}

// heldLater holds no summary until the returned function is called, then refs' summaries (the worked examples').
func heldLater(t *testing.T, refs ...string) func() {
	t.Helper()
	pinnedSummaries(t, refs...)
	held := modellists.HeldFigures()
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return nil })
	return func() { modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return held }) }
}

// The re-check's case: 1M Gemini 3.8 Flash input answered at 00:01Z on 1 January, after its list_from, while the gateway
// held no summary for it. Its schedule was unknown when it was answered, so once the summary arrives the row stays
// unpriced for good, with the reason prices_not_held: never $0.75 (the introductory price, read as if it were before
// the change), and not $1.50 inferred later either.
func TestSavingsARequestAnsweredBeforeItsScheduleWasHeldStaysUnpriced(t *testing.T) {
	arrive := heldLater(t, flashRef)
	// date-safe: an instant after the entry's list_from; the clock is set to it.
	at := time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, at)
	env.record(uncached(flashRef, at))
	env.round()
	arrive()
	for _, when := range []string{"before the save", "after the save"} {
		if when == "after the save" {
			env.clock.Set(at.Add(time.Hour))
			env.round()
		}
		answer := env.query(t, "from=2027-01-01&to=2027-01-01") // date-safe: the local day of the request
		if answer.Totals.Requests != 1 || answer.Totals.Estimate.PricedRequests != 0 || answer.Totals.Estimate.CostUSD != 0 ||
			len(answer.Models) != 1 || answer.Models[0].Price != nil || len(answer.Models[0].UnpricedReasons) != 1 ||
			answer.Models[0].UnpricedReasons[0] != unpricedPricesNotHeld {
			t.Fatalf("%s: %+v %+v", when, answer.Totals, answer.Models)
		}
	}
	day := storedDay(t, env.store, "2027-01-01") // date-safe: the same day
	for k, r := range day.rows {
		if k.pp != periodUnknown || r.pm != "" || len(day.prices) != 0 {
			t.Fatalf("the stored row: %+v %+v, prices %+v", k, r, day.prices)
		}
	}
}

// Unknown stays unknown, whatever the entry: an entry whose price states no dated change is not priced late either.
func TestSavingsAnEntryWithoutAChangeIsNotPricedLate(t *testing.T) {
	arrive := heldLater(t, smallRef)
	// date-safe: an instant the clock is set to.
	at := time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, at)
	env.record(uncached(smallRef, at))
	env.round()
	arrive()
	env.round()
	answer := env.query(t, "from=2027-01-01&to=2027-01-01") // date-safe: the request's day
	if answer.Totals.Estimate.PricedRequests != 0 || len(answer.Models) != 1 || answer.Models[0].Price != nil ||
		len(answer.Models[0].UnpricedReasons) != 1 || answer.Models[0].UnpricedReasons[0] != unpricedPricesNotHeld {
		t.Fatalf("%+v %+v", answer.Totals.Estimate, answer.Models)
	}
}

// The narrow re-check's case: google-vertex/gemini-4-neon answered at 00:01Z after its change of 12 January, while no
// summary was held. The first summary held states the change (next_change at 00:00Z), the refreshed one has dropped it,
// as providers.dev's publisher does once it has passed, and states the new rates alone ($3.00). The row is unpriced
// through both: never $3.00, never $2.00.
func TestSavingsAnUnknownScheduleStaysUnknownThroughRefreshes(t *testing.T) {
	const neon = "google-vertex/gemini-4-neon"
	raw, err := os.ReadFile(filepath.Join("..", "modellists", "testdata", "reading-examples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Dataset struct {
			Summaries []map[string]any `json:"summaries"`
		} `json:"dataset"`
	}
	if err = json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	var large map[string]any
	for _, summary := range examples.Dataset.Summaries {
		if summary["ref"] == largeRef {
			large = summary
		}
	}
	// acme/acme-large's summary (2, then 3) under the entry's id, its change on 12 January.
	large["ref"], large["provider"], large["model"] = neon, "google-vertex", "gemini-4-neon"
	publication := large["price_at_publication"].(map[string]any)
	change := publication["next_change"].(map[string]any)
	change["at"] = "2027-01-12T00:00:00Z" // date-safe: the entry's change, compared only with the answer's instant
	first, _ := json.Marshal(large)
	publication["rates"], publication["next_change"] = change["rates"], nil
	refreshed, _ := json.Marshal(large)
	var doc *modellists.FiguresDocument
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return doc })
	t.Cleanup(func() { modellists.SetFiguresHeld(nil) })

	// date-safe: an instant after the entry's change; the clock is set to it.
	at := time.Date(2027, 1, 12, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, at)
	env.record(uncached(neon, at))
	env.round()
	for i, summary := range []json.RawMessage{first, refreshed} {
		doc = &modellists.FiguresDocument{Summaries: map[string]json.RawMessage{neon: summary}}
		env.clock.Set(at.Add(time.Duration(i+1) * time.Hour))
		env.round()
		answer := env.query(t, "from=2027-01-12&to=2027-01-12") // date-safe: the request's local day
		if answer.Totals.Requests != 1 || answer.Totals.Estimate.PricedRequests != 0 || answer.Totals.Estimate.CostUSD != 0 ||
			len(answer.Models) != 1 || answer.Models[0].Price != nil || answer.Models[0].UnpricedReasons[0] != unpricedPricesNotHeld {
			t.Fatalf("summary %d: %+v %+v", i+1, answer.Totals.Estimate, answer.Models)
		}
	}
	day := storedDay(t, env.store, "2027-01-12") // date-safe: the same day
	for k, r := range day.rows {
		if k.pp != periodUnknown || r.pm != "" || len(day.prices) != 0 {
			t.Fatalf("the stored row: %+v %+v, prices %+v", k, r, day.prices)
		}
	}
	// A request answered once the summary is held is priced as usual: $3.00 after the change.
	env.record(uncached(neon, at.Add(3*time.Hour)))
	env.round()
	if answer := env.query(t, "from=2027-01-12&to=2027-01-12"); answer.Totals.Estimate.PricedRequests != 1 || !near(answer.Totals.Estimate.CostUSD, 3) { // date-safe: the same day
		t.Fatalf("a request answered with the summary held: %+v", answer.Totals.Estimate)
	}
}

// An entry id may hold an "@" (google-vertex/claude-fable-5-2@default): the period is a field of its own, never part of
// the id, so the id is byte-identical in the answer before and after a save and in the stored row and price, on a day
// with no change and on one with a change.
func TestSavingsAnEntryIDWithAnAtSignStaysAsItIs(t *testing.T) {
	const fable = "google-vertex/claude-fable-5-2@default"
	raw, err := os.ReadFile(filepath.Join("..", "modellists", "testdata", "reading-examples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Dataset struct {
			Summaries []map[string]any `json:"summaries"`
		} `json:"dataset"`
	}
	if err = json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	var large map[string]any
	for _, summary := range examples.Dataset.Summaries {
		if summary["ref"] == largeRef {
			large = summary
		}
	}
	// acme/acme-large's summary (2, then 3 from 2027-02-01T00:00:00Z) under the entry's id.
	large["ref"], large["provider"], large["model"] = fable, "google-vertex", "claude-fable-5-2@default"
	summary, _ := json.Marshal(large)
	doc := &modellists.FiguresDocument{Summaries: map[string]json.RawMessage{fable: summary}}
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return doc })
	t.Cleanup(func() { modellists.SetFiguresHeld(nil) })
	for _, c := range []struct {
		name, day string
		at        []time.Time
		cost      float64
	}{
		// date-safe: a day before the entry's change, and the day of it; the clock is set to them.
		{"a day with no change", "2027-01-15", []time.Time{time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)}, 2},
		{"a day with a change", "2027-02-01", []time.Time{time.Date(2027, 1, 31, 23, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 1, 0, 0, 0, time.UTC)}, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := periodEnv(t, c.at[len(c.at)-1].Add(time.Hour))
			for _, at := range c.at {
				env.record(uncached(fable, at))
			}
			query := "from=" + c.day + "&to=" + c.day
			ids := func(when string) {
				answer := env.query(t, query)
				if len(answer.Models) != 1 || answer.Models[0].Price == nil || answer.Models[0].Price.ID != fable || !near(answer.Totals.Estimate.CostUSD, c.cost) {
					t.Fatalf("%s: %+v %+v", when, answer.Totals.Estimate, answer.Models)
				}
			}
			ids("before the save")
			env.round()
			ids("after the save")
			day := storedDay(t, env.store, c.day)
			for k, r := range day.rows {
				if k.e != fable || r.pm != fable {
					t.Fatalf("the stored row: entry %q, price id %q", k.e, r.pm)
				}
			}
			for id := range day.prices {
				if id.e != fable {
					t.Fatalf("the stored price's entry: %q", id.e)
				}
			}
			if stored := string(env.store.raw(t, dayKey(c.day))); strings.Count(stored, `"`+fable+`"`) < 2 {
				t.Fatalf("the stored day: %s", stored)
			}
		})
	}
}

// The chief's case: a request answered at 23:59Z on 31 December, before Gemini 3.8 Flash's introductory price ends,
// is priced then ($0.75). The Mac sleeps; at wake the gateway holds a refreshed summary that has dropped the elapsed
// change and states the list price alone ($1.50), and only then is the day saved and read. The row keeps $0.75: its
// price was decided when its answer was recorded, and is never derived again from a later summary.
func TestSavingsARefreshBeforeTheSaveChangesNoPrice(t *testing.T) {
	pinnedSummaries(t, flashRef)
	held := modellists.HeldFigures()
	// date-safe: an instant before the entry's list_from; the clock is set to it and later.
	at := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	env := periodEnv(t, at)
	env.record(uncached(flashRef, at))
	var flash map[string]any
	if err := json.Unmarshal(held.Summary(flashRef), &flash); err != nil {
		t.Fatal(err)
	}
	delete(flash["pricing"].(map[string]any), "introductory") // the refreshed summary: the change has elapsed
	refreshed, _ := json.Marshal(flash)
	doc := &modellists.FiguresDocument{Summaries: map[string]json.RawMessage{flashRef: refreshed}}
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return doc })
	env.clock.Set(at.Add(8 * time.Hour))
	if got := env.costOf(t, "from=2027-01-01&to=2027-01-01"); !near(got, 0.75) { // date-safe: the request's local day
		t.Fatalf("read before the save: $%v, want $0.75", got)
	}
	env.round()
	if got := env.costOf(t, "from=2027-01-01&to=2027-01-01"); !near(got, 0.75) { // date-safe: the same day
		t.Fatalf("saved after the refresh: $%v, want $0.75", got)
	}
}

// A change published and elapsed between the answer and the save: acme/acme-small answered at its one price ($0.50),
// then a summary whose next_change, already past, states $2.00. The row keeps $0.50.
func TestSavingsAChangePublishedAfterTheAnswerChangesNoPrice(t *testing.T) {
	pinnedSummaries(t, smallRef)
	held := modellists.HeldFigures()
	// date-safe: instants the clock is set to; the change's instant is compared only with them.
	at := time.Date(2027, 1, 20, 10, 0, 0, 0, time.UTC)
	env := periodEnv(t, at)
	env.record(uncached(smallRef, at))
	var small map[string]any
	if err := json.Unmarshal(held.Summary(smallRef), &small); err != nil {
		t.Fatal(err)
	}
	publication := small["price_at_publication"].(map[string]any)
	rates := publication["rates"].([]any)
	dearer := make([]any, 0, len(rates))
	for _, rate := range rates {
		copied := map[string]any{}
		for k, v := range rate.(map[string]any) {
			copied[k] = v
		}
		copied["amount"] = copied["amount"].(float64) * 4
		dearer = append(dearer, copied)
	}
	publication["next_change"] = map[string]any{"at": "2027-01-20T10:30:00Z", "rates": dearer}
	changed, _ := json.Marshal(small)
	doc := &modellists.FiguresDocument{Summaries: map[string]json.RawMessage{smallRef: changed}}
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument { return doc })
	env.clock.Set(at.Add(time.Hour))
	env.round()
	if got := env.costOf(t, "from=2027-01-20&to=2027-01-20"); !near(got, 0.5) { // date-safe: the request's day
		t.Fatalf("$%v, want $0.50", got)
	}
}
