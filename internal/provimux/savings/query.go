package savings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Limits of the endpoint (openapi.yaml).
const (
	maxRangeDays     = 3660
	maxGroups        = 8
	maxDimensions    = 4
	maxBreakdownRows = 2000
	maxModels        = 500
)

// ratesBase is prices.rates: estimates use each model's base list rate (02-prices.md section 7).
const ratesBase = "base"

var periods = []string{"today", "yesterday", "7d", "30d", "month", "last_month", "year", "all"}

var dimensions = []string{"day", "month", "kind", "provider", "host", "model", "key"}

// Request is a parsed query: a period or a from/to pair, the group values, the filters.
// A nil filter is absent; a pointer to "" is present and empty.
type Request struct {
	Period                           string
	From, To                         string
	Groups                           [][]string
	Kind, Provider, Host, Model, Key *string
	// IncludeRequested adds requested_models (include=requested_models).
	IncludeRequested bool
}

// ParseRequest reads the endpoint's query. Its error text is the 400 answer's message.
func ParseRequest(values url.Values) (Request, error) {
	var req Request
	_, hasPeriod := values["period"]
	_, hasFrom := values["from"]
	_, hasTo := values["to"]
	switch {
	case hasPeriod && (hasFrom || hasTo):
		return Request{}, errors.New("period: not allowed together with from and to")
	case hasFrom != hasTo:
		return Request{}, errors.New("from, to: both or neither")
	case hasFrom:
		from, errFrom := parseDay(values.Get("from"))
		if errFrom != nil {
			return Request{}, fmt.Errorf("from: %w", errFrom)
		}
		to, errTo := parseDay(values.Get("to"))
		if errTo != nil {
			return Request{}, fmt.Errorf("to: %w", errTo)
		}
		if to.Before(from) {
			return Request{}, errors.New("to: before from")
		}
		if days := daysBetween(from, to); days > maxRangeDays {
			return Request{}, fmt.Errorf("to: more than %d days after from", maxRangeDays)
		}
		req.From, req.To = values.Get("from"), values.Get("to")
	case hasPeriod:
		req.Period = values.Get("period")
		if !slices.Contains(periods, req.Period) {
			return Request{}, fmt.Errorf("period: unknown value %q", req.Period)
		}
	default:
		req.Period = "month"
	}

	groups := values["group"]
	if len(groups) > maxGroups {
		return Request{}, fmt.Errorf("group: more than %d values", maxGroups)
	}
	for _, value := range groups {
		by := strings.Split(value, ",")
		if len(by) > maxDimensions {
			return Request{}, fmt.Errorf("group: more than %d dimensions in %q", maxDimensions, value)
		}
		for i, dimension := range by {
			if !slices.Contains(dimensions, dimension) {
				return Request{}, fmt.Errorf("group: unknown dimension %q", dimension)
			}
			if slices.Contains(by[:i], dimension) {
				return Request{}, fmt.Errorf("group: dimension %q repeated in %q", dimension, value)
			}
		}
		if slices.Contains(by, "day") && slices.Contains(by, "month") {
			return Request{}, fmt.Errorf("group: day and month together in %q", value)
		}
		req.Groups = append(req.Groups, by)
	}

	filter := func(name string, lower bool) *string {
		if _, ok := values[name]; !ok {
			return nil
		}
		v := values.Get(name)
		if lower {
			v = strings.ToLower(v)
		}
		return &v
	}
	req.Kind = filter("kind", false)
	req.Provider = filter("provider", true)
	req.Host = filter("host", true)
	req.Model = filter("model", true)
	req.Key = filter("key", false)
	for _, value := range values["include"] {
		for _, part := range strings.Split(value, ",") {
			switch strings.TrimSpace(part) {
			case "requested_models":
				req.IncludeRequested = true
			case "":
			default:
				return Request{}, fmt.Errorf("include: unknown value %q", part)
			}
		}
	}
	return req, nil
}

// civil is a calendar date, computed at noon UTC so that day arithmetic never meets a 23 or 25 hour day.
func civil(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 12, 0, 0, 0, time.UTC)
}

func parseDay(value string) (time.Time, error) {
	if len(value) != 10 {
		return time.Time{}, fmt.Errorf("%q is not YYYY-MM-DD", value)
	}
	t, errParse := time.Parse(time.DateOnly, value)
	if errParse != nil {
		return time.Time{}, fmt.Errorf("%q is not a calendar day", value)
	}
	return civil(t.Year(), t.Month(), t.Day()), nil
}

