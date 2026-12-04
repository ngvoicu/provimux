package savings

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// A request is priced by the instant it was answered, in UTC, never by the local day it is counted under or by when it
// is saved (legacy v1 period-pricing storage tests). The synthetic schedules stand in for introductory and scheduled
// rate changes: Gemini 3.8 Flash, introductory 0.75 and 3.75 until 2027-01-01, then 1.50 and 7.50; acme/acme-large,
// 2 then 3 from 2027-02-01T00:00:00Z; acme/acme-small, 0.50 and no change. The zone is Bucharest (UTC+2).

const (
	flashRef = "google/gemini-3.8-flash"
	largeRef = "acme/acme-large"
	smallRef = "acme/acme-small"
)

type scheduledStep struct {
	from  time.Time // zero for the initial rate
	price publishedPrice
}

type testPeriodSchedule struct {
	mu      sync.RWMutex
	entries map[string][]scheduledStep
}

func newTestPeriodSchedule(entries map[string][]scheduledStep) *testPeriodSchedule {
	return &testPeriodSchedule{entries: entries}
}

func (s *testPeriodSchedule) set(entries map[string][]scheduledStep) {
	s.mu.Lock()
	s.entries = entries
	s.mu.Unlock()
}

func (s *testPeriodSchedule) priceOf(ref string, at time.Time) (publishedPrice, bool) {
	s.mu.RLock()
	steps, ok := s.entries[ref]
	s.mu.RUnlock()
	if !ok || len(steps) == 0 {
		return publishedPrice{}, false
	}
	chosen := steps[0].price
	for _, step := range steps[1:] {
		if !at.Before(step.from) {
			chosen = step.price
		}
	}
	return chosen, true
}

func (s *testPeriodSchedule) priceChanges(ref string) ([]time.Time, bool) {
	s.mu.RLock()
	steps, ok := s.entries[ref]
	s.mu.RUnlock()
	if !ok || len(steps) == 0 {
		return nil, false
	}
	var changes []time.Time
	for _, step := range steps {
		if !step.from.IsZero() {
			changes = append(changes, step.from)
		}
	}
	return changes, true
}

func defaultPeriodEntries() map[string][]scheduledStep {
	// date-safe: fixed schedule boundaries compared only with fixed test clocks.
	jan1 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	feb1 := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	return map[string][]scheduledStep{
		flashRef: {
			{price: pp(0.75, 3.75, nil)},
			{from: jan1, price: pp(1.5, 7.5, nil)},
		},
		largeRef: {
			{price: pp(2, 10, nil)},
			{from: feb1, price: pp(3, 15, nil)},
		},
		smallRef: {
			{price: pp(0.5, 2.5, nil)},
		},
	}
}

