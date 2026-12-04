package savings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
)

// Valuations reports sums of individually known amounts and the number of
// receipts contributing to each sum. Unknown amounts never contribute zero.
type Valuations struct {
	Listed    valuationSummary `json:"listed"`
	Charged   valuationSummary `json:"charged"`
	Reference valuationSummary `json:"reference"`
}

type amountSummary struct {
	USD           float64 `json:"usd"`
	KnownReceipts int64   `json:"known_receipts"`
}

func (s *amountSummary) add(value *float64) {
	if value != nil {
		s.USD += *value
		s.KnownReceipts++
	}
}

func (s *amountSummary) merge(value amountSummary) {
	s.USD += value.USD
	s.KnownReceipts += value.KnownReceipts
}

type valuationSummary struct {
	Input        amountSummary `json:"input"`
	Output       amountSummary `json:"output"`
	Read         amountSummary `json:"read"`
	Write        amountSummary `json:"write"`
	Total        amountSummary `json:"total"`
	WithoutCache amountSummary `json:"without_cache"`
	Savings      amountSummary `json:"saved_by_caching"`
}

func (s *valuationSummary) add(value *textAmounts) {
	if value == nil {
		return
	}
	s.Input.add(value.Input)
	s.Output.add(value.Output)
	s.Read.add(value.Read)
	s.Write.add(value.Write)
	s.Total.add(value.Total)
	s.WithoutCache.add(value.WithoutCache)
	s.Savings.add(value.Savings)
}

func (s *valuationSummary) merge(value valuationSummary) {
	s.Input.merge(value.Input)
	s.Output.merge(value.Output)
	s.Read.merge(value.Read)
	s.Write.merge(value.Write)
	s.Total.merge(value.Total)
	s.WithoutCache.merge(value.WithoutCache)
	s.Savings.merge(value.Savings)
}

func (s valuationSummary) rounded() valuationSummary {
	for _, amount := range []*amountSummary{&s.Input, &s.Output, &s.Read, &s.Write, &s.Total, &s.WithoutCache, &s.Savings} {
		amount.USD = roundMoney(amount.USD)
	}
	return s
}

func (v Valuations) rounded() Valuations {
	return Valuations{Listed: v.Listed.rounded(), Charged: v.Charged.rounded(), Reference: v.Reference.rounded()}
}

type receiptRegime struct {
	Entry       readings.Ref       `json:"entry"`
	Snapshot    *readings.Snapshot `json:"snapshot"`
	Billing     *string            `json:"billing"`
	BillingMode *string            `json:"billing_mode"`
	Basis       string             `json:"basis"`
	Reference   *receiptReference  `json:"reference"`
	Rates       *UnitRates         `json:"rates"`
	Stamp       *readings.Stamp    `json:"stamp"`
}

