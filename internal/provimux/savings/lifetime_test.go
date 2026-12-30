package savings

import (
	"fmt"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// A cache write is priced at the lifetime the usage reports (the review's case): one million 12-hour write tokens
// at 30 minutes = 2.50 and 12 hours = 5.00 cost $5.00, and the same at 30 minutes $2.50.
func TestACacheWriteIsPricedAtItsReportedLifetime(t *testing.T) {
	// date-safe: fixed instant passed to sampleOf; nothing compares it with today.
	at := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	p := price{Src: sourceProvidersDev, In: 2.5, Out: 15, Cw30m: fptr(2.5), Cw12h: fptr(5)}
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
// price for its tokens (here, no cache-read rate for its cache reads); no providers.dev schedule was held when it
// was answered. Each reason is the one of when the row's first answer was recorded: a later list changes none.
func TestUnpricedReasons(t *testing.T) {
	env := newTestEnv(t, nil)
	env.prices.set(map[string]publishedPrice{"anthropic/claude-haiku-5-5": pp(1, 5, nil)}, testNow)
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
	if again := reasons(env.query(t, "period=today")); fmt.Sprint(again) != fmt.Sprint(got) {
		t.Fatalf("a later list changed the reasons: %v, then %v", got, again)
	}
	env.record(claudeRecord("claude-haiku-5-5", "", 10, 0, 0, 1)) // answered while nothing is held
	if got = reasons(env.query(t, "period=today")); fmt.Sprint(got["claude-haiku-5-5"]) != fmt.Sprint([]string{unpricedNoPrice, unpricedPricesNotHeld}) {
		t.Fatalf("reasons with one answered while nothing was held %v", got)
	}
}

// A write the usage reports at 5 minutes is priced only at the entry's 5-minute rate: an entry publishing only a
// 1-hour write rate leaves 5-minute write tokens unpriced, never valued at the hour's rate. Writes of no reported
// lifetime still take the default rate, and 1-hour writes the hour's.
func TestAFiveMinuteWriteNeedsItsOwnRate(t *testing.T) {
	// date-safe: fixed instant passed to sampleOf; nothing compares it with today.
	at := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	p := price{Src: sourceProvidersDev, In: 10, Out: 30, Cw: fptr(16), Cw1h: fptr(16)}
	write := func(usage string) counters {
		t.Helper()
		return sampleOf(t.Context(), coreusage.Record{Provider: "claude", Detail: helps.ParseClaudeUsage([]byte(usage))}, time.UTC, at).n
	}
	fiveMinutes := write(`{"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_5m_input_tokens":1000000}}}`)
	if fiveMinutes.Cw5 != 1_000_000 {
		t.Fatalf("fixture: the usage reports 5-minute writes: %+v", fiveMinutes)
	}
	if cost, _, priced := amounts(fiveMinutes, p); priced {
		t.Fatalf("1M 5-minute write tokens priced at %v with no 5-minute rate", cost)
	}
	if cost, _, priced := amounts(write(`{"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000}}}`), p); !priced || !near(cost, 16) {
		t.Fatalf("1M 1-hour write tokens: priced %v, cost %v, want 16", priced, cost)
	}
	if cost, _, priced := amounts(write(`{"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":1000000}}`), p); !priced || !near(cost, 16) {
		t.Fatalf("1M write tokens of no reported lifetime: priced %v, cost %v, want the default 16", priced, cost)
	}
	withFive := p
	five := 10.0
	withFive.Cw5m = &five
	if cost, _, priced := amounts(fiveMinutes, withFive); !priced || !near(cost, 10) {
		t.Fatalf("with a 5-minute rate of 10: priced %v, cost %v", priced, cost)
	}
}