func daysBetween(from, to time.Time) int { return int(to.Sub(from).Hours()/24 + 0.5) }

// Response is the endpoint's answer: the properties of SavingsResponse in openapi.yaml, with those
// names as JSON tags. Slices are never nil ("breakdowns": [], not null).
type Response struct {
	ObservedAt        string       `json:"observed_at"`
	Timezone          string       `json:"timezone"`
	UTCOffsetSeconds  int          `json:"utc_offset_seconds"`
	Today             string       `json:"today"`
	Range             Range        `json:"range"`
	Recording         Recording    `json:"recording"`
	Prices            Prices       `json:"prices"`
	Totals            Metrics      `json:"totals"`
	Breakdowns        []Breakdown  `json:"breakdowns"`
	Models            []ModelPrice `json:"models"`
	ModelsTruncated   bool         `json:"models_truncated"`
	ReportedCostHosts []string     `json:"reported_cost_hosts"`
	// RequestedModels is present only with include=requested_models.
	RequestedModels *RequestedModels `json:"requested_models,omitempty"`
}

// Range is the resolved range; Period is null when from and to were given.
type Range struct {
	Period *string `json:"period"`
	From   string  `json:"from"`
	To     string  `json:"to"`
}

// Recording says what the numbers cover.
type Recording struct {
	PendingReceipts     int          `json:"pending_receipts"`
	RejectedSubmissions uint64       `json:"rejected_submissions"`
	CoverageGap         *CoverageGap `json:"coverage_gap"`
	Partial             bool         `json:"partial"`
	IntegrityError      bool         `json:"integrity_error"`
	Since               *string      `json:"since"`
	Persistent          bool         `json:"persistent"`
	SavedAt             *string      `json:"saved_at"`
	FoldedDays          int          `json:"folded_days"`
}

// Prices says where the prices come from: providers.dev, by the entry each row's answers named.
type Prices struct {
	Currency string `json:"currency"`
	// Rates is which rates are applied: "base", each entry's price in effect. Higher rates an entry publishes above
	// a prompt size (long context) and fast or priority tiers are not applied.
	Rates        string             `json:"rates"`
	ProvidersDev ProvidersDevSource `json:"providers_dev"`
	// OpenRouter and Provimux are kept, empty, for a console that still reads them: no price comes from either.
	OpenRouter OpenRouterSource `json:"openrouter"`
	Provimux   ProvimuxSource   `json:"provimux"`
}

// ProvidersDevSource is the providers.dev dataset whose summaries priced the rows now; nulls when none is held.
type ProvidersDevSource struct {
	URL            string  `json:"url"`
	DatasetVersion *string `json:"dataset_version"`
	GeneratedAt    *string `json:"generated_at"`
}

// OpenRouterSource was OpenRouter's public list; deprecated, always empty.
type OpenRouterSource struct {
	URL       string  `json:"url"`
	FetchedAt *string `json:"fetched_at"`
	Models    int     `json:"models"`
	Remote    bool    `json:"remote"`
}

// ProvimuxSource was Provimux's own table; deprecated, always empty.
type ProvimuxSource struct {
	Updated string `json:"updated"`
	Models  int    `json:"models"`
}

// Metrics are the totals of a set of rows.
type Metrics struct {
	Receipts       int64            `json:"receipts"`
	Valuations     Valuations       `json:"valuations"`
	UnknownReasons map[string]int64 `json:"unknown_reasons"`
	Requests       int64            `json:"requests"`
	Failures       int64            `json:"failures"`
	Tokens         Tokens           `json:"tokens"`
	CacheHitRate   *float64         `json:"cache_hit_rate"`
	Estimate       Estimate         `json:"estimate"`
	ReportedCost   ReportedCost     `json:"reported_cost"`
}

// Tokens are the token buckets.
type Tokens struct {
	Input        InputTokens  `json:"input"`
	Output       OutputTokens `json:"output"`
	Unclassified int64        `json:"unclassified"`
}

// InputTokens are mutually exclusive buckets; Total is their sum.
type InputTokens struct {
	Uncached     int64 `json:"uncached"`
	CacheRead    int64 `json:"cache_read"`
	CacheWrite   int64 `json:"cache_write"`
	CacheWrite5m int64 `json:"cache_write_5m"`
	CacheWrite1h int64 `json:"cache_write_1h"`
	// CacheWrite30m and CacheWrite12h are the writes the usage reports as 30 minutes and 12 hours (OpenAI).
	CacheWrite30m int64 `json:"cache_write_30m"`
	CacheWrite12h int64 `json:"cache_write_12h"`
	Total         int64 `json:"total"`
}

