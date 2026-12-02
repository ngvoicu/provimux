package savings

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
)

var opusPrice = price{Src: sourceProvidersDev, In: 4, Out: 20, Cr: fptr(0.2), Cw: fptr(5), Cw1h: fptr(8)}

// The worked example of 02-prices.md section 6.
func TestTheWorkedExample(t *testing.T) {
	c := counters{In: 710_000, Cr: 138_400_000, Cw: 6_100_000, Cw1h: 6_100_000, Out: 3_300_000}
	cost, without, ok := amounts(c, opusPrice)
	if !ok || roundMoney(cost) != 145.32 || roundMoney(without) != 646.84 || roundMoney(without-cost) != 501.52 {
		t.Fatalf("cost %v without %v saved %v", cost, without, without-cost)
	}
	if rate := roundTo(float64(c.Cr)/float64(c.In+c.Cr+c.Cw), 1e4); rate != 0.9531 {
		t.Fatalf("hit rate %v", rate)
	}
}

// No rate stands in for another: tokens in a bucket the entry publishes no rate for leave the row unpriced; an empty
// bucket needs no rate.
func TestMissingPrices(t *testing.T) {
	noRead := price{Src: sourceProvidersDev, In: 2, Out: 10, Cw: fptr(2.5), Cw1h: fptr(4)}
	if _, _, ok := amounts(counters{Cr: 1_000_000}, noRead); ok {
		t.Fatal("cache reads without a cache-read price were valued")
	}
	if cost, _, ok := amounts(counters{In: 1_000_000}, noRead); !ok || cost != 2 {
		t.Fatalf("no cache read, no cache-read price needed: %v %v", cost, ok)
	}
	noWrite := price{Src: sourceProvidersDev, In: 2, Out: 10, Cr: fptr(0.2)}
	if _, _, ok := amounts(counters{Cw: 1_000_000}, noWrite); ok {
		t.Fatal("cache writes without a cache-write price were valued")
	}
	no1h := price{Src: sourceProvidersDev, In: 2, Out: 10, Cr: fptr(0.2), Cw: fptr(2.5)}
	if _, _, ok := amounts(counters{Cw: 1_000_000, Cw1h: 500_000}, no1h); ok {
		t.Fatal("1-hour writes without a 1-hour price were valued at another lifetime's")
	}
	if cost, _, ok := amounts(counters{Cw: 1_000_000}, no1h); !ok || !near(cost, 2.5) {
		t.Fatalf("writes of no stated hour take the write price: %v %v", cost, ok)
	}
}

func TestANegativeSaving(t *testing.T) {
	cost, without, _ := amounts(counters{Cw: 1_000_000, Out: 1000}, opusPrice)
	if saved := without - cost; saved >= 0 || !near(saved, -1) {
		t.Fatalf("writes without reads must save a negative amount, got %v", saved)
	}
}

func TestTheSplitIsOnlyAPart(t *testing.T) {
	base := counters{In: 10, Cr: 1000, Cw: 5000, Out: 7}
	withCw5 := base
	withCw5.Cw5 = 3000
	a, aw, _ := amounts(base, opusPrice)
	// 5-minute writes are priced at the 5-minute rate alone: the same as the write price here (Anthropic's), so the
	// amount is unchanged; with no 5-minute rate they are unpriced.
	withFive := opusPrice
	withFive.Cw5m = fptr(5)
	b, bw, okFive := amounts(withCw5, withFive)
	if !okFive || a != b || aw != bw {
		t.Fatal("cw5 at a 5-minute rate equal to the write price must change no amount")
	}
	if _, _, priced := amounts(withCw5, opusPrice); priced {
		t.Fatal("5-minute writes were priced with no 5-minute rate")
	}
	with1h := base
	with1h.Cw1h = 2000
	c, cw, _ := amounts(with1h, opusPrice)
	if cw != aw || !near(c-a, 2000*(8-5)/1e6) {
		t.Fatalf("cw1h moves only the 1 hour part: %v %v", c, a)
	}
}

func TestRoundingAtTheEnd(t *testing.T) {
	var sum float64
	for i := 0; i < 1000; i++ {
		cost, _, _ := amounts(counters{In: 1}, price{Src: sourceProvidersDev, In: 0.4}) // 0.0000004 dollars
		sum += cost
	}
	if roundMoney(sum) != 0.0004 {
		t.Fatalf("sum %v rounded %v", sum, roundMoney(sum))
	}
}

// A row is priced by its entry and by nothing else: no entry, no price; a price recorded before prices came from
// providers.dev is not used.
func TestPricesByTheEntry(t *testing.T) {
	book := &priceBook{priceOf: (&testPrices{list: map[string]modellists.PublishedPrice{
		"anthropic/claude-opus-5-5": pp(4, 20, fptr(0.4)),
		"devin/swe-2":               {Input: fptr(1.5)}, // no output price
	}}).get}
	if ref, p, ok := book.resolvePrice("anthropic/claude-opus-5-5", ""); !ok || ref.ID != "anthropic/claude-opus-5-5" ||
		ref.Source != sourceProvidersDev || ref.Match != matchEntry || p.In != 4 || p.Cr == nil || *p.Cr != 0.4 || p.Cw != nil {
		t.Fatalf("the entry's price: %+v %+v %v", ref, p, ok)
	}
	for _, entry := range []string{"", "anthropic/claude-opus-5.5", "devin/swe-2"} {
		if _, _, ok := book.resolvePrice(entry, ""); ok {
			t.Fatalf("%q was priced", entry)
		}
	}
	for _, src := range []string{sourceOpenRouter, sourceProvimux} {
		if (price{Src: src, In: 1, Out: 1}).usable() {
			t.Fatalf("a recorded %s price is still used", src)
		}
	}
}
