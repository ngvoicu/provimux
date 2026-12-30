package handlers

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"golang.org/x/net/context"
)

// Provimux: the whole statement of who answered (.github/provimux/design/answered-by.md 5): the three X-CPA-AUTH-*
// values and Provimux's, captured, offered and written as one value.

// setStatement is the capture's second setter: the conductor hands it the whole statement of the call's result through
// coreauth.ProvimuxAnswerCallbackMetadataKey, right after set has received its first three values.
func (a *answeredAuthCapture) setStatement(statement logging.AuthStatement) {
	a.mu.Lock()
	a.statement = statement
	a.mu.Unlock()
}

type answeredStatementCallbackContextKey struct{}

// WithAnsweredStatementCallback installs a callback that receives the whole statement of the result the execution
// layer returns, where WithAnsweredAuthCallback receives its first three values; when both are installed only this one
// is called. A websocket turn uses it in place of response headers.
func WithAnsweredStatementCallback(ctx context.Context, callback func(logging.AuthStatement)) context.Context {
	if callback == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, answeredStatementCallbackContextKey{}, callback)
}

func answeredStatementCallbackFromContext(ctx context.Context) func(logging.AuthStatement) {
	if ctx == nil {
		return nil
	}
	callback, _ := ctx.Value(answeredStatementCallbackContextKey{}).(func(logging.AuthStatement))
	return callback
}

// provimuxStampClient puts on a statement that names an account the reference of the client key the request was
// authenticated with (a keyed hash, never the key; "" for a caller without one): the record of what answers said is
// kept per client key (answered-by.md 4.4 as amended on 2026-11-27).
func provimuxStampClient(ctx context.Context, s logging.AuthStatement) logging.AuthStatement {
	if s.Provimux.Account == "" || ctx == nil {
		return s
	}
	s.Provimux.Client = ""
	if g, ok := ctx.Value("gin").(*gin.Context); ok && g != nil {
		if key, exists := g.Get("userApiKey"); exists {
			if text, isText := key.(string); isText {
				s.Provimux.Client = coreauth.ProvimuxClientRef(text)
			}
		}
	}
	return s
}

// BuildProvimuxAnsweredAttempt builds the closed protocol-3 AnsweredAttempt DTO
// from a confirmed, attributed primary usage handoff. Returns false when
// ownership or an installation account marker is absent.
func BuildProvimuxAnsweredAttempt(settled coreexecutor.ProvimuxSettledUsage) (readings.AnsweredAttempt, bool) {
	if !settled.Primary || !settled.Confirmed || settled.RequestID == "" || settled.AttemptID == "" || settled.Account == "" {
		return readings.AnsweredAttempt{}, false
	}
	var entry *readings.Ref
	if settled.Entry != "" {
		ref := settled.Entry
		entry = &ref
	}
	var writeTokens *readings.WriteTokens
	isClaude := settled.Provider == "claude" || (settled.Facts.API != nil && *settled.Facts.API == "messages")
	if isClaude {
		detail := settled.Record.Detail
		var reported *readings.WriteTokens
		if detail.CacheCreation5mTokens != nil || detail.CacheCreation1hTokens != nil {
			reported = &readings.WriteTokens{
				Five: detail.CacheCreation5mTokens,
				Hour: detail.CacheCreation1hTokens,
			}
		}
		writeTokens = readings.ResolveClaudeWriteTokens(settled.BlockTTLs, reported, detail.ReportedCacheCreationTokens)
	}
	var blockTTLs []*readings.TTL
	if settled.BlockTTLs != nil {
		blockTTLs = append([]*readings.TTL{}, settled.BlockTTLs...)
	}
	return readings.AnsweredAttempt{
		GatewayProtocol: ProvimuxGatewayProtocol,
		AttemptKey: readings.AttemptKey{
			RequestID: settled.RequestID,
			AttemptID: settled.AttemptID,
			Account:   settled.Account,
			Entry:     entry,
		},
		API:         settled.Facts.API,
		BillingMode: settled.Facts.BillingMode,
		BlockTTLs:   blockTTLs,
		WriteTokens: writeTokens,
	}, true
}

// ProvimuxAnsweredAttempt returns the protocol-3 receipt for a confirmed
// negotiated HTTP response, or false when the request is unnegotiated,
// canceled, intercepted, unattributed, or missing an account marker.
func ProvimuxAnsweredAttempt(c *gin.Context, ctx context.Context) (readings.AnsweredAttempt, bool) {
	if !ProvimuxProtocolNegotiated(c) || !logging.ProvimuxAnsweredBy() || !origin.ShippedGateway() {
		return readings.AnsweredAttempt{}, false
	}
	if ctx == nil || ctx.Err() != nil {
		return readings.AnsweredAttempt{}, false
	}
	if c != nil && c.Request != nil && c.Request.Context().Err() != nil {
		return readings.AnsweredAttempt{}, false
	}
	settled, ok := coreexecutor.ProvimuxAnswerUsage(ctx)
	if !ok || settled.Account == "" {
		return readings.AnsweredAttempt{}, false
	}
	stmt := logging.GetGinCPAAuthStatement(c).OnTheWire()
	if stmt.Provimux.Account == "" || stmt.Provimux.Account != settled.Account {
		return readings.AnsweredAttempt{}, false
	}
	return BuildProvimuxAnsweredAttempt(settled)
}

