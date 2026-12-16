package readings

import (
	"strings"

	"github.com/MoeForge/moego/json"
)

// Ref is a provider ID followed by a slash and the entire model ID.
type Ref string

func (r Ref) split() (provider, model string, ok bool) {
	provider, model, found := strings.Cut(string(r), "/")
	return provider, model, found && validProvider(provider) && model != ""
}

// Instant preserves the wire's UTC timestamp, including sub-nanosecond precision.
type Instant string

type Snapshot struct {
	ContractVersion int     `json:"contract_version"`
	DatasetVersion  string  `json:"dataset_version" wire:"nonempty"`
	GeneratedAt     Instant `json:"generated_at"`
}

type One[T any] struct {
	Meta Snapshot `json:"meta"`
	Data T        `json:"data"`
}

type Directory struct {
	Providers []string `json:"providers"`
	PIRoutes  []PIWay  `json:"pi_routes"`
}

type PIWay struct {
	PIProvider string   `json:"pi_provider" wire:"nonempty"`
	APIKey     []string `json:"api_key" wire:"nullable"`
	Login      []string `json:"login" wire:"nullable"`
}

// Meta is the runtime projection of /api/v3/meta.
type Meta struct {
	Snapshot
	Directory Directory `json:"directory"`
}

// ProviderReadings is the data of /api/v3/readings/{provider}: the provider's readings in its listing order.
type ProviderReadings struct {
	Provider string    `json:"provider" wire:"nonempty"`
	Readings []Reading `json:"readings"`
}

// Limit is one safe token limit. Value is nil where providers.dev withholds the limit on purpose; AtLeast marks a
// measured lower bound of an input window.
type Limit struct {
	Value   *int64  `json:"value" wire:"positive"`
	Source  string  `json:"source" wire:"measured|providers.dev|provider-docs|models.dev|pi.dev|listing"`
	Date    *string `json:"date,omitempty" wire:"day"`
	AtLeast bool    `json:"at_least,omitempty" wire:"true"`
}

// Limits are a reading's safe limits, each nil where providers.dev states none.
type Limits struct {
	InputWindow *Limit `json:"input_window,omitempty"`
	MaxOutput   *Limit `json:"max_output,omitempty"`
}

// LimitValues are the token counts of a reading's limits, nil where unknown.
type LimitValues struct {
	InputWindow *int64 `json:"input_window"`
	MaxOutput   *int64 `json:"max_output"`
}

// Values returns the limits' token counts.
func (l Limits) Values() LimitValues {
	value := func(limit *Limit) *int64 {
		if limit == nil {
			return nil
		}
		return limit.Value
	}
	return LimitValues{InputWindow: value(l.InputWindow), MaxOutput: value(l.MaxOutput)}
}

// Modalities: nil is unknown, an empty list is known to be empty (omitzero keeps the two apart on encoding).
type Modalities struct {
	Input  []string `json:"input,omitzero"`
	Output []string `json:"output,omitzero"`
}

type Setting struct {
	Location string          `json:"location" wire:"header|body|query"`
	Path     string          `json:"path" wire:"nonempty"`
	Scope    string          `json:"scope" wire:"request|content_block"`
	Value    json.RawMessage `json:"value"`
}

// RetentionOption is one choice of the cache.retention request parameter: the profile it selects, when it
// applies, and the settings a request carries to choose it.
type RetentionOption struct {
	Profile  string    `json:"profile" wire:"nonempty"`
	When     When      `json:"when,omitzero"`
	Settings []Setting `json:"settings"`
}

// Unstated decodes a field providers.dev sends only as null, to say a value is not known: true when present.
type Unstated bool

func (u *Unstated) UnmarshalJSON([]byte) error {
	*u = true
	return nil
}

func (u Unstated) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// Retention is the cache.retention request parameter. A request without a setting gets the short profile,
// unless UnstatedDefault says that default is not known.
type Retention struct {
	UnstatedDefault Unstated          `json:"default,omitempty" wire:"null"`
	Options         []RetentionOption `json:"options"`
}

// CheckCounts are the pre-summed qualifying cache checks and their hits, nil where none were measured.
type CheckCounts struct {
	Hits   *int64 `json:"hits,omitempty"`
	Checks *int64 `json:"checks,omitempty"`
}

// Through is one client's own reliance on a profile.
type Through struct {
	RelyOnS int64 `json:"rely_on_s"`
	CheckCounts
}

type Profile struct {
	RetentionS *int64 `json:"retention_s,omitempty"`
	RelyOnS    *int64 `json:"rely_on_s,omitempty"`
	CheckCounts
	Through map[string]Through `json:"through,omitempty"`
}

// Cache is a reading's caching. The catalog expands the wire's shorthands (expand), so a held reading's cache
// always names its profiles and regimes.
type Cache struct {
	Support      string             `json:"support" wire:"yes|no|unknown"`
	ShortProfile *string            `json:"short_profile,omitempty" wire:"nonempty"`
	LongProfile  *string            `json:"long_profile,omitempty" wire:"nonempty"`
	Profiles     map[string]Profile `json:"profiles,omitempty"`
	Regimes      CacheTable         `json:"regimes,omitempty" wire:"nonempty"`
	Retention    *Retention         `json:"retention,omitempty"`
}

type Card struct {
	Input      *float64            `json:"input"`
	Output     *float64            `json:"output"`
	CacheRead  *float64            `json:"cache_read"`
	CacheWrite map[string]*float64 `json:"cache_write,omitempty"`
}

