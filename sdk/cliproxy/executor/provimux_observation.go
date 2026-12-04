package executor

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

type provimuxTurnKey struct{}
type provimuxDispatchKey struct{}

type provimuxTurn struct {
	id     string
	mu     sync.Mutex
	answer *ProvimuxSettledUsage
}

// WithProvimuxRequest allocates a logical request UUID once per handler invocation,
// including each invocation for a WebSocket turn.
func WithProvimuxRequest(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Value(provimuxTurnKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, provimuxTurnKey{}, &provimuxTurn{id: uuid.NewString()})
}

// ProvimuxRequestID returns the server-generated turn ID, when allocated.
func ProvimuxRequestID(ctx context.Context) string {
	if ctx != nil {
		if turn, _ := ctx.Value(provimuxTurnKey{}).(*provimuxTurn); turn != nil {
			return turn.id
		}
	}
	return ""
}

// ProvimuxDispatch binds only the credential and route properties of this dispatch.
// The resolver may examine the dispatched credential to verify the wire route.
type ProvimuxDispatch struct {
	Catalog                                                *readings.Catalog
	At                                                     time.Time
	Location                                               *time.Location
	Account, AuthID, Model, Provider, Kind, Host, Executor string
	CredentialVersion, RegistrationEpoch                   uint64
	CredentialMatches                                      func(http.Header) bool
	Resolve                                                func(ProvimuxSentRequest) readings.Ref
	BillingMode                                            func(string, string) (string, bool)
	Publish                                                func(context.Context, ProvimuxSettledUsage)
}

type ProvimuxSettledUsage struct {
	RequestID, AttemptID, Day, TZ        string
	UTCOffset                            int
	At                                   time.Time
	Catalog                              *readings.Catalog
	Provider, Kind, Host, Account, Model string
	CredentialVersion, RegistrationEpoch uint64
	Entry                                readings.Ref
	Facts                                readings.Facts
	BlockTTLs                            []*readings.TTL
	Primary, Confirmed                   bool
	Record                               usage.Record
}

type provimuxDispatch struct {
	mu       sync.Mutex
	config   ProvimuxDispatch
	ctx      context.Context
	turn     *provimuxTurn
	primary  *usage.Record
	finished bool
}

// WithProvimuxDispatch freezes the inputs to a single execution and binds its
// synchronous usage observer. A new execution gets its own observation.
func WithProvimuxDispatch(ctx context.Context, config ProvimuxDispatch) context.Context {
	ctx = WithProvimuxRequest(ctx)
	d := &provimuxDispatch{config: config, ctx: ctx, turn: ctx.Value(provimuxTurnKey{}).(*provimuxTurn)}
	ctx = context.WithValue(ctx, provimuxDispatchKey{}, d)
	return usage.WithExecutionObserver(ctx, d.capture)
}

func provimuxDispatchOf(ctx context.Context) *provimuxDispatch {
	if ctx == nil {
		return nil
	}
	d, _ := ctx.Value(provimuxDispatchKey{}).(*provimuxDispatch)
	return d
}

func (d *provimuxDispatch) capture(ctx context.Context, record usage.Record) {
	id := usage.ExecutionRequestIDFromContext(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return
	}
	if id == "" || id != record.RequestID {
		if d.config.Publish != nil {
			d.config.Publish(ctx, d.result(id, record, false, false))
		}
		return
	}
	if d.primary == nil {
		record.ResponseHeaders, record.Fail = nil, usage.Failure{}
		record.Source, record.AccessTokenSHA256, record.SessionID, record.ParentSessionID = "", "", "", ""
		d.primary = &record
	}
}

func (d *provimuxDispatch) result(id string, record usage.Record, primary, confirmed bool) ProvimuxSettledUsage {
	cfg := d.config
	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}
	local := cfg.At.In(loc)
	_, offset := local.Zone()
	return ProvimuxSettledUsage{
		RequestID: d.turn.id, AttemptID: id, At: cfg.At.UTC(), Day: local.Format(time.DateOnly),
		TZ: loc.String(), UTCOffset: offset, Catalog: cfg.Catalog, Primary: primary, Confirmed: confirmed,
		Provider: cfg.Provider, Kind: cfg.Kind, Host: cfg.Host, Model: cfg.Model,
		CredentialVersion: cfg.CredentialVersion, RegistrationEpoch: cfg.RegistrationEpoch, Record: record,
	}
}

