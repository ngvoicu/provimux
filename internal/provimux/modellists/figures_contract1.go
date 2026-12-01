package modellists

// Contract 1 of the figures, frozen (prices-and-cache.md 5, "Contract 1, frozen"). This is the record
// GET /v1/models?include=figures and GET /v8/management/provimux/figures give, worked out from each summary
// as Provimux held it: the billing kinds made two, the cache prices read from the rules, the other_rates
// flag and rely_on_s. Nothing else in Provimux reads it: the gateway's own readers take the summaries as
// providers.dev gives them (summaries.go). It is served unchanged for two releases from the one that froze
// it, then removed with this file. Do not change what it gives.

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/MoeForge/moego/json"
)

// ---- the kept record: openapi.yaml, components/schemas/Entry and below

// Figures is what Provimux keeps of one entry.
type Figures struct {
	Provider    string       `json:"provider"`
	Model       string       `json:"model"`
	URL         string       `json:"url"`
	Access      string       `json:"access"`
	Price       EntryPrice   `json:"price"`
	Cache       EntryCache   `json:"cache"`
	InputWindow FiguresLimit `json:"input_window"`
	MaxOutput   FiguresLimit `json:"max_output"`
}

// EntryPrice is an entry's price: US dollars per million tokens.
type EntryPrice struct {
	Billing       string           `json:"billing"`
	Reference     *string          `json:"reference"`
	Input         *float64         `json:"input"`
	Output        *float64         `json:"output"`
	CacheRead     *float64         `json:"cache_read"`
	CacheWrite    []CacheWriteRate `json:"cache_write"`
	Tiers         []PriceTier      `json:"tiers"`
	OtherRates    bool             `json:"other_rates"`
	Source        *string          `json:"source"`
	Date          *string          `json:"date"`
	SourcesDiffer bool             `json:"sources_differ"`
}

// CacheWriteRate is the price of a cache write for one lifetime; LifetimeS nil where the source does not
// key the price by lifetime.
type CacheWriteRate struct {
	LifetimeS *int    `json:"lifetime_s"`
	Price     float64 `json:"price"`
}

// PriceTier is a price above a prompt size.
type PriceTier struct {
	InputTokensAbove int      `json:"input_tokens_above"`
	Input            *float64 `json:"input"`
	Output           *float64 `json:"output"`
	CacheRead        *float64 `json:"cache_read"`
	CacheWrite       *float64 `json:"cache_write"`
}

// EntryCache is an entry's prompt caching and its two profiles.
type EntryCache struct {
	Documented string   `json:"documented"`
	Retention  string   `json:"retention"`
	Short      Lifetime `json:"short"`
	Long       Lifetime `json:"long"`
}

// Lifetime is one profile: the lifetime to rely on by the rule of 4.2, and what it rests on.
type Lifetime struct {
	RelyOnS          *int               `json:"rely_on_s"`
	Basis            string             `json:"basis"`
	Date             *string            `json:"date"`
	Safe             SafeLifetime       `json:"safe"`
	DocumentedS      *int               `json:"documented_s"`
	DocumentedStatus *string            `json:"documented_status"`
	ThroughProvimux  []MeasuredLifetime `json:"through_provimux"`
}

// SafeLifetime is providers.dev's own safe value of a profile.
type SafeLifetime struct {
	Seconds      *int            `json:"seconds"`
	Basis        string          `json:"basis"`
	Source       *string         `json:"source"`
	Date         *string         `json:"date"`
	MeasuredWith []FiguresClient `json:"measured_with"`
}

// FiguresClient names a client providers.dev measured with.
type FiguresClient struct {
	Client string  `json:"client"`
	Label  *string `json:"label"`
	Kind   *string `json:"kind"`
}

// MeasuredLifetime is one measurement through Provimux: openapi.yaml, components/schemas/Measurement.
type MeasuredLifetime struct {
	Client     string  `json:"client"`
	Label      *string `json:"label"`
	Counts     bool    `json:"counts"`
	LifetimeS  int     `json:"lifetime_s"`
	Date       *string `json:"date"`
	Checks     int     `json:"checks"`
	Hits       int     `json:"hits"`
	FirstMissS *int    `json:"first_miss_s"`
	Asked      *Asked  `json:"asked"`
}

// Asked is the request field that asked for a lifetime.
type Asked struct {
	Parameter string `json:"parameter"`
	Value     string `json:"value"`
}