func stableRowID(tuple ...any) string {
	data, _ := json.Marshal(tuple)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (d *dayRows) foldReceipt(rec receipt) {
	regime := receiptRegime{
		Entry: rec.Entry, Snapshot: rec.Snapshot, Billing: rec.Billing, BillingMode: rec.Facts.BillingMode, Basis: rec.Basis,
		Reference: rec.Reference, Rates: rec.Rates, Stamp: rec.Stamp,
	}
	group := stableRowID(2, rec.Provider, rec.Model, regime)
	key := rowKey{k: rec.Kind, p: rec.Provider, h: rec.Host, m: rec.Model, c: rec.KeyID, e: string(rec.Entry), pp: group}
	if _, found := d.rows[key]; key.folded() || !found && d.regular >= maxRows {
		key.m, key.c, key.e, key.pp = otherValue, otherValue, "", stableRowID(2, rec.Provider, otherValue)
	}
	if key.folded() {
		d.folded = true
	} else if key.c != "" {
		d.keys[key.c] = rec.KeyTail
	}
	r := d.rows[key]
	if r == nil {
		r = &row{settled: &accumulator{}}
		if !key.folded() {
			r.regime = &regime
			d.regular++
		}
		d.rows[key] = r
	}
	n := countsOfReceipt(rec)
	r.n.add(n)
	r.settled.addReceipt(rec, n)
	if rec.RequestedModel != "" && rec.Primary {
		addAskedTo(d.asked, rec.RequestedModel, askedCounters(n))
	}
}

func countsOfReceipt(rec receipt) counters {
	input, output := rec.Counts.Input, rec.Counts.Output
	n := counters{
		In: input.UncachedTokens, Cr: input.CacheReadTokens, Cw: input.CacheWriteTokens,
		Cw5: deref(rec.Counts.WriteTokens["5m"]), Cw1h: deref(rec.Counts.WriteTokens["1h"]),
		Cw30m: deref(rec.Counts.WriteTokens["30m"]), Cw12h: deref(rec.Counts.WriteTokens["12h"]),
		Out: output.TotalTokens, Rsn: output.ReasoningTokens, Unc: rec.Counts.UnclassifiedTokens,
		Cost: deref(rec.Reported.ChargeNanodollars), Ucost: deref(rec.Reported.UpstreamNanodollars),
	}
	if n.Cw5+n.Cw1h+n.Cw30m+n.Cw12h > n.Cw {
		n.Cw5, n.Cw1h, n.Cw30m, n.Cw12h = 0, 0, 0, 0
	}
	if rec.Primary {
		n.Req = 1
		if rec.Outcome == "failed" {
			n.Fail = 1
		}
	}
	if rec.Reported.ChargeNanodollars != nil || rec.Reported.UpstreamNanodollars != nil {
		n.Costn = 1
	}
	return n
}

func (a *accumulator) addReceipt(rec receipt, n counters) {
	a.valuations.Listed.add(rec.Amounts.Listed)
	a.valuations.Charged.add(rec.Amounts.Charged)
	a.valuations.Reference.add(rec.Amounts.Reference)
	a.receipts++
	if a.reasons == nil {
		a.reasons = map[string]int64{}
	}
	for _, reason := range rec.UnknownReasons {
		a.reasons[reason]++
	}
	comparison := rec.Amounts.Listed
	if rec.Amounts.Reference != nil {
		comparison = rec.Amounts.Reference
	}
	known := comparison != nil && comparison.Total != nil && comparison.WithoutCache != nil
	if known {
		a.add(n, true, *comparison.Total, *comparison.WithoutCache)
	} else {
		a.add(n, false, 0, 0)
	}
}

func (a *accumulator) merge(other *accumulator) {
	a.n.add(other.n)
	a.cost += other.cost
	a.without += other.without
	a.saved += other.saved
	a.priced += other.priced
	a.unpriced += other.unpriced
	a.unpricedTokens += other.unpricedTokens
	a.receipts += other.receipts
	a.valuations.Listed.merge(other.valuations.Listed)
	a.valuations.Charged.merge(other.valuations.Charged)
	a.valuations.Reference.merge(other.valuations.Reference)
	if len(other.reasons) != 0 && a.reasons == nil {
		a.reasons = map[string]int64{}
	}
	for reason, count := range other.reasons {
		a.reasons[reason] += count
	}
}

func (r *recorder) queryReceipts(ctx context.Context, req Request) (*Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.v2
	v.mu.Lock()
	persistent, scope, pending := v.persistent, v.scope, maps.Clone(v.pending)
	gap := v.gaps[scope]
	recording := Recording{Persistent: persistent, PendingReceipts: len(pending), Partial: v.integrity, IntegrityError: v.integrity}
	if persistent {
		recording.RejectedSubmissions = v.rejected
	}
	local := r.opts.now().In(r.location())
	today := civil(local.Year(), local.Month(), local.Day())
	var since string
	var assembled []queryDay
	var from, to time.Time
	if !persistent {
		if !v.configured {
			// Standalone management can configure the Bolt controller directly.
			store, err := r.opts.store()
			persistent = store != nil || err != nil
			recording.Persistent = persistent
		}
		if !persistent {
			for day := range v.memory {
				since = minDay(since, day)
			}
			from, to = resolveRange(req, today, since)
			for _, day := range slices.Sorted(maps.Keys(v.memory)) {
				if day >= from.Format(time.DateOnly) && day <= to.Format(time.DateOnly) {
					assembled = append(assembled, queryDay{day: day, rows: v.memory[day]})
				}
			}
			answer := r.receiptAnswer(req, recording, assembled, local, from, to, since)
			v.mu.Unlock()
			return answer, nil
		}
	}
	v.mu.Unlock()
	maps.DeleteFunc(pending, func(_ string, item *pendingReceipt) bool { return item.scope != scope })
	if gap.From != "" {
		recording.CoverageGap = &gap
	}
	unavailable := func() (*Response, error) {
		recording.Partial = true
		return &Response{Recording: recording}, ErrStoreUnavailable
	}
	store, err := r.opts.store()
	if err != nil || store == nil {
		return unavailable()
	}
	rangeStore, ok := store.(receiptStore)
	if !ok {
		return unavailable()
	}
	_, diskGap, _, err := readGap(ctx, store)
	if err != nil {
		return unavailable()
	}
	gap = gap.with(diskGap)
	if gap.From != "" {
		recording.CoverageGap = &gap
	}
	if raw, found, err := store.KVGet(ctx, integrityErrorKey); err != nil {
		return unavailable()
	} else if found && len(raw) > 0 {
		recording.Partial, recording.IntegrityError = true, true
	}

	if raw, found, err := store.KVGet(ctx, metaKey); err != nil {
		return unavailable()
	} else if found {
		if meta, _, err := decodeMeta(raw); err != nil || meta.V != 1 {
			recording.Partial = true
		}
	}
	for _, prefix := range []string{legacyDayPrefix, receiptPrefix} {
		err := rangeStore.ProvimuxRange(ctx, prefix, "", "", func(suffix string, _ []byte) bool {
			day, _, _ := strings.Cut(suffix, ":")
			if _, err := parseDay(day); err != nil {
				recording.Partial = true
				return true
			}
			since = minDay(since, day)
			return false
		})
		if err != nil {
			return unavailable()
		}
	}
	for _, item := range pending {
		if item.conflicting {
			recording.Partial, recording.IntegrityError = true, true
			continue
		}
		since = minDay(since, item.day)
	}
	from, to = resolveRange(req, today, since)
	low, high := from.Format(time.DateOnly), to.AddDate(0, 0, 1).Format(time.DateOnly)
	legacy := map[string]*dayRows{}
	if err := rangeStore.ProvimuxRange(ctx, legacyDayPrefix, low, high, func(day string, value []byte) bool {
		rows, err := decodeDay(value)
		if _, dateErr := parseDay(day); err != nil || dateErr != nil {
			recording.Partial = true
		} else {
			legacy[day] = rows
		}
		return true
	}); err != nil {
		return unavailable()
	}
	days := map[string]*dayRows{}
	fold := func(rec receipt) {
		rows := days[rec.Day]
		if rows == nil {
			rows = newDayRows(rec.TZ, rec.UTCOffset)
			days[rec.Day] = rows
		}
		rows.foldReceipt(rec)
	}
	seen := map[string][sha256.Size]byte{}
	if err := rangeStore.ProvimuxRange(ctx, receiptPrefix, low, high, func(suffix string, value []byte) bool {
		var rec receipt
		day, id, valid := strings.Cut(suffix, ":")
		if _, dayErr := parseDay(day); !valid || dayErr != nil || json.Unmarshal(value, &rec) != nil ||
			rec.V != 2 || rec.Day != day || rec.ID != id {
			recording.Partial = true
			return true
		}
		sum := sha256.Sum256(value)
		if prev, dup := seen[rec.ID]; dup {
			if prev != sum {
				recording.Partial, recording.IntegrityError = true, true
			}
			return true
		}
		seen[rec.ID] = sum
		if item := pending[rec.ID]; item != nil {
			if item.conflicting || !bytes.Equal(value, item.data) {
				recording.Partial, recording.IntegrityError = true, true
				if !item.conflicting {
					r.markPendingConflicting(rec.ID, item.data)
				}
			}
			delete(pending, rec.ID)
		}
		since = minDay(since, rec.Day)
		fold(rec)
		return true
	}); err != nil {
		return unavailable()
	}
	for _, id := range slices.Sorted(maps.Keys(pending)) {
		item := pending[id]
		if item.conflicting {
			recording.Partial, recording.IntegrityError = true, true
			continue
		}
		if item.day >= low && item.day < high {
			if rawAnchor, found, err := store.KVGet(ctx, receiptIDPrefix+id); err != nil {
				return unavailable()
			} else if found {
				var anchor receiptIDAnchor
				if json.Unmarshal(rawAnchor, &anchor) != nil || anchor.Day == "" || anchor.SHA256 == "" {
					recording.Partial, recording.IntegrityError = true, true
					r.markPendingConflicting(id, item.data)
					continue
				}
				if _, dayErr := parseDay(anchor.Day); dayErr != nil || anchor.Day != item.day || anchor.SHA256 != receiptPayloadSHA256(item.data) {
					recording.Partial, recording.IntegrityError = true, true
					r.markPendingConflicting(id, item.data)
					continue
				}
			}
			var rec receipt
			if json.Unmarshal(item.data, &rec) == nil {
				fold(rec)
			}
		}
	}
	for day, rows := range legacy {
		assembled = append(assembled, queryDay{day: day, rows: rows})
	}
	for day, rows := range days {
		assembled = append(assembled, queryDay{day: day, rows: rows})
	}
	slices.SortStableFunc(assembled, func(a, b queryDay) int { return strings.Compare(a.day, b.day) })
	recording.Partial = recording.Partial || (gap.From != "" && gap.From < high && gap.To >= low)
	return r.receiptAnswer(req, recording, assembled, local, from, to, since), nil
}

func (r *recorder) receiptAnswer(req Request, recording Recording, days []queryDay, local, from, to time.Time, since string) *Response {
	answer := build(req, days, true)
	if req.IncludeRequested {
		answer.RequestedModels = requestedModelsOf(days)
	}
	answer.ObservedAt = formatTime(local)
	answer.Timezone = r.location().String()
	_, answer.UTCOffsetSeconds = local.Zone()
	answer.Today = local.Format(time.DateOnly)
	answer.Range = Range{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly)}
	if req.Period != "" {
		answer.Range.Period = &req.Period
	}
	recording.FoldedDays = answer.Recording.FoldedDays
	if since != "" {
		recording.Since = &since
	}
	if !r.lastSavedAt.IsZero() {
		recording.SavedAt = new(formatTime(r.lastSavedAt))
	}
	answer.Recording = recording
	answer.Prices = Prices{Currency: "USD", Rates: "conditional", ProvidersDev: ProvidersDevSource{URL: providersDevURL}}
	return answer
}
