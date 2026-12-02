package modellists

// Provimux's own reading of providers.dev: the summaries as providers.dev gave them (figures.go) and the listings
// (published.go), read by providers.dev's reading rules (https://providers.dev/docs/api/#reading) for the entries a
// route names, and by nothing else. A value is never taken from another entry, another source or a model's name, and
// null stays null. Two readers use it: the limits, levels and kinds of input a model list gives a client (R2, R7,
// R8), and the prices Savings counts a row at (rows 6 and 7).

import (
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MoeForge/moego/json"
)

// entrySummary is the part of a summary these readers read.
type entrySummary struct {
	Ref  string `json:"ref"`
	Safe *struct {
		InputWindow *struct {
			Value *float64 `json:"value"`
		} `json:"input_window"`
		MaxOutput *struct {
			Value *float64 `json:"value"`
		} `json:"max_output"`
	} `json:"safe"`
	Pricing *struct {
		Billing      *string       `json:"billing"`
		Introductory *introductory `json:"introductory"`
	} `json:"pricing"`
	PriceFrom          *string             `json:"price_from"`
	PriceAtPublication *priceAtPublication `json:"price_at_publication"`
}

// introductory is pricing.introductory (API 1.21.0): price_at_publication is the list price from list_from, a date in
// UTC; before it the introductory text price applies (R4). Absent from an older copy: none.
type introductory struct {
	ListFrom string   `json:"list_from"`
	PriceIn  *float64 `json:"price_in"`
	PriceOut *float64 `json:"price_out"`
}

// inEffect is whether the introductory price applies at the instant at: before list_from. A list_from that is no date
// gives none, as the reference reader's comparison with an invalid date does.
func (i *introductory) inEffect(at time.Time) bool {
	if i == nil {
		return false
	}
	listFrom, err := time.Parse(time.DateOnly, i.ListFrom)
	return err == nil && at.Before(listFrom)
}

type priceAtPublication struct {
	Rates      []rateInEffect `json:"rates"`
	NextChange *struct {
		At    string         `json:"at"`
		Rates []rateInEffect `json:"rates"`
	} `json:"next_change"`
}

type rateInEffect struct {
	Meter         string   `json:"meter"`
	LifetimeS     *float64 `json:"lifetime_s"`
	LifetimeValue *string  `json:"lifetime_value"`
	Amount        *float64 `json:"amount"`
	Currency      string   `json:"currency"`
	Unit          *struct {
		Name     string   `json:"name"`
		Quantity *float64 `json:"quantity"`
	} `json:"unit"`
}

func readEntrySummary(raw json.RawMessage) (*entrySummary, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var summary entrySummary
	if json.Unmarshal(raw, &summary) != nil {
		return nil, false
	}
	return &summary, true
}

// ---- the held listings, for this package's readers

var listingsHeld atomic.Pointer[func() *Document]

// SetListingsHeld registers the reader of the held listings; nil removes it. sdk/cliproxy holds them.
func SetListingsHeld(read func() *Document) {
	if read == nil {
		listingsHeld.Store(nil)
		return
	}
	listingsHeld.Store(&read)
}

// HeldListings is the held listings, nil when none are held or no reader is registered.
func HeldListings() *Document {
	read := listingsHeld.Load()
	if read == nil || *read == nil {
		return nil
	}
	return (*read)()
}

// listingRow is the row of an entry in its provider's listing: the row that names the entry, else the row whose id
// is the entry's model (providers.dev's reference reader, listingRow).
func listingRow(listings *Document, provider, model string) *ListingModel {
	if listings == nil {
		return nil
	}
	listing, ok := listings.Listings[provider]
	if !ok {
		return nil
	}
	for i := range listing.Models {
		row := &listing.Models[i]
		if row.Entry != nil && row.Entry.Provider == provider && row.Entry.Model == model {
			return row
		}
	}
	for i := range listing.Models {
		if listing.Models[i].ID == model {
			return &listing.Models[i]
		}
	}
	return nil
}

// ListedEntryOf is the entry of a model id in provider's listing (row 3): the row whose id, alias or variant is id,
// exactly, and the entry it names; "" where no row has the id or the row names no entry. A Devin request id (an effort
// variant) is read this way.
func ListedEntryOf(provider, id string) string {
	listings := HeldListings()
	if listings == nil || id == "" {
		return ""
	}
	listing, ok := listings.Listings[provider]
	if !ok {
		return ""
	}
	for _, row := range listing.Models {
		if row.ID != id && !slices.Contains(row.Aliases, id) && !slices.Contains(row.Variants, id) {
			continue
		}
		if row.Entry == nil || row.Entry.Provider != provider {
			return ""
		}
		return EntryRef(row.Entry.Provider, row.Entry.Model)
	}
	return ""
}

