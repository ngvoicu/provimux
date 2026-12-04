package savings

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/MoeForge/moego/json"
)

// maxRows is the row limit of a day (01-recording.md section 5, "The row limit"). Rows with model and
// key ~other come on top of it, one per kind, provider and host.
const maxRows = 2000

// Store keys (01-recording.md section 5, "Keys").
const (
	keyPrefix = "provimux:savings:v1:"
	metaKey   = keyPrefix + "meta"
)

func dayKey(day string) string { return keyPrefix + "day:" + day }

// rowKey is what makes a row unique in a day: kind, provider, host, model, client key id, the providers.dev entry
// its answers named ("" where they named none) and the price period they were answered in (periodOf).
type rowKey struct{ k, p, h, m, c, e, pp string }

func (k rowKey) folded() bool { return k.m == otherValue }

// row is one row of a day: its counters and the price it was first valued with.
type row struct {
	settled *accumulator
	regime  *receiptRegime
	pm, pmm string
	n       counters
}

// dayValue is the stored value of one day: schemas/day.schema.json.
type dayValue struct {
	V         int               `json:"v"`
	Day       string            `json:"day"`
	TZ        string            `json:"tz"`
	UTCOffset int               `json:"utc_offset"`
	Folded    bool              `json:"folded,omitempty"`
	Keys      map[string]string `json:"keys"`
	Prices    map[string]price  `json:"prices"`
	// PeriodPrices are the prices of an entry in a price period other than "" (priceID): the entry and the period
	// each in its own field. Absent where the day has none.
	PeriodPrices []storedPeriodPrice `json:"period_prices,omitempty"`
	Rows         []storedRow         `json:"rows"`
	// Requested counts requests by the model name the client sent (only-virtual-models round 2); absent on
	// days written before it.
	Requested []storedRequested `json:"requested,omitempty"`
}

type storedPeriodPrice struct {
	E     string `json:"e"`
	PP    string `json:"pp"`
	Price price  `json:"price"`
}

type storedRow struct {
	K   string   `json:"k"`
	P   string   `json:"p"`
	H   string   `json:"h,omitempty"`
	M   string   `json:"m"`
	C   string   `json:"c,omitempty"`
	E   string   `json:"e,omitempty"`  // the entry the row's answers named
	PP  string   `json:"pp,omitempty"` // the price period they were answered in; absent before the entry's first change
	Pm  string   `json:"pm,omitempty"`
	Pmm string   `json:"pmm,omitempty"`
	N   counters `json:"n"`
}

// dayRows is a day's content as the store holds it (or will, once written).
type dayRows struct {
	tz      string
	offset  int
	folded  bool
	keys    map[string]string
	prices  map[priceID]price
	rows    map[rowKey]*row
	regular int // rows that are not folded
	asked   map[string]*counters
}

func newDayRows(tz string, offset int) *dayRows {
	return &dayRows{tz: tz, offset: offset, keys: map[string]string{}, prices: map[priceID]price{}, rows: map[rowKey]*row{}, asked: map[string]*counters{}}
}

// sortedKeys orders rows by kind, provider, host, model and key, so a value encodes the same bytes
// for the same totals.
func (d *dayRows) sortedKeys() []rowKey {
	keys := slices.Collect(maps.Keys(d.rows))
	slices.SortFunc(keys, compareRowKeys)
	return keys
}

func compareRowKeys(a, b rowKey) int {
	return cmp.Or(cmp.Compare(a.k, b.k), cmp.Compare(a.p, b.p), cmp.Compare(a.h, b.h), cmp.Compare(a.m, b.m), cmp.Compare(a.c, b.c),
		cmp.Compare(a.e, b.e), cmp.Compare(a.pp, b.pp))
}

func (d *dayRows) encode(day string) ([]byte, error) {
	value := dayValue{V: 1, Day: day, TZ: d.tz, UTCOffset: d.offset, Folded: d.folded, Keys: d.keys, Prices: map[string]price{},
		Rows: make([]storedRow, 0, len(d.rows))}
	if value.Keys == nil {
		value.Keys = map[string]string{}
	}
	for _, id := range slices.SortedFunc(maps.Keys(d.prices), func(a, b priceID) int { return cmp.Or(cmp.Compare(a.e, b.e), cmp.Compare(a.pp, b.pp)) }) {
		if id.pp == "" {
			value.Prices[id.e] = d.prices[id]
		} else {
			value.PeriodPrices = append(value.PeriodPrices, storedPeriodPrice{E: id.e, PP: id.pp, Price: d.prices[id]})
		}
	}
	for _, k := range d.sortedKeys() {
		r := d.rows[k]
		value.Rows = append(value.Rows, storedRow{K: k.k, P: k.p, H: k.h, M: k.m, C: k.c, E: k.e, PP: k.pp, Pm: r.pm, Pmm: r.pmm, N: r.n})
	}
	value.Requested = d.storedRequested()
	return json.Marshal(value)
}

