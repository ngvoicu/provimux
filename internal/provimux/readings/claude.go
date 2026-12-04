package readings

import (
	"math"
	"strings"

	"github.com/MoeForge/moego/json"
)

type TTL string

const (
	FiveMinutes TTL = "5m"
	OneHour     TTL = "1h"
)

func (ttl TTL) valid() bool { return ttl == FiveMinutes || ttl == OneHour }

type Additions struct {
	Retention *TTL `json:"cache.retention,omitempty"`
}

// AccountForecast is the closed protocol-3 per-account forecast DTO carried on
// negotiated GET /v1/models responses. Every required field is emitted even
// when null.
type AccountForecast struct {
	GatewayProtocol int        `json:"gateway_protocol"`
	Account         string     `json:"account"`
	Model           string     `json:"model"`
	Answered        []Ref      `json:"answered"`
	Expected        *Ref       `json:"expected"`
	Adds            *Additions `json:"adds"`
	BillingMode     *string    `json:"billing_mode"`
}

type ForecastBlock struct {
	TTL           *TTL    `json:"ttl"`
	Preserved     bool    `json:"preserved"`
	Eligible      *bool   `json:"eligible"`
	ClientDefault *string `json:"client_default"`
}

// ForecastClaudeBlock predicts a cache hint for a single preserved block.
func ForecastClaudeBlock(adds *Additions, block ForecastBlock) (hint *string, unknownRewrite bool) {
	if block.TTL != nil && block.TTL.valid() && block.Preserved {
		return new(string(*block.TTL)), false
	}
	if !block.Preserved || adds == nil {
		return nil, true
	}
	if adds.Retention != nil {
		if block.Eligible == nil || !adds.Retention.valid() {
			return nil, true
		}
		if *block.Eligible {
			return new(string(*adds.Retention)), false
		}
	}
	if block.ClientDefault != nil {
		return block.ClientDefault, false
	}
	return new("none"), false
}

type WriteTokens struct {
	Five *int64 `json:"5m"`
	Hour *int64 `json:"1h"`
}

type AttemptKey struct {
	RequestID string `json:"request_id"`
	AttemptID string `json:"attempt_id"`
	Account   string `json:"account"`
	Entry     *Ref   `json:"entry"`
}

type AnsweredAttempt struct {
	AttemptKey
	GatewayProtocol int          `json:"gateway_protocol"`
	API             *string      `json:"api"`
	BillingMode     *string      `json:"billing_mode"`
	BlockTTLs       []*TTL       `json:"block_ttls"`
	WriteTokens     *WriteTokens `json:"write_tokens"`
}

// CaptureBlockTTLs observes only the cache marker slots on a final Messages body.
func CaptureBlockTTLs(body json.RawMessage) []*TTL {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil || root == nil {
		return nil
	}
	ttls := []*TTL{}
	observe := func(slot any) {
		object, _ := slot.(map[string]any)
		value, exists := object["cache_control"]
		if !exists {
			return
		}
		var ttl *TTL
		if marker, ok := value.(map[string]any); ok && marker["type"] == "ephemeral" {
			value, set := marker["ttl"]
			if !set {
				ttl = new(FiveMinutes)
			} else if text, ok := value.(string); ok && TTL(text).valid() {
				ttl = new(TTL(text))
			}
		}
		ttls = append(ttls, ttl)
	}
	items := func(value any) []any {
		list, _ := value.([]any)
		return list
	}
	observe(root)
	for _, slot := range items(root["tools"]) {
		observe(slot)
	}
	for _, slot := range items(root["system"]) {
		observe(slot)
	}
	for _, value := range items(root["messages"]) {
		message, _ := value.(map[string]any)
		for _, slot := range items(message["content"]) {
			observe(slot)
		}
	}
	return ttls
}

// ClaudeBillingMode uses only affirmative status on an attributed answer.
func ClaudeBillingMode(status, overage string, attributed bool) *string {
	accepted := func(s string) bool { return s == "allowed" || s == "allowed_warning" }
	status = strings.ToLower(strings.TrimSpace(status))
	overage = strings.ToLower(strings.TrimSpace(overage))
	switch {
	case attributed && accepted(status):
		return new("included")
	case attributed && status == "rejected" && accepted(overage):
		return new("usage_credits")
	default:
		return nil
	}
}

