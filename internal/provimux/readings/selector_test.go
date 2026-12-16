package readings

import (
	"reflect"
	"testing"
)

func TestSelectorScopedUnknowns(t *testing.T) {
	standard := "standard"
	table := RateTable{
		{When: When{Equalities: Equalities{ServiceTier: &standard, Batch: new(true)}, ContextTokensGT: new(int64(200_000))},
			Value: &Card{Input: new(2.0), CacheRead: new(0.0)}},
		{When: When{Equalities: Equalities{ServiceTier: &standard, Batch: new(true)}},
			Value: &Card{Input: new(1.0), CacheRead: new(0.0)}},
		{When: When{Equalities: Equalities{ServiceTier: &standard}},
			Value: &Card{Input: new(4.0), CacheRead: new(0.0)}},
	}
	input := func(c *Card) *float64 { return c.Input }
	read := func(c *Card) *float64 { return c.CacheRead }
	facts := Facts{Equalities: Equalities{ServiceTier: &standard}}
	if got := SelectProjected(table, facts, input); got != nil {
		t.Errorf("unknown size and batch selected input %v", *got)
	}
	if got := SelectProjected(table, facts, read); got == nil || *got != 0 {
		t.Errorf("cache read zero was not established: %v", got)
	}
	facts.Batch = new(false)
	if got := SelectProjected(table, facts, input); got == nil || *got != 4 {
		t.Errorf("false batch did not exclude the size exception: %v", got)
	}
	facts.Batch, facts.InputTokens = new(true), new(int64(200_000))
	if got := SelectProjected(table, facts, input); got == nil || *got != 1 {
		t.Errorf("threshold equality selected the upper bracket: %v", got)
	}
	facts.ServiceTier = new("unadvertised")
	if got := SelectProjected(table, facts, input); got != nil {
		t.Errorf("unadvertised tier selected price %v", *got)
	}
}

func TestSelectorSharedInstant(t *testing.T) {
	date := "2026-12-05" // date-safe: fixed Saturday for calendar predicates
	next := "2026-12-06" // date-safe: next UTC day from fixed Saturday
	table := Table[*string]{
		{When: When{
			DateRange: &DateRange{From: &date, Until: &next},
			UTCWindow: &Window{Days: []int{1}, Start: 0, End: 1440},
		}, Value: new("unreachable")},
		{Value: new("default")},
	}
	if got := Select(table, Facts{}); got == nil || *got != "default" {
		t.Fatalf("missing time treated a Monday inside the Saturday interval: %v", got)
	}
	table[0].When.UTCWindow = &Window{Days: []int{6}, Start: 1, End: 2}
	if got := Select(table, Facts{}); got != nil {
		t.Errorf("missing time ignored an attainable exception: %v", *got)
	}
	at := Instant("2026-12-05T00:02:00Z") // date-safe: exact end of the fixed window
	if got := Select(table, Facts{At: &at}); got == nil || *got != "default" {
		t.Errorf("inclusive window end selected an exception: %v", got)
	}
}

func TestPriceFineGrainedSnapshotCoverage(t *testing.T) {
	generation := Instant("2026-12-05T00:00:00.123456789012Z") // date-safe: fixed snapshot for precision
	before := Instant("2026-12-05T00:00:00.123456789011Z")     // date-safe: one picosecond before the fixed snapshot
	equal := Instant("2026-12-05T00:00:00.1234567890120Z")     // date-safe: equivalent spelling of the fixed snapshot
	table := Table[*float64]{{Value: new(0.0)}}
	if got := SelectPrice(table, Facts{At: &before}, generation); got != nil {
		t.Errorf("priced a request predating the snapshot: %v", *got)
	}
	if got := SelectPrice(table, Facts{At: &equal}, generation); got == nil || *got != 0 {
		t.Errorf("failed to price the request at the snapshot instant: %v", got)
	}
}

func TestClaudeWriteUnknownVersusZero(t *testing.T) {
	r := testReading(testModel, 1)
	r.Provider = testProvider // the catalog sets it on the readings it holds
	ref := Ref(testProvider + "/" + testModel)
	answer := AttemptKey{"request", "attempt", "account", &ref}
	receipt := AnsweredAttempt{
		AttemptKey: answer, GatewayProtocol: 3,
		WriteTokens: &WriteTokens{Five: new(int64(0)), Hour: new(int64(0))},
	}
	withZero := SettleClaudeWrite(&r, Facts{}, testSnapshot(1).GeneratedAt, answer, receipt, nil)
	if withZero.WriteUSD == nil || *withZero.WriteUSD != 0 {
		t.Fatalf("reported zero counts did not produce zero cost: %v", withZero.WriteUSD)
	}
	mismatch := SettleClaudeWrite(&r, Facts{}, testSnapshot(1).GeneratedAt, answer, receipt, new(int64(5)))
	if mismatch.WriteUSD != nil || !reflect.DeepEqual(mismatch.WriteTokens, receipt.WriteTokens) {
		t.Fatal("inconsistent split lost observed counts or selected a cost")
	}
	receipt.WriteTokens.Hour = nil
	partial := SettleClaudeWrite(&r, Facts{}, testSnapshot(1).GeneratedAt, answer, receipt, nil)
	if partial.WriteUSD != nil {
		t.Fatal("partial counts selected a cost")
	}
}
