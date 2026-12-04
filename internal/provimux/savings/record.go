package savings

import (
	"context"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	internallogging "github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// sample is what is kept of one usage record (01-recording.md sections 2 to 4).
type sample struct {
	day            string
	kind           string
	provider, host string
	model, key     string
	entry          string    // the providers.dev entry the answer named; "" where it named none
	answered       time.Time // when it was answered: RequestedAt plus the latency, else when the record came
	n              counters
	asked          string // the model name the client sent, without a thinking suffix; "" when unknown
}

// sampleOf reduces a record to what is stored. Pure. Nothing else of the record is read: not Source,
// AuthID, AuthIndex, SessionID, ResponseHeaders or Fail.Body. Alias (the name the client sent) is kept
// apart from the rows, by requestedName.
func sampleOf(ctx context.Context, record coreusage.Record, location *time.Location, now time.Time) sample {
	s := sample{
		kind:     kindOf(record.AuthType),
		provider: cut(record.Provider, 64),
		model:    cut(record.Model, 128),
		key:      record.APIKey,
		asked:    requestedName(record),
	}
	if strings.TrimSpace(s.key) == "" {
		s.key = ""
	}
	if s.kind == "apikey" {
		s.host = hostOf(record.BaseURL)
	}
	at := record.RequestedAt
	if at.IsZero() {
		at = now
	}
	s.day = at.In(location).Format(time.DateOnly)
	s.answered = now
	if !record.RequestedAt.IsZero() {
		s.answered = record.RequestedAt.Add(max(record.Latency, 0))
	}

	s.n.Req = 1
	if record.Failed || internallogging.GetResponseStatus(ctx) >= 400 {
		s.n.Fail = 1
	}

	// Tokens come from the normalised breakdown only (D8): providers disagree on what input means,
	// and Claude's CachedTokens falls back to cache writes.
	detail := coreusage.EnsureTokenBreakdownForProvider(record.Detail, record.Provider, record.ExecutorType)
	b := detail.TokenBreakdown
	s.n.In = nonNegative(b.Input.UncachedTokens)
	s.n.Cr = nonNegative(b.Input.CacheReadTokens)
	s.n.Cw = nonNegative(b.Input.CacheWriteTokens)
	s.n.Out = nonNegative(b.Output.TotalTokens)
	s.n.Rsn = nonNegative(b.Output.ReasoningTokens)
	s.n.Unc = nonNegative(b.UnclassifiedTokens)
	cw5, cw1h := deref(detail.CacheCreation5mTokens), deref(detail.CacheCreation1hTokens)
	cw30m, cw12h := deref(detail.CacheCreation30mTokens), deref(detail.CacheCreation12hTokens)
	if cw5+cw1h+cw30m+cw12h <= s.n.Cw {
		s.n.Cw5, s.n.Cw1h, s.n.Cw30m, s.n.Cw12h = cw5, cw1h, cw30m, cw12h
	}

	if costs := detail.CostDetails; costs != nil {
		if costs.Cost != nil && *costs.Cost >= 0 && !math.IsInf(*costs.Cost, 0) {
			s.n.Cost = int64(math.Round(*costs.Cost * 1e9))
			s.n.Costn = 1
		}
		if costs.IsBYOK != nil && *costs.IsBYOK && costs.UpstreamInferenceCost != nil &&
			*costs.UpstreamInferenceCost >= 0 && !math.IsInf(*costs.UpstreamInferenceCost, 0) {
			s.n.Ucost = int64(math.Round(*costs.UpstreamInferenceCost * 1e9))
		}
	}
	return s
}

func kindOf(authType string) string {
	switch kind := strings.ToLower(strings.TrimSpace(authType)); kind {
	case "oauth", "apikey":
		return kind
	default:
		return "unknown"
	}
}

// hostOf is the rule of provimuxBaseURLHost: the lower-cased hostname, never the path, the port or
// user info.
func hostOf(baseURL string) string {
	parsed, errParse := url.Parse(strings.TrimSpace(baseURL))
	if errParse != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if len(host) > 255 {
		return ""
	}
	return host
}

// cut trims, lower-cases and cuts at limit bytes, on a character boundary. Empty is "unknown".
func cut(value string, limit int) string {
	return cutKeepingCase(strings.ToLower(value), limit)
}

// cutKeepingCase is cut without lower-casing: trimmed, cut to limit bytes at a rune boundary, "unknown"
// when empty. The requested-name tally uses it.
func cutKeepingCase(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) > limit {
		end := limit
		for end > 0 && !utf8.RuneStart(value[end]) {
			end--
		}
		value = value[:end]
	}
	if value == "" {
		return "unknown"
	}
	return value
}

func nonNegative(v int64) int64 { return max(v, 0) }

func deref(v *int64) int64 {
	if v == nil {
		return 0
	}
	return nonNegative(*v)
}

// periodOf is the price period of an answer of entry at the instant at, by the schedule held now. Without the
// schedule's reader, an entry's price is taken to state no change while a dataset is held, and is unknown while none is.
func (r *recorder) periodOf(entry string, at time.Time) string {
	if r.opts.priceChanges == nil {
		version, _ := r.opts.dataset()
		return periodOf(nil, version != "", at)
	}
	changes, held := r.opts.priceChanges(entry)
	return periodOf(changes, held, at)
}

// HandleUsage implements coreusage.Plugin. No I/O: it adds the record to the incoming deltas under
// inMu, a lock nothing holds across a store call, and returns.
func (r *recorder) HandleUsage(ctx context.Context, record coreusage.Record) {
	if r.v2 != nil {
		r.fallbackUsage(ctx, record)
		return
	}

	s := sampleOf(ctx, record, r.location(), r.opts.now())
	// The account's provider, not the executor's: Kimi's Claude Messages route runs the embedded
	// Claude executor. The auth ID is only looked up, never kept.
	if provider := r.opts.accountProvider(record.AuthID); provider != "" {
		s.provider = cut(provider, 64)
	}
	// The entry of the answer, read from what its attempt sent (answered-by.md 4), as X-Provimux-Entry is: the row is
	// priced by it and by nothing else.
	if entry := r.opts.entryOf(ctx, record); len(entry) <= 192 {
		s.entry = entry
	}
	pk := pendingKey{k: s.kind, p: s.provider, h: s.host, m: s.model, key: s.key, e: s.entry}
	if s.entry != "" {
		pk.pp = r.periodOf(s.entry, s.answered)
	}
	r.inMu.Lock()
	d := r.incoming[s.day]
	if d == nil {
		d = newDeltaDay()
		r.incoming[s.day] = d
	}
	// The row's price is decided here, once, from the summary held now and at the instant it was answered; a save or a
	// read only uses it (02-prices.md section 5). Read once per entry and period per round of deltas.
	if id := (priceID{e: pk.e, pp: pk.pp}); pk.e != "" {
		if _, decided := d.prices[id]; !decided {
			var p *price
			if pk.pp != periodUnknown {
				p = priceAt(r.opts.priceOf, pk.e, s.answered)
			}
			d.prices[id] = p
		}
	}
	d.add(pk, s.n)
	if s.asked != "" {
		d.addAsked(s.asked, s.n)
	}
	r.inMu.Unlock()
}