// OutputTokens include reasoning.
type OutputTokens struct {
	Total     int64 `json:"total"`
	Reasoning int64 `json:"reasoning"`
}

// Estimate is valued at list prices, over the rows that have a price.
type Estimate struct {
	CostUSD             float64 `json:"cost_usd"`
	CostWithoutCacheUSD float64 `json:"cost_without_cache_usd"`
	SavedByCachingUSD   float64 `json:"saved_by_caching_usd"`
	PricedRequests      int64   `json:"priced_requests"`
	UnpricedRequests    int64   `json:"unpriced_requests"`
	UnpricedTokens      int64   `json:"unpriced_tokens"`
	FloatingRequests    int64   `json:"floating_requests"`
}

// ReportedCost is what upstreams reported having charged.
type ReportedCost struct {
	ChargeNanodollars       int64   `json:"charge_nanodollars"`
	BYOKUpstreamNanodollars int64   `json:"byok_upstream_nanodollars"`
	USD                     float64 `json:"usd"`
	BYOKUpstreamUSD         float64 `json:"byok_upstream_usd"`
	Requests                int64   `json:"requests"`
}

// Breakdown is one group value's rows.
type Breakdown struct {
	By        []string       `json:"by"`
	Rows      []BreakdownRow `json:"rows"`
	Truncated bool           `json:"truncated"`
}

// BreakdownRow is the dimensions named in by, each as a property, and the metrics of the rows they
// select.
type BreakdownRow struct {
	Day      *string    `json:"day,omitempty"`
	Month    *string    `json:"month,omitempty"`
	Kind     *string    `json:"kind,omitempty"`
	Provider *string    `json:"provider,omitempty"`
	Host     *string    `json:"host,omitempty"`
	Model    *string    `json:"model,omitempty"`
	Key      *ClientKey `json:"key,omitempty"`
	Metrics
}

// ClientKey is a client API key, never the key itself.
type ClientKey struct {
	ID   string  `json:"id"`
	Tail *string `json:"tail"`
	Name *string `json:"name"`
}

// ModelPrice is a provider and model of the range with the price it is valued at.
type ModelPrice struct {
	RowID    string         `json:"row_id"`
	Regime   *receiptRegime `json:"regime,omitempty"`
	Provider string         `json:"provider"`
	Model    string         `json:"model"`
	Requests int64          `json:"requests"`
	Tokens   int64          `json:"tokens"`
	Price    *Price         `json:"price"`
	// UnpricedReasons says why requests of this model in the range have no price, one value per reason that applies,
	// sorted: `no_entry` (their answers named no providers.dev entry), `no_price` (the entry they named publishes no
	// price for the tokens they used), `prices_not_held` (no providers.dev summary is held to price them by). Empty
	// when every request of the model is priced.
	UnpricedReasons []string `json:"unpriced_reasons"`
}

// Why a row is unpriced (ModelPrice.UnpricedReasons).
const (
	unpricedNoEntry       = "no_entry"
	unpricedNoPrice       = "no_price"
	unpricedPricesNotHeld = "prices_not_held"
)

// Price is the price a model is valued at.
type Price struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	// Period is the price period the price is of (02-prices.md section 5), beside the entry and never part of its id;
	// left out before the entry's first price change.
	Period string `json:"period,omitempty"`
	Match  string `json:"match"`
	// Basis is always recorded: a price is decided when a row's first answer is recorded, never at the read. current
	// and mixed are no longer given; the field stays for clients that read it.
	Basis                string   `json:"basis"`
	InputPerMTok         float64  `json:"input_per_mtok"`
	OutputPerMTok        float64  `json:"output_per_mtok"`
	CacheReadPerMTok     *float64 `json:"cache_read_per_mtok"`
	CacheWritePerMTok    *float64 `json:"cache_write_per_mtok"`
	CacheWrite1hPerMTok  *float64 `json:"cache_write_1h_per_mtok"`
	CacheWrite30mPerMTok *float64 `json:"cache_write_30m_per_mtok"`
	CacheWrite12hPerMTok *float64 `json:"cache_write_12h_per_mtok"`
}

// basisRecorded is the one price basis: the price a row was given when its first answer was recorded.
const basisRecorded = "recorded"

// Query answers a request from memory and the store. It writes nothing and starts no download.
func Query(ctx context.Context, request Request) (*Response, error) {
	return defaultRecorder.query(ctx, request)
}

// queryDay is one day of the range as the answer sees it: what the store holds plus the deltas.
type queryDay struct {
	day  string
	rows *dayRows
}

