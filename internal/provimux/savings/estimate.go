package savings

import "math"

// counters are the sums kept per row of a day (schemas/day.schema.json, $defs/counters). A counter
// that is 0 is left out of the stored value.
type counters struct {
	Req   int64 `json:"req,omitempty"`
	Fail  int64 `json:"fail,omitempty"`
	In    int64 `json:"in,omitempty"`
	Cr    int64 `json:"cr,omitempty"`
	Cw    int64 `json:"cw,omitempty"`
	Cw5   int64 `json:"cw5,omitempty"`
	Cw1h  int64 `json:"cw1h,omitempty"`
	Cw30m int64 `json:"cw30m,omitempty"` // cache writes the usage reports as 30 minutes (OpenAI)
	Cw12h int64 `json:"cw12h,omitempty"` // cache writes the usage reports as 12 hours (OpenAI)
	Out   int64 `json:"out,omitempty"`
	Rsn   int64 `json:"rsn,omitempty"`
	Unc   int64 `json:"unc,omitempty"`
	Cost  int64 `json:"cost,omitempty"`
	Ucost int64 `json:"ucost,omitempty"`
	Costn int64 `json:"costn,omitempty"`
}

func (c *counters) add(o counters) {
	c.Req += o.Req
	c.Fail += o.Fail
	c.In += o.In
	c.Cr += o.Cr
	c.Cw += o.Cw
	c.Cw5 += o.Cw5
	c.Cw1h += o.Cw1h
	c.Cw30m += o.Cw30m
	c.Cw12h += o.Cw12h
	c.Out += o.Out
	c.Rsn += o.Rsn
	c.Unc += o.Unc
	c.Cost += o.Cost
	c.Ucost += o.Ucost
	c.Costn += o.Costn
}

// tokens is every token of the counters: the three input buckets, output and unclassified.
func (c counters) tokens() int64 { return c.In + c.Cr + c.Cw + c.Out + c.Unc }

// amounts is 02-prices.md section 6: the cost and the cost without the cache, in dollars. The saving is
// withoutCache - cost: net of the cache-write premium, and negative when writes cost more than reads saved. Each
// bucket is counted at the entry's own rate for it: cache reads at its cache-read price; cache writes at the price of
// the lifetime the usage reports (5 minutes, 1 hour, 12 hours, 30 minutes), and only writes of no reported lifetime
// at its default write price. No rate stands in for another: where a bucket holds tokens and the entry publishes no
// rate for it, ok is false and the row is unpriced. unc is in no amount.
func amounts(c counters, p price) (cost, withoutCache float64, ok bool) {
	u, r, w, o := float64(c.In), float64(c.Cr), float64(c.Cw), float64(c.Out)
	w5, w1, w12, w30 := float64(c.Cw5), float64(c.Cw1h), float64(c.Cw12h), float64(c.Cw30m)
	rate := func(tokens float64, published *float64) (float64, bool) {
		if tokens == 0 {
			return 0, true
		}
		if published == nil {
			return 0, false
		}
		return tokens * *published, true
	}
	parts := []struct {
		tokens float64
		rate   *float64
	}{{r, p.Cr}, {w - w5 - w1 - w12 - w30, p.Cw}, {w5, p.Cw5m}, {w1, p.Cw1h}, {w12, p.Cw12h}, {w30, p.Cw30m}}
	var cached float64
	for _, part := range parts {
		amount, okPart := rate(part.tokens, part.rate)
		if !okPart {
			return 0, 0, false
		}
		cached += amount
	}
	cost = (u*p.In + cached + o*p.Out) / 1_000_000
	withoutCache = ((u+r+w)*p.In + o*p.Out) / 1_000_000
	return cost, withoutCache, true
}

// roundMoney rounds dollars to 6 decimals, at the end only.
func roundMoney(v float64) float64 { return roundTo(v, 1e6) }

func roundTo(v, scale float64) float64 {
	r := math.Round(v*scale) / scale
	if r == 0 {
		return 0 // never -0
	}
	return r
}