// FiguresLimit is a window or an output limit in tokens.
type FiguresLimit struct {
	Tokens  *int    `json:"tokens"`
	AtLeast bool    `json:"at_least"`
	Source  *string `json:"source"`
	Date    *string `json:"date"`
}

// ---- the rule of prices-and-cache.md 4.2

// Basis values of rely_on_s.
const (
	BasisMeasuredThroughProvimux = "measured_through_provimux"
	BasisMeasured                = "measured"
	BasisDocumented              = "documented"
	BasisNone                    = "none"
)

// The providers.dev client ids of measurements through Provimux (4.1, 4.2): a real client, a coding agent
// holding a conversation, and the plain probe. Only the first counts for rely_on_s.
const (
	clientRealThroughProvimux  = "agent+cliproxyapi"
	clientProbeThroughProvimux = "cliproxyapi"
)

// CountsForRelyOn reports whether a measurement by this providers.dev client id is a real client's through
// Provimux (prices-and-cache.md 4.2): today only "agent+cliproxyapi". A plain probe's ("cliproxyapi") never
// counts.
func CountsForRelyOn(client string) bool { return client == clientRealThroughProvimux }

func throughProvimux(client string) bool {
	return client == clientRealThroughProvimux || client == clientProbeThroughProvimux
}

// RelyOn applies prices-and-cache.md 4.2 to one profile of an entry: the lowest measurement that counts (of
// equal ones the newest), else the safe value by its basis (measured, then documented), else nothing.
func RelyOn(safeSeconds *int, safeBasis string, safeDate *string, measured []MeasuredLifetime) (*int, string, *string) {
	var best *MeasuredLifetime
	for i := range measured {
		m := &measured[i]
		if !m.Counts {
			continue
		}
		if best == nil || m.LifetimeS < best.LifetimeS || (m.LifetimeS == best.LifetimeS && dayAfter(m.Date, best.Date)) {
			best = m
		}
	}
	if best != nil {
		return intPtr(best.LifetimeS), BasisMeasuredThroughProvimux, copyString(best.Date)
	}
	if safeSeconds != nil && (safeBasis == BasisMeasured || safeBasis == BasisDocumented) {
		return intPtr(*safeSeconds), safeBasis, copyString(safeDate)
	}
	return nil, BasisNone, nil
}

// dayAfter reports whether day a is after day b; a known day is after an unknown one.
func dayAfter(a, b *string) bool {
	switch {
	case a == nil:
		return false
	case b == nil:
		return true
	}
	return *a > *b // YYYY-MM-DD compares as text
}

// ---- reading an entry summary (GET /api/v1/entries, EntrySummary of API 1.6)