// ProvimuxFinishDispatch seals the attempt. A later callback cannot join it or
// alter which execution is recorded as the answer.
func ProvimuxFinishDispatch(ctx context.Context, confirmed bool) {
	d := provimuxDispatchOf(ctx)
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return
	}
	d.finished = true
	if d.primary == nil {
		return
	}
	record := *d.primary
	d.primary = nil
	confirmed = confirmed && !record.Failed
	if !confirmed {
		record.Failed = true
	}
	result := d.result(record.RequestID, record, true, confirmed)
	owned := confirmed && record.AuthID == d.config.AuthID && UpstreamAnswered(ctx)
	if owned {
		if sent, ok := ProvimuxSent(ctx, d.config.Executor); ok && sent.entry != "" {
			result.Entry, result.Facts, result.BlockTTLs = sent.entry, sent.facts, sent.blockTTLs
			result.Account, result.Model = d.config.Account, sent.Model
			if mode := d.config.BillingMode; mode != nil && sent.facts.API != nil && *sent.facts.API == "messages" {
				if value, known := mode(sent.unifiedStatus, sent.overageStatus); known {
					result.Facts.BillingMode = &value
				}
			}
		}
	}
	if owned {
		copy := result
		copy.Record.APIKey, copy.Record.Source, copy.Record.AccessTokenSHA256 = "", "", ""
		copy.Record.ResponseHeaders, copy.Record.Fail = nil, usage.Failure{}
		copy.Record.BaseURL, copy.Record.SessionID, copy.Record.ParentSessionID = "", "", ""
		d.turn.mu.Lock()
		d.turn.answer = &copy
		d.turn.mu.Unlock()
	}
	if d.config.Publish != nil {
		d.config.Publish(d.ctx, result)
	}
}

// ProvimuxAnswerUsage returns the confirmed primary handoff for a logical turn.
func ProvimuxAnswerUsage(ctx context.Context) (ProvimuxSettledUsage, bool) {
	if ctx != nil {
		if turn, _ := ctx.Value(provimuxTurnKey{}).(*provimuxTurn); turn != nil {
			turn.mu.Lock()
			defer turn.mu.Unlock()
			if turn.answer != nil {
				return *turn.answer, true
			}
		}
	}
	return ProvimuxSettledUsage{}, false
}

func (d *provimuxDispatch) observe(sent *ProvimuxSentRequest, header http.Header, body string) {
	if d.config.Resolve == nil || sent.unread || sent.untrusted || sent.detached {
		return
	}
	if matches := d.config.CredentialMatches; matches != nil && !matches(header) {
		return
	}
	sent.entry = d.config.Resolve(*sent)
	if sent.entry == "" {
		return
	}
	sent.facts = readings.ObserveRequestFacts(sent.path, json.RawMessage(body))
	switch {
	case sent.Host == "api.anthropic.com" || sent.Host == "api.openai.com":
		sent.facts.Region = new("global")
	case sent.Host == "aiplatform.googleapis.com":
		if strings.Contains(sent.path, "/locations/global/") {
			sent.facts.Region = new("global")
		}
	case strings.HasSuffix(sent.Host, "-aiplatform.googleapis.com"):
		sent.facts.Region = new("regional")
	}
	if sent.facts.API != nil && *sent.facts.API == "messages" {
		sent.blockTTLs = readings.CaptureBlockTTLs(json.RawMessage(body))
		return
	}
	if reading, ok := d.config.Catalog.Lookup(sent.entry); ok {
		sent.facts = readings.ObserveCacheBody(reading, sent.facts, json.RawMessage(body), nil)
		if hint := sent.facts.CacheHint; hint != nil {
			switch *hint {
			case "none", "in_memory", "24h", "5m", "30m", "1h", "12h":
			default:
				sent.facts.CacheHint = nil
			}
		}
	}
}

func provimuxStatus(value string) string {
	switch value = strings.ToLower(strings.TrimSpace(value)); value {
	case "allowed", "allowed_warning", "rejected":
		return value
	default:
		return ""
	}
}
