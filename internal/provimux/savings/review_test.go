package savings

// Regressions of the first critical review of Savings, one test per backend finding.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func modelRequests(a *Response) map[string]int64 {
	out := map[string]int64{}
	for _, m := range a.Models {
		out[m.Model] = m.Requests
	}
	return out
}

func storedModels(t *testing.T, s *testStore) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for k, r := range storedDay(t, s, today).rows {
		out[k.m] += r.n.Req
	}
	return out
}

// Finding 1: switching server.kv-store.path from A to a populated B keeps both histories.
func TestReviewStoreSwitchKeepsBothHistories(t *testing.T) {
	a, b := openTestStore(t, ""), openTestStore(t, "")
	other := newTestEnv(t, b) // B already holds two requests for model B, today
	other.record(claudeRecord("model-b", "client-key-on-store-b-0001", 1, 0, 0, 1))
	other.record(claudeRecord("model-b", "client-key-on-store-b-0001", 1, 0, 0, 1))
	other.round()

	env := newTestEnv(t, a)
	env.record(claudeRecord("model-a", "client-key-on-store-a-0001", 1, 0, 0, 1))
	env.round()
	env.record(claudeRecord("model-a", "client-key-on-store-a-0001", 1, 0, 0, 1))
	env.r.flush(context.Background()) // the config reload flushes to the old store first
	env.store = b                     // the path now points at B

	if got := modelRequests(env.query(t, "period=today")); got["model-b"] != 2 || got["model-a"] != 0 {
		t.Fatalf("right after the switch the answer is B's: %v", got)
	}
	env.record(claudeRecord("model-a", "client-key-on-store-a-0001", 1, 0, 0, 1))
	env.round()
	if got := storedModels(t, b); got["model-b"] != 2 || got["model-a"] != 1 {
		t.Fatalf("B on disk: %v, want its 2 model-b requests and the 1 recorded after the switch", got)
	}
	if got := storedModels(t, a); got["model-a"] != 2 || got["model-b"] != 0 {
		t.Fatalf("A on disk: %v, want the 2 model-a requests recorded before the switch", got)
	}
	if got := modelRequests(env.query(t, "period=today")); got["model-b"] != 2 || got["model-a"] != 1 {
		t.Fatalf("answer after the write: %v", got)
	}
}

// gatedStore pauses the first read of one day so a test can run a saver round in between.
type gatedStore struct {
	localStore
	day    string
	once   sync.Once
	atRead chan struct{}
	resume chan struct{}
}

func (s *gatedStore) KVMGet(ctx context.Context, keys ...string) ([][]byte, []bool, error) {
	if len(keys) == 1 && keys[0] == s.day {
		s.once.Do(func() {
			close(s.atRead)
			<-s.resume
		})
	}
	return s.localStore.KVMGet(ctx, keys...)
}

// Finding 5: a query whose read straddles the first save of a day counts each record once.
func TestReviewQueryOverlappingTheFirstSave(t *testing.T) {
	store := openTestStore(t, "")
	env := newTestEnv(t, store)
	gated := &gatedStore{localStore: store, day: dayKey(today), atRead: make(chan struct{}), resume: make(chan struct{})}
	env.r.opts.store = func() (localStore, error) { return gated, nil }
	env.record(claudeRecord("claude-opus-5-5", "client-key-overlap-000001", 100, 1000, 10, 30))
	got := make(chan *Response, 1)
	go func() {
		answer, err := env.r.query(context.Background(), mustParse(t, "period=today&group=key&group=day"))
		if err != nil {
			t.Error(err)
		}
		got <- answer
	}()
	<-gated.atRead // the query holds the lock and is about to read the day
	saved := make(chan struct{})
	go func() { env.round(); close(saved) }() // the saver waits for the query
	select {
	case <-saved:
		t.Fatal("a round ran during a query")
	case <-time.After(50 * time.Millisecond):
	}
	close(gated.resume)
	during := <-got
	<-saved
	if after := env.query(t, "period=today"); after.Totals.Requests != 1 || sumRows(storedDay(t, store, today)).Req != 1 {
		t.Fatalf("after the round: %d", after.Totals.Requests)
	}
	if during == nil || during.Totals.Requests != 1 || during.Totals.Tokens.Input.CacheRead != 1000 {
		t.Fatalf("overlapping query: %+v", during.Totals)
	}
}