type ClaudeWrite struct {
	SettledMode *string      `json:"settled_mode"`
	Billing     *string      `json:"billing"`
	BlockTTLs   []*TTL       `json:"block_ttls"`
	WriteTokens *WriteTokens `json:"write_tokens"`
	WriteUSD    *float64     `json:"write_usd"`
}

// SettleClaudeWrite values reported cache creation buckets for the answering
// attempt. A single observed TTL can also identify the bucket of an unsplit total.
func SettleClaudeWrite(r *Reading, f Facts, generatedAt Instant, answer AttemptKey, receipt AnsweredAttempt, total *int64) ClaudeWrite {
	if r == nil || receipt.GatewayProtocol != 3 || answer.RequestID == "" || answer.AttemptID == "" || answer.Account == "" ||
		answer.RequestID != receipt.RequestID || answer.AttemptID != receipt.AttemptID || answer.Account != receipt.Account ||
		answer.Entry == nil || receipt.Entry == nil || *answer.Entry != *receipt.Entry || *receipt.Entry != Ref(r.Provider+"/"+r.Model) {
		return ClaudeWrite{}
	}
	f.API, f.BillingMode = receipt.API, receipt.BillingMode
	result := ClaudeWrite{
		SettledMode: receipt.BillingMode, Billing: Select(r.Pricing.Billing, f),
		BlockTTLs: receipt.BlockTTLs, WriteTokens: receipt.WriteTokens,
	}
	if total != nil && (*total < 0 || *total > maxSafeInteger) {
		return result
	}
	result.WriteTokens = ResolveClaudeWriteTokens(receipt.BlockTTLs, receipt.WriteTokens, total)
	if result.WriteTokens == nil {
		return result
	}
	counts := *result.WriteTokens
	if !validCount(counts.Five) || !validCount(counts.Hour) || total != nil && *counts.Five+*counts.Hour != *total {
		return result
	}
	var usd float64
	for _, bucket := range []struct {
		ttl   TTL
		count int64
	}{{FiveMinutes, *counts.Five}, {OneHour, *counts.Hour}} {
		if bucket.count == 0 {
			continue
		}
		f.CacheHint = new(string(bucket.ttl))
		rate := Evaluate(r, f, generatedAt, "", false).Price[3]
		if rate == nil {
			return result
		}
		usd += float64(bucket.count) * *rate / 1_000_000
	}
	if !math.IsInf(usd, 0) {
		result.WriteUSD = &usd
	}
	return result
}

// ResolveClaudeWriteTokens preserves reported buckets and partitions a known total
// only when every observed marker identifies the same retention.
func ResolveClaudeWriteTokens(ttls []*TTL, split *WriteTokens, total *int64) *WriteTokens {
	counts := WriteTokens{}
	if split != nil {
		counts = *split
	}
	if total != nil {
		switch singleTTL(ttls) {
		case FiveMinutes:
			if consistent(counts.Five, *total) && consistent(counts.Hour, 0) {
				counts = WriteTokens{Five: total, Hour: new(int64(0))}
				return &counts
			}
		case OneHour:
			if consistent(counts.Hour, *total) && consistent(counts.Five, 0) {
				counts = WriteTokens{Five: new(int64(0)), Hour: total}
				return &counts
			}
		}
	}
	return split
}

func consistent(reported *int64, inferred int64) bool {
	return reported == nil || *reported == inferred
}

func validCount(count *int64) bool {
	return count != nil && *count >= 0 && *count <= maxSafeInteger
}

func singleTTL(ttls []*TTL) TTL {
	if len(ttls) == 0 || ttls[0] == nil || !ttls[0].valid() {
		return ""
	}
	for _, ttl := range ttls[1:] {
		if ttl == nil || *ttl != *ttls[0] {
			return ""
		}
	}
	return *ttls[0]
}
