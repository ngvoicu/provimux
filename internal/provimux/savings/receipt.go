package savings

import (
	"math"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

const receiptPrefix = "provimux:savings:v2:receipt:"

type receipt struct {
	V            int     `json:"v"`
	ID           string  `json:"id"`
	RequestID    string  `json:"request_id"`
	AttemptID    *string `json:"attempt_id"`
	Day          string  `json:"day"`
	TZ           string  `json:"tz"`
	UTCOffset    int     `json:"utc_offset"`
	DispatchedAt string  `json:"dispatched_at"`
	Outcome      string  `json:"outcome"`
	Primary      bool    `json:"primary"`

	Kind           string       `json:"kind"`
	Provider       string       `json:"provider"`
	Host           string       `json:"host"`
	Model          string       `json:"model"`
	RequestedModel string       `json:"requested_model"`
	KeyID          string       `json:"key_id"`
	KeyTail        string       `json:"key_tail"`
	Entry          readings.Ref `json:"entry"`
	Account        string       `json:"account"`

	Snapshot       *readings.Snapshot        `json:"snapshot"`
	Facts          readings.Facts            `json:"facts"`
	Attempt        *readings.AnsweredAttempt `json:"attempt"`
	Counts         receiptCounts             `json:"counts"`
	Billing        *string                   `json:"billing"`
	Basis          string                    `json:"basis"`
	Reference      *receiptReference         `json:"reference"`
	Stamp          *receiptStamp             `json:"stamp"`
	Rates          *UnitRates                `json:"rates"`
	Amounts        receiptAmounts            `json:"amounts"`
	UnknownReasons []string                  `json:"unknown_reasons"`
	Reported       receiptReported           `json:"reported"`
}

type receiptCounts struct {
	usage.TokenBreakdown
	ReportedCacheCreationTokens *int64            `json:"reported_cache_creation_tokens"`
	WriteTokens                 map[string]*int64 `json:"write_tokens"`
}

type receiptReported struct {
	ChargeNanodollars   *int64 `json:"charge_nanodollars"`
	UpstreamNanodollars *int64 `json:"byok_upstream_nanodollars"`
}

// UnitRates stores the text rates selected for this input and the observed write partitions.
type UnitRates struct {
	Input      *float64            `json:"input"`
	Output     *float64            `json:"output"`
	CacheRead  *float64            `json:"cache_read"`
	CacheWrite map[string]*float64 `json:"cache_write"`
}

// receiptStamp is where the reading's price is from and the day it was read, as the receipt keeps them: both keys
// always present, null where the reading states none.
type receiptStamp struct {
	Source *string `json:"source"`
	Date   *string `json:"date"`
}

type receiptReference struct {
	Ref    *readings.Ref `json:"ref"`
	Status string        `json:"status"`
	Reason *string       `json:"reason"`
	Rates  *UnitRates    `json:"rates"`
}

type receiptAmounts struct {
	Listed          *textAmounts  `json:"listed"`
	Charged         *textAmounts  `json:"charged"`
	Reference       *textAmounts  `json:"reference"`
	Native          []nativeValue `json:"native,omitempty"`
	ReferenceNative []nativeValue `json:"reference_native,omitempty"`
}

type textAmounts struct {
	Input        *float64 `json:"input_usd"`
	Output       *float64 `json:"output_usd"`
	Read         *float64 `json:"read_usd"`
	Write        *float64 `json:"write_usd"`
	Total        *float64 `json:"total_usd"`
	WithoutCache *float64 `json:"without_cache_usd"`
	Savings      *float64 `json:"saved_by_caching_usd"`
}

func makeReceipt(answer executor.ProvimuxSettledUsage) receipt {
	rec := answer.Record
	detail := rec.Detail
	b := detail.TokenBreakdown
	at := readings.Instant(formatTime(answer.At))
	r := receipt{
		V: 2, ID: rec.RequestID, RequestID: answer.RequestID, Day: answer.Day, TZ: answer.TZ,
		UTCOffset: answer.UTCOffset, DispatchedAt: string(at), Outcome: "additional", Primary: answer.Primary,
		Kind: kindOf(answer.Kind), Provider: cut(answer.Provider, 64), Model: cutKeepingCase(answer.Model, 128),
		Host: cut(answer.Host, 253), RequestedModel: requestedName(rec), Account: answer.Account, Entry: answer.Entry,
		Facts: answer.Facts, Basis: "unknown", UnknownReasons: []string{},
		Counts: receiptCounts{TokenBreakdown: b, ReportedCacheCreationTokens: detail.ReportedCacheCreationTokens},
	}
	if answer.AttemptID != "" {
		r.AttemptID = &answer.AttemptID
	}
	if answer.Model == "" || !answer.Primary {
		r.Model = cutKeepingCase(rec.Model, 128)
	}
	if answer.Provider == "" {
		r.Provider = cut(rec.Provider, 64)
	}
	if r.Kind == "unknown" {
		r.Kind = kindOf(rec.AuthType)
	}
	if r.Kind == "apikey" && answer.Host == "" {
		r.Host = hostOf(rec.BaseURL)
	}
	if answer.Primary {
		r.Outcome = "failed"
		if answer.Confirmed {
			r.Outcome = "success"
		}
	}
	r.Reported = reportedAmounts(detail.CostDetails)
	if answer.Catalog != nil {
		r.Snapshot = new(answer.Catalog.Snapshot())
	}
	r.Facts.At = &at
	if r.Entry != "" {
		r.Facts.ServiceTier = knownTier(rec.ResponseServiceTier, detail.ResponseServiceTier, rec.EffectiveServiceTier)
		if region := knownRegion(detail.InferenceGeo); region != nil {
			r.Facts.Region = region
		}
	}

	write := map[string]*int64{"*": &b.Input.CacheWriteTokens}
	claude := r.Provider == "claude" || r.Facts.API != nil && *r.Facts.API == "messages"
	if claude {
		var split *readings.WriteTokens
		if detail.CacheCreation5mTokens != nil || detail.CacheCreation1hTokens != nil {
			split = &readings.WriteTokens{Five: detail.CacheCreation5mTokens, Hour: detail.CacheCreation1hTokens}
		}
		split = readings.ResolveClaudeWriteTokens(answer.BlockTTLs, split, detail.ReportedCacheCreationTokens)
		write = nil
		if split != nil {
			write = map[string]*int64{"5m": split.Five, "1h": split.Hour}
			if completeSplit(write, detail.ReportedCacheCreationTokens) {
				total := *split.Five + *split.Hour
				r.Counts.Input.CacheWriteTokens = total
				r.Counts.Input.TotalTokens = b.Input.UncachedTokens + b.Input.CacheReadTokens + total
				r.Counts.TotalTokens = r.Counts.Input.TotalTokens + b.Output.TotalTokens + b.UnclassifiedTokens
			}
		}
		if r.Entry != "" && answer.Account != "" {
			ref := r.Entry
			r.Attempt = &readings.AnsweredAttempt{GatewayProtocol: 3, AttemptKey: readings.AttemptKey{
				RequestID: r.RequestID, AttemptID: answer.AttemptID, Account: r.Account, Entry: &ref,
			}, API: r.Facts.API, BillingMode: r.Facts.BillingMode, BlockTTLs: answer.BlockTTLs, WriteTokens: split}
		}
	} else if detail.CacheCreation30mTokens != nil || detail.CacheCreation12hTokens != nil {
		write = map[string]*int64{"30m": detail.CacheCreation30mTokens, "12h": detail.CacheCreation12hTokens}
		if deref(write["30m"])+deref(write["12h"]) <= b.Input.CacheWriteTokens {
			write["*"] = new(b.Input.CacheWriteTokens - deref(write["30m"]) - deref(write["12h"]))
		}
	}
	r.Counts.WriteTokens = write

	writeKnown := !claude || completeSplit(write, detail.ReportedCacheCreationTokens)
	wholeKnown := b.Valid() && b.Quality == usage.TokenAccountingQualityComplete
	if wholeKnown && (!claude || detail.ReportedCacheCreationTokens != nil || writeKnown || answer.BlockTTLs != nil && len(answer.BlockTTLs) == 0) {
		r.Facts.InputTokens = &r.Counts.Input.TotalTokens
	}
	if !wholeKnown {
		r.UnknownReasons = append(r.UnknownReasons, "ambiguous_token_breakdown")
	}
	if !writeKnown {
		r.UnknownReasons = append(r.UnknownReasons, "unknown_write_partition")
	}
	if r.Entry == "" {
		r.UnknownReasons = append(r.UnknownReasons, "no_entry")
		return r
	}
	if r.Snapshot == nil {
		r.UnknownReasons = append(r.UnknownReasons, "prices_not_held")
		return r
	}
	reading, ok := answer.Catalog.Lookup(r.Entry)
	if !ok {
		r.UnknownReasons = append(r.UnknownReasons, "no_reading")
		return r
	}
	textKnown := wholeKnown && !hasNonTextTokens(detail)
	if !textKnown && wholeKnown {
		r.UnknownReasons = append(r.UnknownReasons, "unclassified_text_partition")
	}
	r.price(reading, writeKnown, textKnown, detail)
	return r
}

func (r *receipt) price(reading *readings.Reading, writeKnown, wholeKnown bool, detail usage.Detail) {
	r.Stamp = &receiptStamp{Source: reading.Price.Source, Date: reading.Price.Date}
	result := readings.Evaluate(reading, r.Facts, r.Snapshot.GeneratedAt, "", false)
	r.Billing = result.Billing
	r.Rates = selectRates(reading, r.Facts, r.Snapshot.GeneratedAt, r.Counts.WriteTokens)
	r.Amounts.Native = selectNative(reading.Price.Rates, r.Facts, r.Snapshot.GeneratedAt, detail)
	r.Basis = "listed"
	r.Amounts.Listed = valueText(r.Counts, r.Facts.InputTokens, r.Rates, writeKnown, wholeKnown)
	if r.Amounts.Listed.Total == nil {
		r.UnknownReasons = append(r.UnknownReasons, "no_complete_listed_price")
	}
	switch {
	case r.Facts.BillingMode != nil && *r.Facts.BillingMode == "included" || result.Billing != nil && *result.Billing == "included" && r.Facts.BillingMode != nil:
		r.Basis = "included"
		zero := new(float64)
		r.Amounts.Charged = &textAmounts{Input: zero, Output: zero, Read: zero, Write: zero, Total: zero}
	case result.Billing != nil && *result.Billing == "per_use":
		r.Basis = "per_use"
		r.Amounts.Charged = r.Amounts.Listed
	default:
		r.UnknownReasons = append(r.UnknownReasons, "unknown_billing_mode")
	}
	if ref := result.Reference; ref != nil {
		r.Reference = &receiptReference{Ref: ref.Ref, Status: ref.Status, Reason: ref.Reason}
		if ref.Status == "known" {
			rates := r.Rates
			referenceRates := reading.Price.Rates
			if ref.OwnRates() {
				referenceRates = ref.Rates
				comparison := *reading
				comparison.Price.Rates = ref.Rates
				rates = selectRates(&comparison, r.Facts, r.Snapshot.GeneratedAt, r.Counts.WriteTokens)
			}
			r.Amounts.ReferenceNative = selectNative(referenceRates, r.Facts, r.Snapshot.GeneratedAt, detail)
			r.Reference.Rates = rates
			r.Amounts.Reference = valueText(r.Counts, r.Facts.InputTokens, rates, writeKnown, wholeKnown)
		} else {
			r.UnknownReasons = append(r.UnknownReasons, "unknown_reference")
		}
	}
}

func selectRates(reading *readings.Reading, f readings.Facts, generated readings.Instant, write map[string]*int64) *UnitRates {
	result := readings.Evaluate(reading, f, generated, "", false)
	rates := &UnitRates{Input: result.Price[0], Output: result.Price[1], CacheRead: result.Price[2], CacheWrite: map[string]*float64{}}
	for key, n := range write {
		if n != nil && *n == 0 {
			continue
		}
		if key == "*" {
			rates.CacheWrite[key] = result.Price[3]
			continue
		}
		bucket := f
		bucket.CacheHint = &key
		rates.CacheWrite[key] = readings.Evaluate(reading, bucket, generated, "", false).Price[3]
	}
	return rates
}

func completeSplit(write map[string]*int64, total *int64) bool {
	a, b := write["5m"], write["1h"]
	return a != nil && b != nil && *a >= 0 && *b >= 0 && *a <= math.MaxInt64-*b && (total == nil || *a+*b == *total)
}

func valueText(counts receiptCounts, input *int64, rates *UnitRates, writeKnown, wholeKnown bool) *textAmounts {
	amount := &textAmounts{}
	if !wholeKnown {
		return amount
	}
	amount.Input = textCost(&counts.Input.UncachedTokens, rates.Input)
	amount.Read = textCost(&counts.Input.CacheReadTokens, rates.CacheRead)
	amount.Output = textCost(&counts.Output.TotalTokens, rates.Output)
	var writes []*float64
	for _, bucket := range []string{"*", "5m", "1h", "30m", "12h"} {
		if n, ok := counts.WriteTokens[bucket]; ok {
			writes = append(writes, textCost(n, rates.CacheWrite[bucket]))
		}
	}
	if writeKnown {
		amount.Write = sumText(writes...)
	}
	amount.Total = sumText(amount.Input, amount.Read, amount.Write, amount.Output)
	amount.WithoutCache = sumText(textCost(input, rates.Input), amount.Output)
	if amount.Total != nil && amount.WithoutCache != nil {
		amount.Savings = new(*amount.WithoutCache - *amount.Total)
	}
	return amount
}

func textCost(tokens *int64, rate *float64) *float64 {
	switch {
	case tokens == nil || *tokens < 0:
		return nil
	case *tokens == 0:
		return new(float64)
	case rate == nil:
		return nil
	default:
		value := float64(*tokens) * *rate / 1e6
		if math.IsInf(value, 0) {
			return nil
		}
		return &value
	}
}

func sumText(parts ...*float64) *float64 {
	var amount float64
	for _, part := range parts {
		if part == nil {
			return nil
		}
		amount += *part
	}
	if math.IsInf(amount, 0) {
		return nil
	}
	return &amount
}

func knownTier(values ...string) *string {
	for _, value := range values {
		switch value = strings.ToLower(strings.TrimSpace(value)); value {
		case "auto":
			return nil
		case "default":
			return new("standard")
		case "standard", "priority", "flex", "scale", "fast", "ultrafast":
			return &value
		}
	}
	return nil
}

func knownRegion(value string) *string {
	switch value = strings.ToLower(strings.TrimSpace(value)); value {
	case "us", "eu", "global", "us-only", "regional":
		return &value
	default:
		return nil
	}
}

func reportedAmounts(cost *usage.CostDetails) receiptReported {
	var result receiptReported
	if cost == nil {
		return result
	}
	nanos := func(value *float64) *int64 {
		if value == nil || !(*value >= 0 && *value*1e9 < float64(math.MaxInt64)) {
			return nil
		}
		return new(int64(math.Round(*value * 1e9)))
	}
	result.ChargeNanodollars = nanos(cost.Cost)
	if cost.IsBYOK != nil && *cost.IsBYOK {
		result.UpstreamNanodollars = nanos(cost.UpstreamInferenceCost)
	}
	return result
}