// Finding 6, under the rule that a row's price is decided when its first answer is recorded: with the store off a
// row keeps that price, and a later list does not move it.
func TestReviewStoreOffPricesStay(t *testing.T) {
	env := newTestEnv(t, nil)
	cr := 0.1
	id := "anthropic/claude-opus-5-5"
	env.prices.set(map[string]modellists.PublishedPrice{id: pp(2, 10, &cr)}, testNow)
	env.record(claudeRecord("claude-opus-5-5", "client-key-off-0000001", 1000, 100000, 0, 200))
	env.round()
	before := env.query(t, "period=today")
	env.prices.set(map[string]modellists.PublishedPrice{id: pp(4, 10, &cr)}, testNow.Add(time.Hour))
	env.round()
	after := env.query(t, "period=today")
	for name, a := range map[string]*Response{"before": before, "after": after} {
		if a.Totals.Estimate.FloatingRequests != 0 || a.Models[0].Price == nil || a.Models[0].Price.Basis != "recorded" ||
			a.Models[0].Price.InputPerMTok != 2 {
			t.Fatalf("%s: floating %d, price %+v", name, a.Totals.Estimate.FloatingRequests, a.Models[0].Price)
		}
	}
	if before.Totals.Estimate.SavedByCachingUSD != after.Totals.Estimate.SavedByCachingUSD {
		t.Fatal("the amount moved with a later list")
	}
}

// Finding 7, under the rule that a row's price is decided when its first answer is recorded: a price that arrives
// after the answer values nothing of it, before a restart or after.
func TestReviewFirstListAfterIdlePricesNothingEarlier(t *testing.T) {
	store := openTestStore(t, "")
	env := newTestEnv(t, store)
	cr := 0.1
	env.record(claudeRecord("claude-opus-5-5", "client-key-idle-0000001", 1000, 100000, 0, 200))
	env.round() // no summary held yet: unpriced
	list := map[string]modellists.PublishedPrice{"anthropic/claude-opus-5-5": pp(2, 10, &cr)}
	env.prices.set(list, testNow)
	before := env.query(t, "period=today")
	restarted := newTestEnv(t, store)
	restarted.prices.set(list, testNow)
	after := restarted.query(t, "period=today")
	if before.Totals.Estimate.PricedRequests != 0 || after.Totals.Estimate.PricedRequests != 0 ||
		before.Totals.Estimate.UnpricedRequests != 1 || after.Totals.Estimate.UnpricedRequests != 1 {
		t.Fatalf("before %+v, after restart %+v", before.Totals.Estimate, after.Totals.Estimate)
	}
}

// Finding 8: at exactly 2000 distinct combinations nothing is folded; a repeat takes no slot.
func TestReviewRowLimitCountsDistinctCombinations(t *testing.T) {
	store := openTestStore(t, "")
	env := newTestEnv(t, store)
	env.prices.set(map[string]modellists.PublishedPrice{"anthropic/claude-opus-5-5": pp(2, 10, nil)}, testNow)
	for i := 0; i < 1999; i++ {
		env.record(claudeRecord("claude-opus-5-5", fmt.Sprintf("key-%04d", i), 10, 0, 0, 2))
	}
	env.round()
	env.record(claudeRecord("claude-opus-5-5", "key-0000", 10, 0, 0, 2)) // a repeat
	env.record(claudeRecord("claude-opus-5-5", "new-key", 10, 0, 0, 2))  // the 2000th combination
	env.round()
	answer := env.query(t, "period=today")
	if d := storedDay(t, store, today); d.regular != 2000 || d.folded {
		t.Fatalf("regular rows %d, folded %v", d.regular, d.folded)
	}
	if answer.Recording.FoldedDays != 0 || answer.Totals.Estimate.UnpricedRequests != 0 || answer.Totals.Requests != 2001 {
		t.Fatalf("folded days %d, unpriced %d, requests %d", answer.Recording.FoldedDays, answer.Totals.Estimate.UnpricedRequests, answer.Totals.Requests)
	}
	// The 2001st combination is folded, as before.
	env.record(claudeRecord("claude-opus-5-5", "one-too-many", 10, 0, 0, 2))
	env.round()
	if d := storedDay(t, store, today); d.regular != 2000 || !d.folded {
		t.Fatalf("over the limit: regular %d, folded %v", d.regular, d.folded)
	}
}