// query answers under mu, the lock every save round holds for its whole length: the store is read
// and the deltas added with no write in between, so each request is counted once. Rows read from the
// store keep their recorded prices, and a row only in the deltas the price decided when its first answer was recorded;
// a row without one is unpriced. Nothing is priced from the summary held at the read (02-prices.md section 5).
func (r *recorder) query(ctx context.Context, req Request) (*Response, error) {
	if r.v2 != nil {
		return r.queryReceipts(ctx, req)
	}
	now := r.opts.now()
	loc := r.location()
	local := now.In(loc)
	todayDate := civil(local.Year(), local.Month(), local.Day())
	_, offset := local.Zone()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.drainLocked()

	store, errStore := r.opts.store()
	if errStore != nil {
		return nil, ErrStoreUnavailable
	}

	state := storeState{secret: r.secret}
	if store != nil {
		var errState error
		if state, errState = r.readState(ctx, store, false, ""); errState != nil {
			return nil, ErrStoreUnavailable
		}
	}

	since := ""
	for day := range r.deltas {
		if since == "" || day < since {
			since = day
		}
	}
	if state.metaOK && state.meta.FirstDay != "" && (since == "" || state.meta.FirstDay < since) {
		since = state.meta.FirstDay
	}

	from, to := resolveRange(req, todayDate, since)
	var days []string
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(time.DateOnly))
	}

	stored := map[string]*dayRows{}
	if store != nil {
		var errRead error
		if stored, errRead = r.readDays(ctx, store, days); errRead != nil {
			return nil, ErrStoreUnavailable
		}
	}

	var assembled []queryDay
	for _, day := range days {
		rows, inStore := stored[day]
		if inStore && rows == nil {
			continue // a value that does not decode: reads skip the day
		}
		deltas := r.deltas[day]
		if rows == nil {
			if deltas == nil {
				continue
			}
			rows = newDayRows(loc.String(), offset)
		}
		if deltas != nil {
			// The deltas' rows take the prices decided when their first answers were recorded; nothing is priced here.
			rows.mergePending(deltas, state.secret)
			rows.mergeAsked(deltas.asked)
		}
		if len(rows.rows) > 0 {
			assembled = append(assembled, queryDay{day: day, rows: rows})
		}
	}

	answer := build(req, assembled)
	if req.IncludeRequested {
		answer.RequestedModels = requestedModelsOf(assembled)
	}
	answer.ObservedAt = formatTime(now)
	answer.Timezone = loc.String()
	answer.UTCOffsetSeconds = offset
	answer.Today = todayDate.Format(time.DateOnly)
	answer.Range = Range{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly)}
	if req.Period != "" {
		period := req.Period
		answer.Range.Period = &period
	}
	if since != "" {
		answer.Recording.Since = &since
	}
	answer.Recording.Persistent = store != nil && (!r.wroteOnce || r.lastWriteOK)
	if !r.lastSavedAt.IsZero() {
		saved := formatTime(r.lastSavedAt)
		answer.Recording.SavedAt = &saved
	}
	answer.Prices = Prices{
		Currency:     "USD",
		Rates:        ratesBase,
		ProvidersDev: ProvidersDevSource{URL: providersDevURL},
		OpenRouter:   OpenRouterSource{URL: openRouterModelsURL},
	}
	if version, generated := r.opts.dataset(); version != "" {
		answer.Prices.ProvidersDev.DatasetVersion = &version
		if !generated.IsZero() {
			at := formatTime(generated)
			answer.Prices.ProvidersDev.GeneratedAt = &at
		}
	}
	return answer, nil
}

// resolveRange is 03-endpoint.md section 2, on calendar dates of the server's zone.
func resolveRange(req Request, today time.Time, since string) (time.Time, time.Time) {
	if req.Period == "" {
		from, _ := parseDay(req.From)
		to, _ := parseDay(req.To)
		return from, to
	}
	y, m, d := today.Date()
	switch req.Period {
	case "today":
		return today, today
	case "yesterday":
		yesterday := civil(y, m, d-1)
		return yesterday, yesterday
	case "7d":
		return civil(y, m, d-6), today
	case "30d":
		return civil(y, m, d-29), today
	case "last_month":
		return civil(y, m-1, 1), civil(y, m, 0)
	case "year":
		return civil(y, time.January, 1), today
	case "all":
		if first, errParse := parseDay(since); errParse == nil && first.Before(today) {
			return first, today
		}
		return today, today
	default: // month
		return civil(y, m, 1), today
	}
}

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