type Meter struct {
	Meter    string          `json:"meter" wire:"nonempty"`
	Currency *string         `json:"currency" wire:"nonempty"`
	Unit     *string         `json:"unit" wire:"nonempty"`
	Per      *float64        `json:"per" wire:"positive"`
	Rates    Table[*float64] `json:"rates"`
}

type Rates struct {
	Text  RateTable `json:"text,omitempty"`
	Other []Meter   `json:"other,omitempty"`
}

// Reference is the API-equivalent valuation of a reading. A known reference without rates of its own is valued
// at the reading's own rates.
type Reference struct {
	Status string `json:"status" wire:"known|unknown"`
	Ref    *Ref   `json:"ref,omitempty"`
	Rates
	Reason *string `json:"reason,omitempty" wire:"not_listed|no_api_model|not_established|unpriced"`
}

// OwnRates reports whether the reference carries rate tables of its own.
func (r *Reference) OwnRates() bool { return len(r.Text) > 0 || len(r.Other) > 0 }

type Price struct {
	Rates
	Source      *string        `json:"source,omitempty" wire:"measured|providers.dev|provider-docs|models.dev|pi.dev|listing"`
	Date        *string        `json:"date,omitempty" wire:"day"`
	Billing     Table[*string] `json:"billing,omitempty" wire:"per_use|included"`
	Reference   *Reference     `json:"reference,omitempty"`
	Conditions  []string       `json:"conditions,omitempty" wire:"nonempty"`
	Promotional bool           `json:"promotional,omitempty" wire:"true"`
}

type Reading struct {
	Provider      string           `json:"-"` // the provider whose readings hold it, set by the catalog
	Model         string           `json:"model" wire:"nonempty"`
	Name          string           `json:"name" wire:"nonempty"`
	ListingOnly   bool             `json:"listing_only,omitempty" wire:"true"`
	Access        *string          `json:"access,omitempty" wire:"api|subscription"`
	ReleaseDate   *string          `json:"release_date,omitempty" wire:"nonempty"`
	Variants      []string         `json:"variants,omitempty" wire:"nonempty"`
	Limits        Limits           `json:"limits,omitzero"`
	Modalities    Modalities       `json:"modalities,omitzero"`
	EffortLevels  []string         `json:"effort_levels,omitzero"`
	EffortDefault *string          `json:"effort_default,omitempty" wire:"nonempty"`
	APIs          []string         `json:"apis,omitempty" wire:"nonempty"`
	EffortUpdates map[string]*bool `json:"effort_updates,omitempty" wire:"true"`
	ServiceTiers  []string         `json:"service_tiers,omitempty" wire:"nonempty"`
	Price         Price            `json:"price,omitzero"`
	Cache         Cache            `json:"cache,omitzero"`
}

// RecommendedAPI is the first of the reading's APIs, nil when it names none.
func (r *Reading) RecommendedAPI() *string {
	if len(r.APIs) == 0 {
		return nil
	}
	return &r.APIs[0]
}

type Row[T any] struct {
	When  When `json:"when"`
	Value T    `json:"value"`
}

type Table[T any] []Row[T]

type RateTable = Table[*Card]
type CacheTable = Table[*string]

type Equalities struct {
	BillingMode   *string `json:"billing_mode,omitempty" wire:"nonempty"`
	API           *string `json:"api,omitempty" wire:"nonempty"`
	ServiceTier   *string `json:"service_tier,omitempty" wire:"nonempty"`
	Region        *string `json:"region,omitempty" wire:"nonempty"`
	CacheHint     *string `json:"cache_hint,omitempty" wire:"nonempty"`
	RequestOption *string `json:"request_option,omitempty" wire:"caching:auto|caching:other|cache:explicit|cache:implicit"`
	Batch         *bool   `json:"batch,omitempty"`
}

type When struct {
	Equalities
	ContextTokensGT *int64     `json:"context_tokens_gt,omitempty"`
	UTCWindow       *Window    `json:"utc_window,omitempty"`
	DateRange       *DateRange `json:"date_range,omitempty"`
}

type Window struct {
	Days  []int `json:"days"`
	Start int   `json:"start"`
	End   int   `json:"end"`
}

type DateRange struct {
	From  *string `json:"from" wire:"day"`
	Until *string `json:"until" wire:"day"`
}

type Facts struct {
	Equalities
	InputTokens *int64   `json:"input_tokens,omitempty"`
	At          *Instant `json:"at,omitempty"`
}

type Registration struct {
	EffortLevels  []string `json:"effort_levels"`
	InputKinds    []string `json:"input_kinds"`
	EffortUpdates *bool    `json:"effort_updates"`
	EffortDefault *string  `json:"effort_default"`
}

type Result struct {
	Billing        *string      `json:"billing"`
	Access         *string      `json:"access"`
	ProfileID      *string      `json:"profile_id"`
	RecommendedAPI *string      `json:"recommended_api"`
	Reference      *Reference   `json:"reference"`
	Price          [4]*float64  `json:"price"` // input, output, cache read, selected write in USD/MTok
	RetentionS     *int64       `json:"retention_s"`
	RelyOnS        *int64       `json:"rely_on_s"`
	Limits         LimitValues  `json:"limits"`
	Registration   Registration `json:"registration"`
	OutputKinds    []string     `json:"output_kinds"`
	Conditions     []string     `json:"conditions"`
	Promotional    bool         `json:"promotional"`
}
