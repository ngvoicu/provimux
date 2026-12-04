package savings

import (
	"strings"
	"time"
)

// publishedPrice is an entry's base rates in US dollars per million tokens for legacy v1 day pricing.
type publishedPrice struct {
	Input, Output                                                          *float64
	CacheRead, CacheWrite, CacheWrite1h, CacheWrite30m, CacheWrite12h, CacheWrite5m *float64
}

// Prices come from providers.dev, by the entry a row's answers named (02-prices.md section 4): the price that entry
// publishes in effect (rows 6 and 7 of providers.dev's reading rules), read from the summaries Provimux holds. A row
// with no entry, or whose entry publishes no input or output price, is unpriced. Nothing is matched by a model's name.

// Price sources, as the stored day's prices[].src and the answer's price.source say them.
const (
	sourceProvidersDev = "providers.dev"
	// sourceOpenRouter and sourceProvimux are what days written before prices came from providers.dev hold. Such a
	// recorded price is no longer used: its row is unpriced.
	sourceOpenRouter = "openrouter"
	sourceProvimux   = "provimux"
)

// matchEntry is the one kind of match, as rows' pmm and the answer's price.match say it: the row's own entry.
const matchEntry = "entry"

// providersDevURL is where the prices come from (prices.providers_dev.url).
const providersDevURL = "https://providers.dev"

// price is one entry's price in US dollars per million tokens, as a day stores it (schemas/day.schema.json,
// $defs/price). Cr, Cw and Cw1h are nil when the entry publishes none.
type price struct {
	Src  string   `json:"src"`
	In   float64  `json:"in"`
	Out  float64  `json:"out"`
	Cr   *float64 `json:"cr,omitempty"`
	Cw   *float64 `json:"cw,omitempty"`
	Cw1h *float64 `json:"cw1h,omitempty"`
	// Cw30m and Cw12h are the write prices of 30 minutes and 12 hours (OpenAI's lifetimes).
	Cw30m *float64 `json:"cw30m,omitempty"`
	Cw12h *float64 `json:"cw12h,omitempty"`
	// Cw5m is the write price of 5 minutes (keyed by 300 seconds, or by no lifetime).
	Cw5m *float64 `json:"cw5m,omitempty"`
}

// usable is false for a negative price, which is never used, and for a price of a source no longer read.
func (p price) usable() bool {
	if p.Src != sourceProvidersDev || p.In < 0 || p.Out < 0 {
		return false
	}
	for _, v := range []*float64{p.Cr, p.Cw, p.Cw1h, p.Cw30m, p.Cw12h, p.Cw5m} {
		if v != nil && *v < 0 {
			return false
		}
	}
	return true
}

// cleanOptional drops a negative cache price, which then counts as not published.
func cleanOptional(v *float64) *float64 {
	if v == nil || *v < 0 {
		return nil
	}
	out := *v
	return &out
}

// A request's price is decided once, when its row's first answer is recorded (HandleUsage), from the summary held then
// and at the instant it was answered, in UTC (02-prices.md section 5), and kept with the day: it is never derived again
// from a later summary, at a save or at a read. A row whose first answer got no price stays unpriced. A row's price
// period, a field beside its entry and never part of it, is what tells two rows of one entry and day apart:
//   - "": the entry's schedule was held when it was answered and no change of its price came before that instant
//     (an entry whose price states no change is always here);
//   - the instant of the latest change at or before it (an introductory price's list_from, next_change.at), in RFC 3339
//     UTC;
//   - periodUnknown: no schedule was held for the entry when it was answered. Such a row is never priced: it is
//     unpriced, prices_not_held, for good. Only requests answered before the gateway first holds providers.dev's
//     summaries after a start are so.
const periodUnknown = "unknown"

// periodOf is the price period of an answer at the instant at, by the entry's schedule as held then.
func periodOf(changes []time.Time, held bool, at time.Time) string {
	if !held {
		return periodUnknown
	}
	period := ""
	for _, change := range changes {
		if at.Before(change) {
			break
		}
		period = change.UTC().Format(time.RFC3339Nano)
	}
	return period
}

// priceID is what a day keeps one price for: an entry and a price period, two fields, never one string.
type priceID struct{ e, pp string }

// priceAt is the price of entry in effect at the instant at, by priceOf (the summary held now), or nil: no entry, no
// summary held for it, a billing of not_applicable, or no input or output price.
func priceAt(priceOf func(ref string, at time.Time) (publishedPrice, bool), entry string, at time.Time) *price {
	entry = strings.TrimSpace(entry)
	if priceOf == nil || entry == "" {
		return nil
	}
	published, found := priceOf(entry, at)
	if !found || published.Input == nil || published.Output == nil {
		return nil
	}
	p := price{Src: sourceProvidersDev, In: *published.Input, Out: *published.Output,
		Cr: cleanOptional(published.CacheRead), Cw: cleanOptional(published.CacheWrite), Cw1h: cleanOptional(published.CacheWrite1h),
		Cw30m: cleanOptional(published.CacheWrite30m), Cw12h: cleanOptional(published.CacheWrite12h), Cw5m: cleanOptional(published.CacheWrite5m)}
	if !p.usable() {
		return nil
	}
	return &p
}

// unpricedReason is why a row with entry (none: "") answered in period that got no price has none: its answers named no
// entry; no summary was held for its entry when it was answered (periodUnknown); else the entry had no price for it.
func unpricedReason(entry, period string) string {
	switch {
	case entry == "":
		return unpricedNoEntry
	case period == periodUnknown:
		return unpricedPricesNotHeld
	default:
		return unpricedNoPrice
	}
}

// otherValue is the model and key of rows folded at the row limit.
const otherValue = "~other"

// openRouterModelsURL is what the deprecated prices.openrouter.url still says; no price is read from it.
const openRouterModelsURL = "https://openrouter.ai/api/v1/models"