// ---- the values a model list gives (rows 12, 13, 19 and 20; R2, R7, R8)

// ModelValues are what a list tells a client of a model: its window, its output limit, its reasoning levels and its
// kinds of input, read from the entries its routes name. A nil number or a nil list is unknown; an empty Levels with
// LevelsKnown is "no reasoning".
type ModelValues struct {
	Entries         []string // the entries read, each with a summary
	Window          *int
	MaxOutput       *int
	FromListing     []string // "window", "max_output": taken from a listing row, not a safe value (R7)
	Levels          []string
	LevelsKnown     bool
	InputKinds      []string
	InputKindsKnown bool
}

type memberValues struct {
	entry           string // "" for a ref with no summary
	window, output  *int
	fromListing     []string
	levels          []string
	levelsKnown     bool
	inputKinds      []string
	inputKindsKnown bool
}

func tokensOf(value *float64) *int {
	if value == nil || math.IsNaN(*value) || *value < 0 || *value > maxFiguresTokens {
		return nil
	}
	tokens := int(math.Round(*value))
	return &tokens
}

func positive(value *int) *int {
	if value == nil || *value <= 0 {
		return nil
	}
	v := *value
	return &v
}

// valuesOfRef reads one named entry: its summary's safe values, and where one is null its listing row's (R7). A ref
// with no summary is no entry: only its listing row can give a limit.
func valuesOfRef(ref string, figures *FiguresDocument, listings *Document) memberValues {
	var out memberValues
	provider, model, _ := strings.Cut(ref, "/")
	row := listingRow(listings, provider, model)
	if summary, ok := readEntrySummary(figures.Summary(ref)); ok {
		out.entry = ref
		if summary.Safe != nil {
			if summary.Safe.InputWindow != nil {
				out.window = tokensOf(summary.Safe.InputWindow.Value)
			}
			if summary.Safe.MaxOutput != nil {
				out.output = tokensOf(summary.Safe.MaxOutput.Value)
			}
		}
	}
	if row != nil {
		if out.window == nil {
			listed := positive(row.MaxInput)
			if listed == nil {
				listed = positive(row.ContextWindow)
			}
			if listed != nil {
				out.window = listed
				out.fromListing = append(out.fromListing, "window")
			}
		}
		if out.output == nil {
			if listed := positive(row.MaxOutput); listed != nil {
				out.output = listed
				out.fromListing = append(out.fromListing, "max_output")
			}
		}
		if row.Reasoning != nil {
			if row.Reasoning.Supported != nil && !*row.Reasoning.Supported {
				out.levels, out.levelsKnown = []string{}, true
			} else if row.Reasoning.Levels != nil {
				out.levels, out.levelsKnown = append([]string{}, row.Reasoning.Levels...), true
			}
		}
		if row.InputModalities != nil {
			out.inputKinds, out.inputKindsKnown = append([]string{}, row.InputModalities...), true
		}
	}
	return out
}

// ValuesOf reads the entries a model's routes name (R2: for each account in the order they are tried, the entries
// its answers named, else the one the gateway expects; each ref once) and combines them by R8: a limit is the
// smallest any states, unknown where one states none; levels and kinds of input are what they all state, unknown
// where two differ. No ref: every value unknown.
func ValuesOf(refs []string) ModelValues {
	return valuesOf(refs, HeldFigures(), HeldListings())
}

func valuesOf(refs []string, figures *FiguresDocument, listings *Document) ModelValues {
	var members []memberValues
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		members = append(members, valuesOfRef(ref, figures, listings))
	}
	var out ModelValues
	if len(members) == 0 {
		return out
	}
	windows, outputs := make([]*int, 0, len(members)), make([]*int, 0, len(members))
	fromListing := map[string]bool{}
	for _, member := range members {
		if member.entry != "" {
			out.Entries = append(out.Entries, member.entry)
		}
		windows = append(windows, member.window)
		outputs = append(outputs, member.output)
		for _, field := range member.fromListing {
			fromListing[field] = true
		}
	}
	out.Window, out.MaxOutput = smallestOf(windows), smallestOf(outputs)
	for field := range fromListing {
		out.FromListing = append(out.FromListing, field)
	}
	sort.Strings(out.FromListing)
	first := members[0]
	out.Levels, out.LevelsKnown = first.levels, first.levelsKnown
	out.InputKinds, out.InputKindsKnown = first.inputKinds, first.inputKindsKnown
	for _, member := range members[1:] {
		if out.LevelsKnown && (!member.levelsKnown || !slices.Equal(member.levels, out.Levels)) {
			out.Levels, out.LevelsKnown = nil, false
		}
		if out.InputKindsKnown && (!member.inputKindsKnown || !slices.Equal(member.inputKinds, out.InputKinds)) {
			out.InputKinds, out.InputKindsKnown = nil, false
		}
	}
	return out
}