// isDay reports whether value is written YYYY-MM-DD.
func isDay(value string) bool {
	if len(value) != 10 || value[4] != '-' || value[7] != '-' {
		return false
	}
	for i, c := range value {
		if i != 4 && i != 7 && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

type summaryJSON struct {
	Ref            *string        `json:"ref"`
	Provider       *string        `json:"provider"`
	Model          *string        `json:"model"`
	Access         *string        `json:"access"`
	PriceIn        *float64       `json:"price_in"`
	PriceOut       *float64       `json:"price_out"`
	PriceFrom      *string        `json:"price_from"`
	Pricing        *pricingJSON   `json:"pricing"`
	Safe           *safeJSON      `json:"safe"`
	Cache          *string        `json:"cache"`
	CacheRetention *string        `json:"cache_retention"`
	CacheLifetime  *lifetimesJSON `json:"cache_lifetime"`
}

type pricingJSON struct {
	Billing      *string           `json:"billing"`
	ReferenceRef *string           `json:"reference_ref"`
	Rules        []json.RawMessage `json:"rules"`
}

type ruleJSON struct {
	When      json.RawMessage `json:"when"`
	Meter     string          `json:"meter"`
	Operation string          `json:"operation"`
	Amount    *float64        `json:"amount"`
	Currency  *string         `json:"currency"`
	Unit      *struct {
		Name     string   `json:"name"`
		Quantity *float64 `json:"quantity"`
	} `json:"unit"`
}

type conditionJSON struct {
	Kind       string            `json:"kind"`
	Field      string            `json:"field"`
	Op         string            `json:"op"`
	Value      json.RawMessage   `json:"value"`
	Conditions []json.RawMessage `json:"conditions"`
}

type safeJSON struct {
	InputWindow *safeValueJSON `json:"input_window"`
	MaxOutput   *safeValueJSON `json:"max_output"`
	Price       *safePriceJSON `json:"price"`
}

type safeValueJSON struct {
	Value   *float64 `json:"value"`
	AtLeast bool     `json:"at_least"`
	Source  *string  `json:"source"`
	Date    *string  `json:"date"`
}

type safePriceJSON struct {
	Source    *string `json:"source"`
	Date      *string `json:"date"`
	Agreement *string `json:"agreement"`
	Sources   []struct {
		Source string `json:"source"`
		Tiers  []struct {
			InputTokensAbove *float64 `json:"input_tokens_above"`
			Input            *float64 `json:"input"`
			Output           *float64 `json:"output"`
			CacheRead        *float64 `json:"cache_read"`
			CacheWrite       *float64 `json:"cache_write"`
		} `json:"tiers"`
	} `json:"sources"`
}

type lifetimesJSON struct {
	Short     *safeLifetimeJSON  `json:"short"`
	Long      *safeLifetimeJSON  `json:"long"`
	Lifetimes []lifetimeItemJSON `json:"lifetimes"`
}

type safeLifetimeJSON struct {
	SafeS            *int    `json:"safe_s"`
	Basis            *string `json:"basis"`
	Source           *string `json:"source"`
	Date             *string `json:"date"`
	DocumentedS      *int    `json:"documented_s"`
	DocumentedStatus *string `json:"documented_status"`
}

type lifetimeItemJSON struct {
	RetentionProfile string  `json:"retention_profile"`
	Basis            string  `json:"basis"`
	Date             *string `json:"date"`
	LifetimeS        *int    `json:"lifetime_s"` // missing or null: no measurement
	Client           *string `json:"client"`
	ClientLabel      *string `json:"client_label"`
	ClientKind       *string `json:"client_kind"`
	Parameter        *string `json:"parameter"`
	Value            *string `json:"value"`
	Checks           int     `json:"checks"`
	Hits             int     `json:"hits"`
	FirstMissS       *int    `json:"first_miss_s"`
	Chosen           bool    `json:"chosen"`
}

// ReadEntrySummary turns one entry summary into the kept record. An error means Provimux cannot read the
// entry: it is left out, and the others are kept.
func ReadEntrySummary(raw []byte) (Figures, error) {
	var s summaryJSON
	if err := json.Unmarshal(raw, &s); err != nil {
		return Figures{}, fmt.Errorf("entry: %w", err)
	}
	provider, model := trimmed(s.Provider), trimmed(s.Model)
	switch {
	case provider == "" || model == "" || strings.Contains(provider, "/"):
		return Figures{}, errors.New("entry: no provider or model")
	case trimmed(s.Ref) != EntryRef(provider, model):
		return Figures{}, errors.New("entry: ref is not provider/model")
	case s.Pricing == nil || s.Safe == nil || s.Safe.InputWindow == nil || s.Safe.MaxOutput == nil || s.Safe.Price == nil:
		return Figures{}, errors.New("entry: pricing or safe missing")
	case s.CacheLifetime == nil || s.CacheLifetime.Short == nil || s.CacheLifetime.Long == nil:
		return Figures{}, errors.New("entry: cache_lifetime missing")
	}
	f := Figures{
		Provider:    provider,
		Model:       model,
		URL:         EntryPageURL(provider, model),
		Access:      oneOf(s.Access, "unknown", "api", "subscription", "unknown"),
		Price:       readPrice(&s),
		InputWindow: readLimit(s.Safe.InputWindow),
		MaxOutput:   readLimit(s.Safe.MaxOutput),
	}
	f.Cache = EntryCache{
		Documented: oneOf(s.Cache, "unknown", "yes", "no", "unknown"),
		Retention:  oneOf(s.CacheRetention, "unknown", "supported", "unsupported", "unknown"),
		Short:      readLifetime("short", s.CacheLifetime.Short, s.CacheLifetime.Lifetimes),
		Long:       readLifetime("long", s.CacheLifetime.Long, s.CacheLifetime.Lifetimes),
	}
	return f, nil
}

func readPrice(s *summaryJSON) EntryPrice {
	p := EntryPrice{CacheWrite: []CacheWriteRate{}, Tiers: []PriceTier{}}
	switch billing := trimmed(s.Pricing.Billing); billing {
	case "per_use", "reference":
		p.Billing = billing
	default: // not_applicable, unknown, or a value this reader does not know
		p.Billing = "unknown"
	}
	safe := s.Safe.Price
	p.Source, p.Date = copyString(safe.Source), day(safe.Date)
	p.SourcesDiffer = safe.Agreement != nil && *safe.Agreement == "differ"
	if p.Billing == "unknown" {
		// No price applies or none is known: every price is null.
		return p
	}
	if p.Billing == "reference" {
		reference := s.PriceFrom
		if reference == nil {
			reference = s.Pricing.ReferenceRef
		}
		if reference != nil && !isEntryRef(*reference) {
			// Not a reference the contract can carry: the entry's price is left out.
			p.Billing = "unknown"
			return p
		}
		p.Reference = copyString(reference)
	}
	p.Input, p.Output = copyFloat(s.PriceIn), copyFloat(s.PriceOut)
	if safe.Source != nil {
		for _, source := range safe.Sources {
			if source.Source != *safe.Source {
				continue
			}
			for _, tier := range source.Tiers {
				if tier.InputTokensAbove == nil || math.Abs(math.Round(*tier.InputTokensAbove)) > maxFiguresTokens {
					continue // no size, or one too large to carry: the tier is left out
				}
				p.Tiers = append(p.Tiers, PriceTier{InputTokensAbove: int(math.Round(*tier.InputTokensAbove)),
					Input: copyFloat(tier.Input), Output: copyFloat(tier.Output), CacheRead: copyFloat(tier.CacheRead), CacheWrite: copyFloat(tier.CacheWrite)})
			}
			break
		}
	}
	sort.SliceStable(p.Tiers, func(i, j int) bool { return p.Tiers[i].InputTokensAbove < p.Tiers[j].InputTokensAbove })
	tierAt := map[int]bool{}
	for _, tier := range p.Tiers {
		tierAt[tier.InputTokensAbove] = true
	}
	for _, raw := range s.Pricing.Rules {
		var rule ruleJSON
		if err := json.Unmarshal(raw, &rule); err != nil {
			p.OtherRates = true // a rule this reader cannot read: a rate the record does not carry
			continue
		}
		if rule.Meter == "text.cache_write" && rule.Amount != nil && !validPrice(*rule.Amount) {
			continue // a negative cache write price is left out, as a negative cache read price is
		}
		conditional := len(rule.When) > 0 && string(rule.When) != "null"
		basePrice := rule.Operation == "set" && perMillionUSD(&rule)
		switch {
		case !conditional && basePrice && rule.Meter == "text.cache_read":
			if p.CacheRead == nil {
				p.CacheRead = copyFloat(rule.Amount)
			}
		case !conditional && basePrice && rule.Meter == "text.cache_write":
			p.CacheWrite = append(p.CacheWrite, CacheWriteRate{Price: *rule.Amount})
		case !conditional:
			// Base input and output come from price_in and price_out; other unconditional rules (web search, ...)
			// are not rates of this record and are no "other rate" either (4.1: any other rule with a when).
		case basePrice && rule.Meter == "text.cache_write":
			if lifetime, ok := retentionCondition(rule.When); ok {
				p.CacheWrite = append(p.CacheWrite, CacheWriteRate{LifetimeS: intPtr(lifetime), Price: *rule.Amount})
			} else {
				p.OtherRates = p.OtherRates || !carriedByTier(rule.When, tierAt)
			}
		default:
			p.OtherRates = p.OtherRates || !carriedByTier(rule.When, tierAt)
		}
	}
	sort.SliceStable(p.CacheWrite, func(i, j int) bool {
		a, b := p.CacheWrite[i].LifetimeS, p.CacheWrite[j].LifetimeS
		switch {
		case a == nil:
			return b != nil
		case b == nil:
			return false
		}
		return *a < *b
	})
	return p
}

// perMillionUSD reports whether a rule's amount is US dollars per million tokens.
func perMillionUSD(rule *ruleJSON) bool {
	return rule.Amount != nil && rule.Currency != nil && strings.EqualFold(*rule.Currency, "USD") &&
		rule.Unit != nil && rule.Unit.Name == "token" && rule.Unit.Quantity != nil && *rule.Unit.Quantity == 1e6
}

// retentionCondition reads a condition "cache.retention_s eq N" with a whole N above 0.
func retentionCondition(raw json.RawMessage) (int, bool) {
	var c conditionJSON
	if json.Unmarshal(raw, &c) != nil || c.Kind != "predicate" || c.Field != "cache.retention_s" || c.Op != "eq" {
		return 0, false
	}
	var value float64
	if json.Unmarshal(c.Value, &value) != nil || value <= 0 || value != math.Trunc(value) {
		return 0, false
	}
	return int(value), true
}

// carriedByTier reports whether a conditional rule is a price above a prompt size that the record's tiers
// carry: its condition is only "request.context_tokens (or request.input_tokens) gt N" at a tier's N.
func carriedByTier(raw json.RawMessage, tierAt map[int]bool) bool {
	var c conditionJSON
	if json.Unmarshal(raw, &c) != nil || c.Kind != "predicate" || c.Op != "gt" ||
		(c.Field != "request.context_tokens" && c.Field != "request.input_tokens") {
		return false
	}
	var value float64
	if json.Unmarshal(c.Value, &value) != nil || value != math.Trunc(value) {
		return false
	}
	return tierAt[int(value)]
}

func readLimit(v *safeValueJSON) FiguresLimit {
	limit := FiguresLimit{AtLeast: v.AtLeast, Source: copyString(v.Source), Date: day(v.Date)}
	if tokens, ok := wholeTokens(v.Value); ok {
		limit.Tokens = intPtr(tokens)
	} else {
		limit.AtLeast = false
	}
	return limit
}

// wholeTokens reads a token count: rounded to a whole number, never below 0 and never above maxFiguresTokens.
// Anything else is no count (left out, never clamped).
func wholeTokens(value *float64) (int, bool) {
	if value == nil {
		return 0, false
	}
	rounded := math.Round(*value)
	if math.IsNaN(rounded) || rounded < 0 || rounded > maxFiguresTokens || rounded > float64(math.MaxInt) {
		return 0, false
	}
	return int(rounded), true
}

func readLifetime(profile string, safe *safeLifetimeJSON, items []lifetimeItemJSON) Lifetime {
	out := Lifetime{
		Safe: SafeLifetime{
			Basis:        oneOf(safe.Basis, BasisNone, BasisMeasured, BasisDocumented, BasisNone),
			Source:       copyString(safe.Source),
			Date:         day(safe.Date),
			MeasuredWith: []FiguresClient{},
		},
		DocumentedS:      copyNonNegative(safe.DocumentedS),
		DocumentedStatus: copyString(safe.DocumentedStatus),
		ThroughProvimux:  []MeasuredLifetime{},
	}
	if out.Safe.Basis != BasisNone {
		out.Safe.Seconds = copyNonNegative(safe.SafeS)
	}
	if out.Safe.Seconds == nil {
		out.Safe.Basis = BasisNone
	}
	seen := map[string]bool{}
	for _, item := range items {
		if item.RetentionProfile != profile || item.Basis != "measured" || item.Client == nil || item.LifetimeS == nil || *item.LifetimeS < 0 {
			continue
		}
		client := *item.Client
		// An empty client id names no client: left out here, as the disk copy's reading refuses it (Lifetime.check).
		if item.Chosen && out.Safe.Basis == BasisMeasured && client != "" && !seen[client] {
			seen[client] = true
			out.Safe.MeasuredWith = append(out.Safe.MeasuredWith, FiguresClient{Client: client,
				Label: copyString(item.ClientLabel), Kind: copyString(item.ClientKind)})
		}
		if !throughProvimux(client) {
			continue
		}
		m := MeasuredLifetime{Client: client, Label: copyString(item.ClientLabel), Counts: CountsForRelyOn(client),
			LifetimeS: *item.LifetimeS, Date: day(item.Date), Checks: item.Checks, Hits: item.Hits,
			FirstMissS: copyNonNegative(item.FirstMissS)}
		if item.Parameter != nil && item.Value != nil {
			m.Asked = &Asked{Parameter: *item.Parameter, Value: *item.Value}
		}
		out.ThroughProvimux = append(out.ThroughProvimux, m)
	}
	// Newest first; of one day, as providers.dev lists them.
	sort.SliceStable(out.ThroughProvimux, func(i, j int) bool {
		return dayAfter(out.ThroughProvimux[i].Date, out.ThroughProvimux[j].Date)
	})
	out.RelyOnS, out.Basis, out.Date = RelyOn(out.Safe.Seconds, out.Safe.Basis, out.Safe.Date, out.ThroughProvimux)
	return out
}
