package savings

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
	// Rates is which rates are applied: "conditional" for v2 receipts or "base" for legacy v1 queries.
	Rates        string             `json:"rates"`
	ProvidersDev ProvidersDevSource `json:"providers_dev"`
}

// ProvidersDevSource is the providers.dev dataset whose summaries priced the rows now; nulls when none is held.
type ProvidersDevSource struct {
	URL            string  `json:"url"`
	DatasetVersion *string `json:"dataset_version"`
	GeneratedAt    *string `json:"generated_at"`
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
