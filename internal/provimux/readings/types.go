package readings

import (
	"net/url"
	"strings"

	"github.com/MoeForge/moego/json"
)

// Ref is a provider ID followed by a slash and the entire model ID.
type Ref string

func (r Ref) split() (provider, model string, ok bool) {
	provider, model, found := strings.Cut(string(r), "/")
	return provider, model, found && validProvider(provider) && model != ""
}

// EntryPath returns the site's entry path with each identifier escaped separately.
func (r Ref) EntryPath() string {
	provider, model, ok := r.split()
	if !ok {
		return ""
	}
	return "/api/v2/entries/" + url.PathEscape(provider) + "/" + url.PathEscape(model)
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

// Meta is the runtime projection of /api/v2/meta.
type Meta struct {
	Snapshot
	Directory Directory `json:"directory"`
}

type ProviderReadings struct {
	Provider string    `json:"provider" wire:"nonempty"`
	Listing  *Listing  `json:"listing"`
	Readings []Reading `json:"readings"`
}

type Listing struct {
	Basis    string  `json:"basis" wire:"nonempty"`
	ListedAt *string `json:"listed_at" wire:"day"`
}

type EntryLink struct {
	Provider string `json:"provider" wire:"nonempty"`
	Model    string `json:"model" wire:"nonempty"`
}

type Pair struct {
	Provider string `json:"provider" wire:"nonempty"`
	SignIn   string `json:"sign_in" wire:"api_key|login"`
	Model    string `json:"model" wire:"nonempty"`
}

type Limits struct {
	Context     *int64 `json:"context" wire:"positive"`
	InputCap    *int64 `json:"input_cap" wire:"positive"`
	InputWindow *int64 `json:"input_window" wire:"positive"`
	MaxOutput   *int64 `json:"max_output" wire:"positive"`
}

type Stamp struct {
	Source *string `json:"source" wire:"measured|providers.dev|provider-docs|models.dev|pi.dev|listing"`
	Date   *string `json:"date" wire:"day"`
}

type LimitNote struct {
	Stamp
	AtLeast bool    `json:"at_least"`
	Reason  *string `json:"reason" wire:"nonempty"`
}

type LimitNotes struct {
	InputWindow LimitNote `json:"input_window"`
	MaxOutput   LimitNote `json:"max_output"`
}

type Modalities struct {
	Input  []string `json:"input" wire:"nullable,nonempty"`
	Output []string `json:"output" wire:"nullable,nonempty"`
}

type Reasoning struct {
	Supported   *bool    `json:"supported"`
	Levels      []string `json:"levels" wire:"nullable"`
	BudgetMin   *int64   `json:"budget_min"`
	BudgetMax   *int64   `json:"budget_max"`
	CanDisable  *bool    `json:"can_disable"`
	Dynamic     *bool    `json:"dynamic"`
	DisableWith *string  `json:"disable_with"`
}

type Offer struct {
	ID               string     `json:"id" wire:"nonempty"`
	Entry            *EntryLink `json:"entry"`
	Position         int        `json:"position"`
	Name             *string    `json:"name"`
	Owner            *string    `json:"owner"`
	Canonical        *string    `json:"canonical"`
	Released         *string    `json:"released"`
	ContextWindow    *int64     `json:"context_window" wire:"positive"`
	MaxInput         *int64     `json:"max_input" wire:"positive"`
	MaxOutput        *int64     `json:"max_output" wire:"positive"`
	Aliases          []string   `json:"aliases"`
	Variants         []string   `json:"variants"`
	Plans            []string   `json:"plans"`
	InputModalities  []string   `json:"input_modalities" wire:"nullable"`
	OutputModalities []string   `json:"output_modalities" wire:"nullable"`
	Reasoning        *Reasoning `json:"reasoning"`
	WebSearch        *bool      `json:"web_search"`
	Hidden           *bool      `json:"hidden"`
	RemovedOn        *string    `json:"removed_on" wire:"day"`
}

type Mode struct {
	Supported      *bool    `json:"supported"`
	MinTokens      *int64   `json:"min_tokens"`
	MaxBreakpoints *int64   `json:"max_breakpoints"`
	Targets        []string `json:"targets" wire:"nullable,nonempty"`
}

type APICache struct {
	Implicit Mode `json:"implicit"`
	Explicit Mode `json:"explicit"`
}

type API struct {
	EffortDefault *string  `json:"effort_default" wire:"nonempty"`
	EffortUpdates *bool    `json:"effort_updates"`
	EffortLevels  []string `json:"effort_levels" wire:"nullable,nonempty"`
	Cache         APICache `json:"cache"`
}

type Setting struct {
	Location string          `json:"location" wire:"header|body|query"`
	Path     string          `json:"path" wire:"nonempty"`
	Scope    string          `json:"scope" wire:"request|content_block"`
	Value    json.RawMessage `json:"value"`
}

type Option struct {
	Value    string    `json:"value" wire:"nonempty"`
	When     When      `json:"when"`
	Settings []Setting `json:"settings"`
	Profile  *string   `json:"profile" wire:"nonempty"`
}

type Control struct {
	Support string         `json:"support" wire:"supported|unsupported|unknown"`
	Default Table[*string] `json:"default" wire:"nonempty"`
	Options []Option       `json:"options" wire:"nullable"`
}

type Profile struct {
	RetentionS *int64           `json:"retention_s"`
	RelyOnS    *int64           `json:"rely_on_s"`
	Through    map[string]int64 `json:"through"`
}

type Cache struct {
	Support      string             `json:"support" wire:"yes|no|unknown"`
	ShortProfile *string            `json:"short_profile" wire:"nonempty"`
	LongProfile  *string            `json:"long_profile" wire:"nonempty"`
	Profiles     map[string]Profile `json:"profiles"`
	Regimes      CacheTable         `json:"regimes" wire:"nonempty"`
}

type Card struct {
	Input      *float64            `json:"input"`
	Output     *float64            `json:"output"`
	CacheRead  *float64            `json:"cache_read"`
	CacheWrite map[string]*float64 `json:"cache_write"`
}

type Meter struct {
	Meter    string          `json:"meter" wire:"nonempty"`
	Currency *string         `json:"currency" wire:"nonempty"`
	Unit     *string         `json:"unit" wire:"nonempty"`
	Per      *float64        `json:"per" wire:"positive"`
	Rates    Table[*float64] `json:"rates"`
}

type Withheld struct {
	Meter  string   `json:"meter" wire:"nonempty"`
	When   When     `json:"when"`
	Reason string   `json:"reason"`
	Fields []string `json:"fields" wire:"nonempty"`
}

type Rates struct {
	Text     RateTable  `json:"text"`
	Other    []Meter    `json:"other"`
	Withheld []Withheld `json:"withheld"`
}

type Reference struct {
	Status string  `json:"status" wire:"known|unknown"`
	Ref    *Ref    `json:"ref"`
	Rates  *Rates  `json:"rates,omitempty"`
	Reason *string `json:"reason,omitempty" wire:"not_listed|no_api_model|not_established|unpriced"`
}

type Pricing struct {
	Rates      Rates          `json:"rates"`
	Billing    Table[*string] `json:"billing" wire:"per_use|included"`
	Reference  *Reference     `json:"reference"`
	Stamp      Stamp          `json:"stamp"`
	Conditions []string       `json:"conditions" wire:"nonempty"`
}

type Reading struct {
	Provider       string             `json:"provider" wire:"nonempty"`
	Model          string             `json:"model" wire:"nonempty"`
	Name           string             `json:"name" wire:"nonempty"`
	Access         *string            `json:"access" wire:"api|subscription"`
	CanonicalID    *string            `json:"canonical_id" wire:"nonempty"`
	Type           *string            `json:"type" wire:"nonempty"`
	ReleaseDate    *string            `json:"release_date" wire:"nonempty"`
	Family         *string            `json:"family" wire:"nonempty"`
	Entry          bool               `json:"entry"`
	Offers         []Offer            `json:"offers"`
	PI             []Pair             `json:"pi"`
	Limits         Limits             `json:"limits"`
	LimitNotes     LimitNotes         `json:"limit_notes"`
	Modalities     Modalities         `json:"modalities"`
	RecommendedAPI *string            `json:"recommended_api" wire:"nonempty"`
	APIs           map[string]API     `json:"apis"`
	Controls       map[string]Control `json:"controls"`
	Cache          Cache              `json:"cache"`
	Pricing        Pricing            `json:"pricing"`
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
	Limits         Limits       `json:"limits"`
	Registration   Registration `json:"registration"`
	OutputKinds    []string     `json:"output_kinds"`
	Conditions     []string     `json:"conditions"`
	Withheld       []Withheld   `json:"withheld"`
}
