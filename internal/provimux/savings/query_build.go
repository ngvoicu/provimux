package savings

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// accumulator sums counters and amounts over a set of rows.
type accumulator struct {
	receipts             int64
	valuations           Valuations
	reasons              map[string]int64
	n                    counters
	cost, without, saved float64
	priced, unpriced     int64
	unpricedTokens       int64
}

func (a *accumulator) add(n counters, valued bool, cost, without float64) {
	a.n.add(n)
	if !valued {
		a.unpriced += n.Req
		a.unpricedTokens += n.tokens()
		return
	}
	a.priced += n.Req
	a.cost += cost
	a.without += without
	a.saved += without - cost
}

func (a *accumulator) metrics() Metrics {
	n := a.n
	reasons := a.reasons
	if reasons == nil {
		reasons = map[string]int64{}
	}
	m := Metrics{
		Receipts: a.receipts, Valuations: a.valuations.rounded(), UnknownReasons: reasons,
		Requests: n.Req,
		Failures: n.Fail,
		Tokens: Tokens{
			Input: InputTokens{Uncached: n.In, CacheRead: n.Cr, CacheWrite: n.Cw, CacheWrite5m: n.Cw5, CacheWrite1h: n.Cw1h,
				CacheWrite30m: n.Cw30m, CacheWrite12h: n.Cw12h, Total: n.In + n.Cr + n.Cw},
			Output:       OutputTokens{Total: n.Out, Reasoning: n.Rsn},
			Unclassified: n.Unc,
		},
		Estimate: Estimate{
			CostUSD:             roundMoney(a.cost),
			CostWithoutCacheUSD: roundMoney(a.without),
			SavedByCachingUSD:   roundMoney(a.saved),
			PricedRequests:      a.priced,
			UnpricedRequests:    a.unpriced,
			UnpricedTokens:      a.unpricedTokens,
			FloatingRequests:    0, // no row is priced at the read any more: kept for clients that read it
		},
		ReportedCost: ReportedCost{
			ChargeNanodollars: n.Cost, BYOKUpstreamNanodollars: n.Ucost,
			USD:             roundMoney(float64(n.Cost+n.Ucost) / 1e9),
			BYOKUpstreamUSD: roundMoney(float64(n.Ucost) / 1e9),
			Requests:        n.Costn,
		},
	}
	if input := n.In + n.Cr + n.Cw; input > 0 {
		rate := roundTo(float64(n.Cr)/float64(input), 1e4)
		m.CacheHitRate = &rate
	}
	return m
}

// bucket is one row of a breakdown being built.
type bucket struct {
	values []string // the dimension values, in by order
	acc    accumulator
}

// modelAcc is one provider and model of the model list being built.
type modelAcc struct {
	id               string
	regime           *receiptRegime
	provider, model  string
	requests, tokens int64
	priceDay         string
	price            *Price
	unpriced         map[string]bool
}

func dimensionValue(dimension, day string, k rowKey) string {
	switch dimension {
	case "day":
		return day
	case "month":
		return day[:7]
	case "kind":
		return k.k
	case "provider":
		return k.p
	case "host":
		return k.h
	case "model":
		return k.m
	default: // key
		return k.c
	}
}

func (req Request) passes(k rowKey) bool {
	match := func(filter *string, value string) bool { return filter == nil || *filter == value }
	return match(req.Kind, k.k) && match(req.Provider, k.p) && match(req.Host, k.h) && match(req.Model, k.m) && match(req.Key, k.c)
}