// ProvimuxAnsweredAttemptFromStatement builds a protocol-3 receipt for a
// negotiated WebSocket turn, verifying the turn's confirmed AuthStatement
// matches the settled attempt's account marker.
func ProvimuxAnsweredAttemptFromStatement(ctx context.Context, stmt logging.AuthStatement, settled coreexecutor.ProvimuxSettledUsage) (readings.AnsweredAttempt, bool) {
	if !logging.ProvimuxAnsweredBy() || !origin.ShippedGateway() || ctx == nil || ctx.Err() != nil {
		return readings.AnsweredAttempt{}, false
	}
	wire := stmt.OnTheWire()
	if wire.Provimux.Account == "" || wire.Provimux.Account != settled.Account {
		return readings.AnsweredAttempt{}, false
	}
	return BuildProvimuxAnsweredAttempt(settled)
}

// ProvimuxAnsweredAttemptSSE formats the protocol-3 named SSE event, or nil
// when no valid receipt can be emitted.
func ProvimuxAnsweredAttemptSSE(c *gin.Context, ctx context.Context) []byte {
	attempt, ok := ProvimuxAnsweredAttempt(c, ctx)
	if !ok {
		return nil
	}
	raw, err := json.Marshal(attempt)
	if err != nil {
		return nil
	}
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", ProvimuxAnsweredAttemptEvent, raw)
}

type provimuxAnsweredAttemptWSEnvelope struct {
	Type string                   `json:"type"`
	Data readings.AnsweredAttempt `json:"data"`
}

// ProvimuxAnsweredAttemptWSFrame encodes the protocol-3 WebSocket sideband
// frame, or nil when no valid receipt can be emitted.
func ProvimuxAnsweredAttemptWSFrame(ctx context.Context, stmt logging.AuthStatement, settled coreexecutor.ProvimuxSettledUsage) []byte {
	attempt, ok := ProvimuxAnsweredAttemptFromStatement(ctx, stmt, settled)
	if !ok {
		return nil
	}
	raw, err := json.Marshal(provimuxAnsweredAttemptWSEnvelope{
		Type: ProvimuxAnsweredAttemptEvent,
		Data: attempt,
	})
	if err != nil {
		return nil
	}
	return raw
}

// DeleteAllTopLevelJSONField removes every top-level occurrence of field from
// a JSON object payload so duplicate keys cannot bypass first-key-wins lookups.
func DeleteAllTopLevelJSONField(body []byte, field string) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || field == "" {
		return body
	}
	maxIter := len(body)/len(field) + 1
	for i := 0; i < maxIter && ojson.GetBytesNoCopy(body, field).Exists(); i++ {
		cleaned, err := ojson.DeleteBytes(body, field)
		if err != nil || len(cleaned) >= len(body) {
			break
		}
		body = cleaned
	}
	return body
}

// IsProvimuxReceiptJSONPayload reports whether payload is a JSON object with
// any top-level "type" member matching ProvimuxAnsweredAttemptEvent, scanning
// every top-level key so duplicate "type" members cannot hide a spoofed frame.
func IsProvimuxReceiptJSONPayload(payload []byte) bool {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	parsed := ojson.ParseBytes(trimmed)
	if !parsed.IsObject() {
		return false
	}
	matched := false
	parsed.ForEach(func(key, value ojson.Result) bool {
		if key.String() == "type" && value.Type == ojson.String && strings.TrimSpace(value.String()) == ProvimuxAnsweredAttemptEvent {
			matched = true
			return false
		}
		return true
	})
	return matched
}

// StripProvimuxAnsweredAttemptJSON removes every upstream-supplied top-level
// provimux_answered_attempt field from a JSON object payload.
func StripProvimuxAnsweredAttemptJSON(body []byte) []byte {
	return DeleteAllTopLevelJSONField(body, ProvimuxAnsweredAttemptField)
}

// NoteProvimuxReceiptWritten records the request's confirmed AuthStatement once
// a protocol-3 negotiated HTTP response writes a non-empty receipt.
func NoteProvimuxReceiptWritten(c *gin.Context) {
	if !ProvimuxProtocolNegotiated(c) {
		return
	}
	logging.NoteGinProvimuxReceiptWritten(c)
}

// ProvimuxAttachAnsweredAttemptJSON strips any upstream-supplied receipt field
// on negotiated JSON responses and attaches this gateway's confirmed
// provimux_answered_attempt member when available. The boolean reports whether
// a receipt member was attached. Unnegotiated responses are returned
// byte-for-byte unchanged with false.
func ProvimuxAttachAnsweredAttemptJSON(c *gin.Context, ctx context.Context, body []byte) ([]byte, bool) {
	if !ProvimuxProtocolNegotiated(c) {
		return body, false
	}
	body = StripProvimuxAnsweredAttemptJSON(body)
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return body, false
	}
	attempt, ok := ProvimuxAnsweredAttempt(c, ctx)
	if !ok {
		return body, false
	}
	raw, err := json.Marshal(attempt)
	if err != nil {
		return body, false
	}
	if updated, errSet := ojson.SetRawBytes(body, ProvimuxAnsweredAttemptField, raw); errSet == nil {
		return updated, true
	}
	return body, false
}
