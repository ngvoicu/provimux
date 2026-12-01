package savings

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// A cache write is priced at the lifetime the usage reports (the review's case): one million 12-hour write tokens on
// openai/gpt-6.2-sol (testdata: its summary as providers.dev published it, 30 minutes at 2.50 and 12 hours at 5.00)
// cost $5.00, and the same at 30 minutes $2.50.
func TestACacheWriteIsPricedAtItsReportedLifetime(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "openai-gpt-6.2-sol.json"))
	if err != nil {
		t.Fatal(err)
	}
	const ref = "openai/gpt-6.2-sol"
	modellists.SetFiguresHeld(func() *modellists.FiguresDocument {
		return &modellists.FiguresDocument{Summaries: map[string]json.RawMessage{ref: raw}}
	})
	t.Cleanup(func() { modellists.SetFiguresHeld(nil) })
	// date-safe: a fixed instant the summary's price is read at; nothing compares it with today.
	at := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	book := priceBook{at: at, priceOf: modellists.PriceOf}
	_, p, ok := book.resolvePrice(ref)
	if !ok {
		t.Fatal("the entry has a price")
	}
	for _, tc := range []struct {
		lifetime string
		want     float64
	}{{"ttl_12h_tokens", 5}, {"ttl_30m_tokens", 2.5}} {
		usage := `{"response":{"usage":{"input_tokens":1000000,"output_tokens":0,"total_tokens":1000000,"input_tokens_details":` +
			`{"cache_write_tokens":1000000,"cache_write_tokens_details":{"` + tc.lifetime + `":1000000}}}}}`
		detail, okUsage := helps.ParseCodexUsage([]byte(usage))
		if !okUsage {
			t.Fatal("fixture: the usage parses")
		}
		sample := sampleOf(t.Context(), coreusage.Record{Provider: "codex", Detail: detail}, time.UTC, at)
		cost, _, priced := amounts(sample.n, p)
		if !priced || !near(cost, tc.want) {
			t.Fatalf("%s: priced %v, cost %v, want %v (counters %+v)", tc.lifetime, priced, cost, tc.want, sample.n)
		}
	}
	// An entry that publishes no 12-hour rate (and none for every lifetime) leaves 12-hour writes unpriced.
	noTwelve := p
	noTwelve.Cw12h = nil
	if _, _, priced := amounts(counters{Cw: 1_000_000, Cw12h: 1_000_000}, noTwelve); priced {
		t.Fatal("12-hour writes were priced at another lifetime's rate")
	}
}

// An unpriced model says why, per reason that applies: its answers named no entry; the entry it named publishes no
// price for its tokens (here, no cache-read rate for its cache reads); no providers.dev summary is held.
func TestUnpricedReasons(t *testing.T) {
	env := newTestEnv(t, nil)
	env.prices.set(map[string]modellists.PublishedPrice{"anthropic/claude-haiku-5-5": pp(1, 5, nil)}, testNow)
	env.record(claudeRecord("no-entry", "", 10, 0, 0, 1))
	env.record(claudeRecord("claude-haiku-5-5", "", 10, 100, 0, 1)) // cache reads, no cache-read rate
	env.record(claudeRecord("claude-haiku-5-5", "", 10, 0, 0, 1))   // priced
	reasons := func(a *Response) map[string][]string {
		out := map[string][]string{}
		for _, m := range a.Models {
			out[m.Model] = m.UnpricedReasons
		}
		return out
	}
	got := reasons(env.query(t, "period=today"))
	if len(got["no-entry"]) != 1 || got["no-entry"][0] != unpricedNoEntry || len(got["claude-haiku-5-5"]) != 1 || got["claude-haiku-5-5"][0] != unpricedNoPrice {
		t.Fatalf("reasons %v", got)
	}
	env.prices.set(nil, testNow) // nothing held
	if got = reasons(env.query(t, "period=today")); got["claude-haiku-5-5"][0] != unpricedPricesNotHeld {
		t.Fatalf("reasons without a dataset %v", got)
	}
}