// smallestOf is the smallest value any states; nil where one states none.
func smallestOf(values []*int) *int {
	var out *int
	for _, value := range values {
		if value == nil {
			return nil
		}
		if out == nil || *value < *out {
			v := *value
			out = &v
		}
	}
	return out
}

// ---- the price an entry counts a row at (rows 6, 7 and 10)

// PublishedPrice is an entry's price in effect, in US dollars per million tokens: rows 6 and 7 of the reading rules,
// without a size tier or a service tier (a row of Savings sums requests of every size). A nil part is not published.
type PublishedPrice struct {
	Ref       string
	Billing   string   // pricing.billing as published
	PriceFrom *string  // the entry whose API list price a reference price is
	Input     *float64 // text.input
	Output    *float64 // text.output
	CacheRead *float64 // text.cache_read
	// CacheWrite is the write rate keyed by no lifetime, else the rate of the shortest lifetime (R5, no lifetime
	// known); CacheWrite1h the rate keyed by 3,600 seconds, else the rate keyed by no lifetime (the price of every
	// lifetime). Where the rates are keyed by other lifetimes only, an hour has none.
	CacheWrite   *float64
	CacheWrite1h *float64
	// CacheWrite30m and CacheWrite12h are the rates keyed by 1,800 and 43,200 seconds, else the rate keyed by no
	// lifetime (OpenAI's two lifetimes).
	CacheWrite30m *float64
	CacheWrite12h *float64
	// CacheWrite5m is the rate keyed by 300 seconds, else the rate keyed by no lifetime (Anthropic's 5 minutes).
	CacheWrite5m *float64
}

// PriceOf reads the price of ref at the instant at from the held summary (R4: before an introductory price's
// list_from, its price_in and price_out, and no cache price, since it states none; else a copy held at or after
// next_change.at reads its rates). false: no summary is held for ref, or its billing is not_applicable (no per-token
// price).
func PriceOf(ref string, at time.Time) (PublishedPrice, bool) {
	return priceOf(ref, HeldFigures(), at)
}

// PriceChanges are the instants, in UTC and in order, at which the price of ref in effect changes by the held summary
// (R4): an introductory price's list_from, and next_change.at. Between two of them, and before the first, one price
// is in effect, whatever the clock says when it is read. held is false where no summary with a price is held for ref:
// its schedule is then unknown, which is not the same as a price that states no change.
func PriceChanges(ref string) (changes []time.Time, held bool) {
	doc := HeldFigures()
	memo := priceChangesMemo.Load()
	if memo == nil || memo.doc != doc {
		memo = &changesMemo{doc: doc, byRef: map[string]heldChanges{}}
		priceChangesMemo.Store(memo)
	}
	memo.mu.Lock()
	defer memo.mu.Unlock()
	known, ok := memo.byRef[ref]
	if !ok {
		known.changes, known.held = priceChanges(ref, doc)
		memo.byRef[ref] = known
	}
	return known.changes, known.held
}

type heldChanges struct {
	changes []time.Time
	held    bool
}

// changesMemo is PriceChanges of one held document, read once per entry: Savings asks for every answer it records,
// and a held document is never changed once made.
type changesMemo struct {
	doc   *FiguresDocument
	mu    sync.Mutex
	byRef map[string]heldChanges
}

var priceChangesMemo atomic.Pointer[changesMemo]

func priceChanges(ref string, figures *FiguresDocument) ([]time.Time, bool) {
	summary, ok := readEntrySummary(figures.Summary(ref))
	if !ok || summary.PriceAtPublication == nil {
		return nil, false
	}
	var changes []time.Time
	if pricing := summary.Pricing; pricing != nil && pricing.Introductory != nil {
		if listFrom, err := time.Parse(time.DateOnly, pricing.Introductory.ListFrom); err == nil {
			changes = append(changes, listFrom.UTC())
		}
	}
	if change := summary.PriceAtPublication.NextChange; change != nil {
		if when, err := time.Parse(time.RFC3339Nano, change.At); err == nil {
			changes = append(changes, when.UTC())
		}
	}
	slices.SortFunc(changes, func(a, b time.Time) int { return a.Compare(b) })
	return slices.CompactFunc(changes, func(a, b time.Time) bool { return a.Equal(b) }), true
}