// decodeDay reads a stored day. Properties it does not know are ignored; an absent counter is 0.
func decodeDay(data []byte) (*dayRows, error) {
	var value dayValue
	if errDecode := json.Unmarshal(data, &value); errDecode != nil {
		return nil, errDecode
	}
	if value.V != 1 {
		return nil, fmt.Errorf("unknown version %d", value.V)
	}
	d := newDayRows(value.TZ, value.UTCOffset)
	d.folded = value.Folded
	maps.Copy(d.keys, value.Keys)
	for e, p := range value.Prices {
		d.prices[priceID{e: e}] = p
	}
	for _, stored := range value.PeriodPrices {
		d.prices[priceID{e: stored.E, pp: stored.PP}] = stored.Price
	}
	for _, stored := range value.Rows {
		k := rowKey{k: stored.K, p: stored.P, h: stored.H, m: stored.M, c: stored.C, e: stored.E, pp: stored.PP}
		if existing, ok := d.rows[k]; ok {
			existing.n.add(stored.N)
			continue
		}
		d.rows[k] = &row{pm: stored.Pm, pmm: stored.Pmm, n: stored.N}
		if !k.folded() {
			d.regular++
		}
	}
	d.mergeAsked(requestedOf(value.Requested))
	return d, nil
}

// pendingKey is a combination recorded since the last write: kind, provider, host, model and the
// client key itself, because its id needs the stored secret (01-recording.md section 7).
type pendingKey struct {
	k, p, h, m, key, e, pp string
	folded                 bool // over the row limit: goes to model and key ~other
}

func comparePendingKeys(a, b pendingKey) int {
	return cmp.Or(cmp.Compare(a.k, b.k), cmp.Compare(a.p, b.p), cmp.Compare(a.h, b.h), cmp.Compare(a.m, b.m),
		cmp.Compare(a.key, b.key), cmp.Compare(a.e, b.e), cmp.Compare(a.pp, b.pp), boolCompare(a.folded, b.folded))
}

func boolCompare(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

// deltaDay is what a day received since its last successful write: counters per combination, the
// client key itself kept until the write (01-recording.md section 7). Never what the store holds.
type deltaDay struct {
	rows    map[pendingKey]*counters
	regular int // combinations that are not folded
	asked   map[string]*counters
	// prices is the price of each entry and period decided when its first answer of these deltas was recorded (nil:
	// none: no summary held then, or no price for it). A new row takes its price from here, and from nowhere else.
	prices map[priceID]*price
}

func newDeltaDay() *deltaDay {
	return &deltaDay{rows: map[pendingKey]*counters{}, asked: map[string]*counters{}, prices: map[priceID]*price{}}
}

// add adds n to a combination. A combination already present takes no new slot; beyond maxRows
// combinations a new one joins its kind, provider and host's folded delta. This bounds memory only:
// against the stored rows the limit is applied when the deltas meet them (mergePending), where a
// repeat of a stored row never takes a slot. So a delta is folded here only when one day sees more
// than maxRows distinct combinations between two successful writes (or ever, with the store off).
func (d *deltaDay) add(pk pendingKey, n counters) {
	if c, ok := d.rows[pk]; ok {
		c.add(n)
		return
	}
	if !pk.folded && d.regular >= maxRows {
		pk = pendingKey{k: pk.k, p: pk.p, h: pk.h, folded: true}
		if c, ok := d.rows[pk]; ok {
			c.add(n)
			return
		}
	}
	if !pk.folded {
		d.regular++
	}
	c := n
	d.rows[pk] = &c
}

// addAll adds every delta of other, by the same rule.
func (d *deltaDay) addAll(other *deltaDay) {
	for _, pk := range slices.SortedFunc(maps.Keys(other.rows), comparePendingKeys) {
		d.add(pk, *other.rows[pk])
	}
	for _, name := range slices.Sorted(maps.Keys(other.asked)) {
		d.addAsked(name, *other.asked[name])
	}
	for id, p := range other.prices {
		if _, decided := d.prices[id]; !decided {
			d.prices[id] = p // the earlier deltas decided first
		}
	}
}

// mergePending adds deltas to the rows by key id (01-recording.md section 5). A repeat of a row takes
// no slot; a new combination beyond the row limit goes to the ~other row of its kind, provider and
// host. A row the deltas create takes the price decided when its first answer was recorded, and the day that price
// unless it already has one for that entry and period; a row the day already had keeps what it has, priced or not
// (02-prices.md section 5).
func (d *dayRows) mergePending(delta *deltaDay, secret []byte) {
	pending := delta.rows
	keys := slices.Collect(maps.Keys(pending))
	slices.SortFunc(keys, comparePendingKeys)
	for _, pk := range keys {
		k := rowKey{k: pk.k, p: pk.p, h: pk.h, m: pk.m, e: pk.e, pp: pk.pp}
		if pk.folded {
			k.m, k.c, k.e, k.pp = otherValue, otherValue, "", ""
		} else if pk.key != "" {
			k.c = keyID(secret, pk.key)
		}
		if _, ok := d.rows[k]; !ok && !k.folded() && d.regular >= maxRows {
			k.m, k.c, k.e, k.pp = otherValue, otherValue, "", ""
		}
		// A key's id and tail are kept only for a row that refers to them, after the fold decision.
		if k.folded() {
			d.folded = true
		} else if k.c != "" {
			d.keys[k.c] = keyTail(pk.key)
		}
		r, ok := d.rows[k]
		if !ok {
			r = &row{}
			d.rows[k] = r
			if !k.folded() {
				d.regular++
				if p := delta.prices[priceID{e: k.e, pp: k.pp}]; p != nil && k.e != "" {
					r.pm, r.pmm = k.e, matchEntry
					if id := (priceID{e: k.e, pp: k.pp}); !has(d.prices, id) {
						d.prices[id] = *p
					}
				}
			}
		}
		r.n.add(*pending[pk])
	}
}

func has[K comparable, V any](m map[K]V, k K) bool {
	_, ok := m[k]
	return ok
}
