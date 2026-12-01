package savings

import (
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
)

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

// priceRef says where a price came from: the price id (a row's pm: the entry), the source and the match.
type priceRef struct {
	ID     string
	Source string
	Match  string
}

// priceBook is the prices in use: the summaries Provimux holds from providers.dev, read at an instant.
type priceBook struct {
	priceOf func(ref string, at time.Time) (modellists.PublishedPrice, bool)
	at      time.Time
	held    bool // a providers.dev dataset is held to price by
}

// unpricedReason is why a row with entry (none: "") that got no price has none.
func (b *priceBook) unpricedReason(entry string) string {
	switch {
	case entry == "":
		return unpricedNoEntry
	case b == nil || !b.held:
		return unpricedPricesNotHeld
	default:
		return unpricedNoPrice
	}
}

// resolvePrice is the price of an entry, or none: no entry, no summary held for it, a billing of not_applicable, or no
// input or output price.
func (b *priceBook) resolvePrice(entry string) (ref priceRef, p price, ok bool) {
	entry = strings.TrimSpace(entry)
	if b == nil || b.priceOf == nil || entry == "" {
		return priceRef{}, price{}, false
	}
	published, found := b.priceOf(entry, b.at)
	if !found || published.Input == nil || published.Output == nil {
		return priceRef{}, price{}, false
	}
	p = price{Src: sourceProvidersDev, In: *published.Input, Out: *published.Output,
		Cr: cleanOptional(published.CacheRead), Cw: cleanOptional(published.CacheWrite), Cw1h: cleanOptional(published.CacheWrite1h),
		Cw30m: cleanOptional(published.CacheWrite30m), Cw12h: cleanOptional(published.CacheWrite12h), Cw5m: cleanOptional(published.CacheWrite5m)}
	if !p.usable() {
		return priceRef{}, price{}, false
	}
	return priceRef{ID: entry, Source: sourceProvidersDev, Match: matchEntry}, p, true
}

// otherValue is the model and key of rows folded at the row limit.
const otherValue = "~other"

// openRouterModelsURL is what the deprecated prices.openrouter.url still says; no price is read from it.
const openRouterModelsURL = "https://openrouter.ai/api/v1/models"