// periodEnv is a recorder on a store, priced by sched, its clock at start.
func periodEnv(t *testing.T, start time.Time, sched *testPeriodSchedule) *testEnv {
	t.Helper()
	env := &testEnv{clock: &testClock{now: start}, prices: &testPrices{}, store: openTestStore(t, "")}
	env.r = newRecorder(options{
		now:          env.clock.Now,
		location:     bucharest,
		store:        func() (localStore, error) { return env.store, nil },
		priceOf:      sched.priceOf,
		priceChanges: sched.priceChanges,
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
	sched := newTestPeriodSchedule(defaultPeriodEntries())
	// date-safe: the instants either side of the entry's list_from; the clock is set to them, never read from today.
	before, after := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, after, sched)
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
	// date-safe: schedule change instant for the test fixture above.
	if len(day.rows) != 2 || len(day.prices) != 2 || !near(day.prices[priceID{e: flashRef}].In, 0.75) ||
		!near(day.prices[priceID{e: flashRef, pp: "2027-01-01T00:00:00Z"}].In, 1.5) {
		t.Fatalf("the stored day: %d rows, prices %+v", len(day.rows), day.prices)
	}
}

// The review's second case: a request answered before the change and first saved after it is priced before it ($0.75),
// not at the price in effect when it is saved ($1.50).
func TestSavingsPricesARequestSavedAfterAChangeAtItsOwnInstant(t *testing.T) {
	sched := newTestPeriodSchedule(defaultPeriodEntries())
	// date-safe: an instant before the entry's list_from, and the clock after it; never compared with today.
	before := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	env := periodEnv(t, before.Add(2*time.Minute), sched)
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
	sched := newTestPeriodSchedule(defaultPeriodEntries())
	// date-safe: instants either side of the entry's next_change.at; the clock is set to them.
	change := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	env := periodEnv(t, change.Add(time.Hour), sched)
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
	sched := newTestPeriodSchedule(defaultPeriodEntries())
	// date-safe: a day well before the entry's list_from, and one for an entry with no change; the clock is set.
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	env := periodEnv(t, at.Add(time.Hour), sched)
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

// The re-check's case: 1M Gemini 3.8 Flash input answered at 00:01Z on 1 January, after its list_from, while the gateway
// held no schedule for it. Its schedule was unknown when it was answered, so once the schedule arrives the row stays
// unpriced for good, with the reason prices_not_held.
func TestSavingsARequestAnsweredBeforeItsScheduleWasHeldStaysUnpriced(t *testing.T) {
	sched := newTestPeriodSchedule(nil)
	// date-safe: an instant after the entry's list_from; the clock is set to it.
	at := time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, at, sched)
	env.record(uncached(flashRef, at))
	env.round()
	sched.set(defaultPeriodEntries())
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
	sched := newTestPeriodSchedule(nil)
	// date-safe: an instant the clock is set to.
	at := time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	env := periodEnv(t, at, sched)
	env.record(uncached(smallRef, at))
	env.round()
	sched.set(defaultPeriodEntries())
	env.round()
	answer := env.query(t, "from=2027-01-01&to=2027-01-01") // date-safe: the request's day
	if answer.Totals.Estimate.PricedRequests != 0 || len(answer.Models) != 1 || answer.Models[0].Price != nil ||
		len(answer.Models[0].UnpricedReasons) != 1 || answer.Models[0].UnpricedReasons[0] != unpricedPricesNotHeld {
		t.Fatalf("%+v %+v", answer.Totals.Estimate, answer.Models)
	}
}

// The narrow re-check's case: google-vertex/gemini-4-neon answered at 00:01Z after its change of 12 January, while no
// schedule was held. The first schedule states the change (at 00:00Z), the refreshed one has dropped it and states
// the new rates alone ($3.00). The row is unpriced through both: never $3.00, never $2.00.
func TestSavingsAnUnknownScheduleStaysUnknownThroughRefreshes(t *testing.T) {
	const neon = "google-vertex/gemini-4-neon"
	// date-safe: an instant after the entry's change; the clock is set to it.
	changeAt := time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC)
	at := time.Date(2027, 1, 12, 0, 1, 0, 0, time.UTC)
	first := []scheduledStep{
		{price: pp(2, 10, nil)},
		{from: changeAt, price: pp(3, 15, nil)},
	}
	refreshed := []scheduledStep{
		{price: pp(3, 15, nil)},
	}
	sched := newTestPeriodSchedule(nil)
	env := periodEnv(t, at, sched)
	env.record(uncached(neon, at))
	env.round()
	for i, steps := range [][]scheduledStep{first, refreshed} {
		sched.set(map[string][]scheduledStep{neon: steps})
		env.clock.Set(at.Add(time.Duration(i+1) * time.Hour))
		env.round()
		answer := env.query(t, "from=2027-01-12&to=2027-01-12") // date-safe: the request's local day
		if answer.Totals.Requests != 1 || answer.Totals.Estimate.PricedRequests != 0 || answer.Totals.Estimate.CostUSD != 0 ||
			len(answer.Models) != 1 || answer.Models[0].Price != nil || answer.Models[0].UnpricedReasons[0] != unpricedPricesNotHeld {
			t.Fatalf("schedule %d: %+v %+v", i+1, answer.Totals.Estimate, answer.Models)
		}
	}
	day := storedDay(t, env.store, "2027-01-12") // date-safe: the same day
	for k, r := range day.rows {
		if k.pp != periodUnknown || r.pm != "" || len(day.prices) != 0 {
			t.Fatalf("the stored row: %+v %+v, prices %+v", k, r, day.prices)
		}
	}
	// A request answered once the schedule is held is priced as usual: $3.00 after the change.
	env.record(uncached(neon, at.Add(3*time.Hour)))
	env.round()
	if answer := env.query(t, "from=2027-01-12&to=2027-01-12"); answer.Totals.Estimate.PricedRequests != 1 || !near(answer.Totals.Estimate.CostUSD, 3) { // date-safe: the same day
		t.Fatalf("a request answered with the schedule held: %+v", answer.Totals.Estimate)
	}
}

// An entry id may hold an "@" (google-vertex/claude-fable-5-2@default): the period is a field of its own, never part of
// the id, so the id is byte-identical in the answer before and after a save and in the stored row and price, on a day
// with no change and on one with a change.
func TestSavingsAnEntryIDWithAnAtSignStaysAsItIs(t *testing.T) {
	const fable = "google-vertex/claude-fable-5-2@default"
	// date-safe: fixed schedule boundary compared only with fixed test clocks.
	feb1 := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	sched := newTestPeriodSchedule(map[string][]scheduledStep{
		fable: {
			{price: pp(2, 10, nil)},
			{from: feb1, price: pp(3, 15, nil)},
		},
	})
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
			env := periodEnv(t, c.at[len(c.at)-1].Add(time.Hour), sched)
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
// is priced then ($0.75). The Mac sleeps; at wake the gateway holds a refreshed schedule that has dropped the elapsed
// change and states the list price alone ($1.50), and only then is the day saved and read. The row keeps $0.75: its
// price was decided when its answer was recorded, and is never derived again from a later schedule.
func TestSavingsARefreshBeforeTheSaveChangesNoPrice(t *testing.T) {
	sched := newTestPeriodSchedule(defaultPeriodEntries())
	// date-safe: an instant before the entry's list_from; the clock is set to it and later.
	at := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	env := periodEnv(t, at, sched)
	env.record(uncached(flashRef, at))
	sched.set(map[string][]scheduledStep{
		flashRef: {{price: pp(1.5, 7.5, nil)}},
	})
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
// then a schedule whose change, already past, states $2.00. The row keeps $0.50.
func TestSavingsAChangePublishedAfterTheAnswerChangesNoPrice(t *testing.T) {
	sched := newTestPeriodSchedule(defaultPeriodEntries())
	// date-safe: instants the clock is set to; the change's instant is compared only with them.
	at := time.Date(2027, 1, 20, 10, 0, 0, 0, time.UTC)
	changeAt := time.Date(2027, 1, 20, 10, 30, 0, 0, time.UTC)
	env := periodEnv(t, at, sched)
	env.record(uncached(smallRef, at))
	sched.set(map[string][]scheduledStep{
		smallRef: {
			{price: pp(0.5, 2.5, nil)},
			{from: changeAt, price: pp(2, 10, nil)},
		},
	})
	env.clock.Set(at.Add(time.Hour))
	env.round()
	if got := env.costOf(t, "from=2027-01-20&to=2027-01-20"); !near(got, 0.5) { // date-safe: the request's day
		t.Fatalf("$%v, want $0.50", got)
	}
}