func priceOf(ref string, figures *FiguresDocument, at time.Time) (PublishedPrice, bool) {
	summary, ok := readEntrySummary(figures.Summary(ref))
	if !ok || summary.PriceAtPublication == nil {
		return PublishedPrice{}, false
	}
	price := PublishedPrice{Ref: ref, PriceFrom: copyString(summary.PriceFrom)}
	if summary.Pricing != nil && summary.Pricing.Billing != nil {
		price.Billing = *summary.Pricing.Billing
	}
	if price.Billing == "not_applicable" {
		return PublishedPrice{}, false
	}
	// R4: before list_from the introductory price applies, not the list price the rates hold. It states the text input
	// and output price only: the cache-read and cache-write prices are unknown.
	if pricing := summary.Pricing; pricing != nil && pricing.Introductory.inEffect(at) {
		price.Input, price.Output = copyFloat(pricing.Introductory.PriceIn), copyFloat(pricing.Introductory.PriceOut)
		return price, true
	}
	rates := summary.PriceAtPublication.Rates
	if change := summary.PriceAtPublication.NextChange; change != nil {
		if when, err := time.Parse(time.RFC3339Nano, change.At); err == nil && !at.Before(when) {
			rates = change.Rates
		}
	}
	var writes []rateInEffect
	for _, rate := range rates {
		if rate.Amount == nil || !validPrice(*rate.Amount) || !strings.EqualFold(rate.Currency, "USD") || rate.Unit == nil ||
			rate.Unit.Name != "token" || rate.Unit.Quantity == nil || *rate.Unit.Quantity != 1e6 {
			continue
		}
		keyed := rate.LifetimeS != nil || rate.LifetimeValue != nil
		switch {
		case rate.Meter == "text.cache_write":
			writes = append(writes, rate)
		case keyed:
		case rate.Meter == "text.input" && price.Input == nil:
			price.Input = copyFloat(rate.Amount)
		case rate.Meter == "text.output" && price.Output == nil:
			price.Output = copyFloat(rate.Amount)
		case rate.Meter == "text.cache_read" && price.CacheRead == nil:
			price.CacheRead = copyFloat(rate.Amount)
		}
	}
	var shortest *rateInEffect
	for i := range writes {
		write := &writes[i]
		switch {
		case write.LifetimeS == nil && write.LifetimeValue == nil:
			if price.CacheWrite == nil {
				price.CacheWrite = copyFloat(write.Amount)
			}
		case write.LifetimeS != nil:
			switch {
			case *write.LifetimeS == 3600 && price.CacheWrite1h == nil:
				price.CacheWrite1h = copyFloat(write.Amount)
			case *write.LifetimeS == 1800 && price.CacheWrite30m == nil:
				price.CacheWrite30m = copyFloat(write.Amount)
			case *write.LifetimeS == 43200 && price.CacheWrite12h == nil:
				price.CacheWrite12h = copyFloat(write.Amount)
			case *write.LifetimeS == 300 && price.CacheWrite5m == nil:
				price.CacheWrite5m = copyFloat(write.Amount)
			}
			if shortest == nil || *write.LifetimeS < *shortest.LifetimeS {
				shortest = write
			}
		}
	}
	unkeyed := price.CacheWrite
	if price.CacheWrite == nil && shortest != nil {
		price.CacheWrite = copyFloat(shortest.Amount)
	}
	for _, keyedRate := range []**float64{&price.CacheWrite1h, &price.CacheWrite30m, &price.CacheWrite12h, &price.CacheWrite5m} {
		if *keyedRate == nil && unkeyed != nil {
			*keyedRate = copyFloat(unkeyed)
		}
	}
	return price, true
}

// ExpectedEntry is contract 2's `expected` of an account row: the entry the gateway expects, written as a string, or
// null where Ref is empty.
type ExpectedEntry struct{ Ref string }

// MarshalJSON writes the ref, or null.
func (e ExpectedEntry) MarshalJSON() ([]byte, error) {
	if e.Ref == "" {
		return []byte("null"), nil
	}
	return json.Marshal(e.Ref)
}

// EntriesContract is the contract number of GET /v1/models?include=entries (prices-and-cache.md 5.2): the entries an
// account's answers named and the one it is expected to answer as, what the gateway adds, and no value.
const EntriesContract = 2