// build sums the rows of the range into the totals, the breakdowns and the model list
// (03-endpoint.md section 3, steps 4 and 5).
func build(req Request, days []queryDay, separatePeriods ...bool) *Response {
	split := len(separatePeriods) != 0 && separatePeriods[0]
	answer := &Response{Breakdowns: []Breakdown{}, Models: []ModelPrice{}, ReportedCostHosts: []string{}}
	var totals accumulator
	groups := make([]map[string]*bucket, len(req.Groups))
	for i := range groups {
		groups[i] = map[string]*bucket{}
	}
	models := map[string]*modelAcc{}
	hosts := map[string]bool{}
	tails := map[string]string{} // key id -> tail of the latest day that has the id

	foldedDays := map[string]bool{}
	for _, qd := range days {
		matched := false
		for id, tail := range qd.rows.keys {
			tails[id] = tail // days come oldest first, so the latest day wins
		}
		for _, k := range qd.rows.sortedKeys() {
			if !req.passes(k) {
				continue
			}
			matched = true
			r := qd.rows.rows[k]
			p, valued := qd.rows.prices[priceID{e: r.pm, pp: k.pp}]
			valued = valued && r.pm != "" && p.usable()
			var cost, without float64
			if valued {
				cost, without, valued = amounts(r.n, p) // false: a bucket the entry publishes no rate for
			}
			valuedRow := r.settled
			if valuedRow == nil {
				valuedRow = &accumulator{}
				valuedRow.add(r.n, valued, cost, without)
			}
			totals.merge(valuedRow)
			for i, by := range req.Groups {
				values := make([]string, len(by))
				for j, dimension := range by {
					values[j] = dimensionValue(dimension, qd.day, k)
				}
				id := strings.Join(values, "\x00")
				b := groups[i][id]
				if b == nil {
					b = &bucket{values: values}
					groups[i][id] = b
				}
				b.acc.merge(valuedRow)
			}
			pair := k.p + "\x00" + k.m
			id := stableRowID(1, k.p, k.m)
			if r.settled != nil {
				id, pair = k.pp, k.pp
			} else if split {
				id = stableRowID(1, k.p, k.m, k.e, k.pp, r.pm, r.pmm, p)
				pair = id
			}
			ma := models[pair]
			if ma == nil {
				ma = &modelAcc{id: id, provider: k.p, model: k.m, regime: r.regime}
				models[pair] = ma
			}
			ma.requests += r.n.Req
			ma.tokens += r.n.tokens()
			if r.settled == nil && !valued && !k.folded() && r.n.Req > 0 {
				if ma.unpriced == nil {
					ma.unpriced = map[string]bool{}
				}
				ma.unpriced[unpricedReason(k.e, k.pp)] = true
			}
			if r.settled != nil && !k.folded() {
				if ma.unpriced == nil {
					ma.unpriced = map[string]bool{}
				}
				for reason := range r.settled.reasons {
					ma.unpriced[reason] = true
				}
			}
			if valued && !k.folded() {
				if qd.day >= ma.priceDay {
					ma.priceDay = qd.day
					ma.price = &Price{Source: p.Src, ID: r.pm, Period: k.pp, Match: r.pmm, Basis: basisRecorded, InputPerMTok: p.In, OutputPerMTok: p.Out,
						CacheReadPerMTok: p.Cr, CacheWritePerMTok: p.Cw, CacheWrite1hPerMTok: p.Cw1h,
						CacheWrite30mPerMTok: p.Cw30m, CacheWrite12hPerMTok: p.Cw12h}
				}
			}
			if r.n.Costn > 0 {
				hosts[k.h] = true
			}
		}
		if matched && qd.rows.folded {
			foldedDays[qd.day] = true
		}
	}

	answer.Recording.FoldedDays = len(foldedDays)
	answer.Totals = totals.metrics()
	for i, by := range req.Groups {
		answer.Breakdowns = append(answer.Breakdowns, breakdownOf(by, groups[i], tails))
	}
	answer.Models, answer.ModelsTruncated = modelList(models)
	answer.ReportedCostHosts = slices.Sorted(maps.Keys(hosts))
	if answer.ReportedCostHosts == nil {
		answer.ReportedCostHosts = []string{}
	}
	return answer
}

func breakdownOf(by []string, buckets map[string]*bucket, tails map[string]string) Breakdown {
	all := slices.Collect(maps.Values(buckets))
	byValues := func(a, b *bucket) int {
		for i := range a.values {
			if c := cmp.Compare(a.values[i], b.values[i]); c != 0 {
				return c
			}
		}
		return 0
	}
	mostRequests := func(a, b *bucket) int {
		return cmp.Or(cmp.Compare(b.acc.n.Req, a.acc.n.Req), byValues(a, b))
	}
	out := Breakdown{By: slices.Clone(by), Rows: []BreakdownRow{}}
	if len(all) > maxBreakdownRows {
		slices.SortFunc(all, mostRequests)
		all, out.Truncated = all[:maxBreakdownRows], true
	}
	timeIndex := slices.IndexFunc(by, func(d string) bool { return d == "day" || d == "month" })
	slices.SortFunc(all, func(a, b *bucket) int {
		if timeIndex >= 0 {
			if c := cmp.Compare(a.values[timeIndex], b.values[timeIndex]); c != 0 {
				return c
			}
		}
		return mostRequests(a, b)
	})
	for _, b := range all {
		row := BreakdownRow{Metrics: b.acc.metrics()}
		for i, dimension := range by {
			value := b.values[i]
			switch dimension {
			case "day":
				row.Day = &value
			case "month":
				row.Month = &value
			case "kind":
				row.Kind = &value
			case "provider":
				row.Provider = &value
			case "host":
				row.Host = &value
			case "model":
				row.Model = &value
			case "key":
				key := ClientKey{ID: value}
				if tail := tails[value]; tail != "" {
					key.Tail = &tail
				}
				row.Key = &key
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

func modelList(models map[string]*modelAcc) ([]ModelPrice, bool) {
	all := slices.Collect(maps.Values(models))
	slices.SortFunc(all, func(a, b *modelAcc) int {
		return cmp.Or(cmp.Compare(b.tokens, a.tokens), cmp.Compare(b.requests, a.requests), cmp.Compare(a.provider, b.provider), cmp.Compare(a.model, b.model), cmp.Compare(a.id, b.id))
	})
	truncated := len(all) > maxModels
	if truncated {
		all = all[:maxModels]
	}
	out := make([]ModelPrice, 0, len(all))
	for _, m := range all {
		entry := ModelPrice{RowID: m.id, Regime: m.regime, Provider: m.provider, Model: m.model, Requests: m.requests, Tokens: m.tokens,
			UnpricedReasons: slices.Sorted(maps.Keys(m.unpriced))}
		if entry.UnpricedReasons == nil {
			entry.UnpricedReasons = []string{}
		}
		if m.price != nil && m.model != otherValue {
			p := *m.price
			entry.Price = &p
		}
		out = append(out, entry)
	}
	return out, truncated
}