// Finding 2, as prices come from providers.dev: a row is priced by its own entry only. A dated snapshot whose entry
// providers.dev does not hold is unpriced; nothing falls back to a product without the date.
func TestReviewDatedModelIDs(t *testing.T) {
	env := newTestEnv(t, nil)
	// date-safe: a model id that holds a date; nothing compares it with a clock.
	env.prices.set(map[string]modellists.PublishedPrice{"anthropic/gpt-4o-2024-05-13": pp(5, 15, nil), "anthropic/claude-opus-4.5": pp(5, 25, nil)}, testNow)
	// date-safe: a model id that holds a date; nothing compares it with a clock.
	env.record(claudeRecord("gpt-4o-2024-05-13", "", 100_000, 0, 0, 20_000))
	// date-safe: a model id that holds a date; nothing compares it with a clock.
	env.record(claudeRecord("claude-opus-4-5-20251101", "", 100_000, 0, 0, 20_000))
	a := env.query(t, "period=today")
	if roundMoney(a.Totals.Estimate.CostUSD) != 0.8 || a.Totals.Estimate.PricedRequests != 1 || a.Totals.Estimate.UnpricedRequests != 1 {
		t.Fatalf("cost %v, priced %d, unpriced %d", a.Totals.Estimate.CostUSD, a.Totals.Estimate.PricedRequests, a.Totals.Estimate.UnpricedRequests)
	}
}

// A provider selected at dispatch can differ from the executor's protocol.
func TestReviewProviderIsTheAccounts(t *testing.T) {
	opts := defaultOptions()
	opts.store = func() (localStore, error) { return nil, nil }
	opts.now = func() time.Time { return testNow }
	opts.location = bucharest
	r := newRecorder(opts)
	record := coreusage.Record{
		RequestID: uuid.NewString(), Provider: "claude", Model: "kimi-k2.6", AuthType: "oauth",
		Detail: coreusage.Detail{InputTokens: 100, CacheReadTokens: 900, OutputTokens: 10},
	}
	record.Detail = coreusage.EnsureTokenBreakdownForProvider(record.Detail, record.Provider, record.ExecutorType)
	r.recordUsage(executor.ProvimuxSettledUsage{
		RequestID: uuid.NewString(), AttemptID: record.RequestID, Day: today, TZ: bucharest.String(),
		At: testNow, Provider: "kimi", Model: record.Model, Kind: "oauth", Primary: true, Confirmed: true, Record: record,
	})
	r.HandleUsage(t.Context(), coreusage.Record{
		Provider: "claude", Model: "claude-opus-5-5", AuthType: "oauth",
		Detail: coreusage.Detail{InputTokens: 1, OutputTokens: 1},
	})
	answer, err := r.query(t.Context(), Request{Period: "today", Groups: [][]string{{"provider", "model"}}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]InputTokens{}
	for _, row := range answer.Breakdowns[0].Rows {
		got[*row.Provider+"/"+*row.Model] = row.Tokens.Input
	}
	if c, ok := got["kimi/kimi-k2.6"]; !ok || c.Uncached != 100 || c.CacheRead != 900 {
		t.Fatalf("buckets %v: want kimi/kimi-k2.6 with 100 uncached and 900 cached", got)
	}
	if _, ok := got["claude/claude-opus-5-5"]; !ok {
		t.Fatalf("unbound usage retains the executor provider: %v", got)
	}
}

func TestReviewPricesSayConditionalRates(t *testing.T) {
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return testNow }, location: bucharest})
	if got := receiptQuery(t, r, "today").Prices.Rates; got != "conditional" {
		t.Fatalf("prices.rates = %s, want conditional", got)
	}
	for _, name := range []string{"examples/savings-month.json", "examples/savings-empty.json"} {
		if !strings.Contains(string(readDesign(t, name)), `"rates": "conditional"`) {
			t.Errorf("%s does not carry conditional prices.rates", name)
		}
	}
}
