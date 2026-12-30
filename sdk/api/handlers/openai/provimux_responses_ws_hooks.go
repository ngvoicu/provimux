package openai

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Provimux: what the Responses websocket adds to upstream's: the credential statement on response.created, and a full
// resend of the previous request taken as a replay.

// responsesWebsocketAuthKindField names, on a websocket turn's response.created event, the kind of credential serving
// the turn: the websocket counterpart of the X-CPA-AUTH-KIND response header.
const responsesWebsocketAuthKindField = "cpa_auth_kind"

// responsesWebsocketAuthProviderField and responsesWebsocketAuthHostField are the websocket counterparts of the
// X-CPA-AUTH-PROVIDER and X-CPA-AUTH-HOST response headers, set beside cpa_auth_kind.
const (
	responsesWebsocketAuthProviderField = "cpa_auth_provider"
	responsesWebsocketAuthHostField     = "cpa_auth_host"
)

// removeResponsesWebsocketAuthOrigin removes from a response.created event the credential fields an upstream may have
// put there (an upstream that is itself a gateway names its own credential): the three are this proxy's own, and
// each is absent when this proxy's credential has no value for it.
func removeResponsesWebsocketAuthOrigin(payload []byte) []byte {
	for _, field := range []string{responsesWebsocketAuthKindField, responsesWebsocketAuthProviderField, responsesWebsocketAuthHostField} {
		if !ojson.GetBytesNoCopy(payload, field).Exists() {
			continue
		}
		if removed, errDelete := ojson.DeleteBytes(payload, field); errDelete == nil {
			payload = removed
		}
	}
	return payload
}

// setResponsesWebsocketAuthStatement puts on a response.created event the turn's credential statement, read once
// and sent as every transport sends it (logging.AuthStatement.OnTheWire): the same values as the response headers.
func setResponsesWebsocketAuthStatement(payload []byte, authStatement func() logging.AuthStatement) []byte {
	if authStatement == nil {
		return payload
	}
	statement := authStatement().OnTheWire()
	for _, field := range []struct{ name, value string }{
		{responsesWebsocketAuthKindField, statement.Kind},
		{responsesWebsocketAuthProviderField, statement.Provider},
		{responsesWebsocketAuthHostField, statement.Host},
	} {
		if field.value == "" {
			continue
		}
		if named, errSet := ojson.SetBytes(payload, field.name, field.value); errSet == nil {
			payload = named
		}
	}
	return payload
}

// inputReplaysPreviousRequest reports whether a response.create is a full
// replay of the previous request: it has no previous_response_id, it is
// self-contained (names the same model as the previous request), and its input
// starts with every input item of the previous request, in order.
//
// Item content alone cannot tell a replay from an incremental turn that repeats
// an id-less item, so bare incremental creates (input only, relying on the
// connection state for the model) are never treated as replays and keep the
// existing merge behavior.
func inputReplaysPreviousRequest(rawJSON []byte, nextInput ojson.Result, lastRequest []byte) bool {
	var fieldsBuf [3]ojson.Result
	fields := ojson.GetManyBytesNoCopy(fieldsBuf[:0], rawJSON, "type", "previous_response_id", "model")
	if strings.TrimSpace(fields[0].String()) != wsRequestTypeCreate || strings.TrimSpace(fields[1].String()) != "" {
		return false
	}
	model := strings.TrimSpace(fields[2].String())
	if model == "" || model != strings.TrimSpace(ojson.GetBytesNoCopy(lastRequest, "model").String()) {
		return false
	}
	previousInput := ojson.GetBytesNoCopy(lastRequest, "input")
	if !previousInput.IsArray() || !nextInput.IsArray() {
		return false
	}
	previousItems := previousInput.Array()
	nextItems := nextInput.Array()
	if len(previousItems) == 0 {
		// An empty input is a prefix of everything, so only an exact empty resend is a replay.
		return len(nextItems) == 0
	}
	if len(nextItems) < len(previousItems) {
		return false
	}
	for i, previousItem := range previousItems {
		if !sameJSONValue(previousItem.Raw, nextItems[i].Raw) {
			return false
		}
	}
	return true
}

// normalizeResponseReplay normalizes a self-contained response.create that
// resends the previous request's whole input: a client re-sending its last
// request to keep the prompt cache warm, or retrying it. Merging it as an
// incremental append would send the conversation to the upstream twice.
func normalizeResponseReplay(rawJSON []byte, nextInput ojson.Result, lastRequest []byte, lastResponseOutput []byte, pendingCallIDs []string) ([]byte, []byte, *interfaces.ErrorMessage) {
	doc := ojson.NewDoc(rawJSON)
	if errReplay := replayWithPendingToolCallsDoc(doc, nextInput, lastRequest, lastResponseOutput, pendingCallIDs); errReplay != nil {
		return nil, lastRequest, &interfaces.ErrorMessage{StatusCode: http.StatusBadRequest, Error: errReplay}
	}
	normalizeResponseTranscriptReplacementDoc(doc, lastRequest)
	normalized := doc.Bytes()
	return normalized, bytes.Clone(normalized), nil
}

// replayWithPendingToolCallsDoc keeps a replay valid when the previous response ended in tool
// calls and the replay answers them without restating the calls themselves: those outputs would be
// orphans, so the previous response output goes back between the replayed input and the new items,
// as an incremental merge does. A replay that carries no outputs for the pending calls (a retry or
// cache-warm resend of the previous request) or that restates the calls is left unchanged.
func replayWithPendingToolCallsDoc(doc *ojson.Doc, nextInput ojson.Result, lastRequest []byte, lastResponseOutput []byte, pendingCallIDs []string) error {
	if len(pendingCallIDs) == 0 || !inputAnswersAnyToolCall(nextInput, pendingCallIDs) || inputRestatesToolCalls(nextInput, pendingCallIDs) {
		return nil
	}
	previousCount := len(ojson.GetBytesNoCopy(lastRequest, "input").Array())
	nextItems := nextInput.Array()
	remainder := make([]string, 0, len(nextItems)-previousCount)
	for _, item := range nextItems[previousCount:] {
		remainder = append(remainder, item.Raw)
	}
	merged, errMerge := mergeResponsesWebsocketInput(lastRequest, lastResponseOutput, "["+strings.Join(remainder, ",")+"]")
	if errMerge != nil {
		return errMerge
	}
	return doc.SetRaw("input", merged)
}

// inputAnswersAnyToolCall reports whether input carries an output for at least one pending call.
func inputAnswersAnyToolCall(input ojson.Result, pendingCallIDs []string) bool {
	pending := make(map[string]struct{}, len(pendingCallIDs))
	for _, callID := range pendingCallIDs {
		if callID = strings.TrimSpace(callID); callID != "" {
			pending[callID] = struct{}{}
		}
	}
	for _, item := range input.Array() {
		switch strings.TrimSpace(item.Get("type").String()) {
		case "function_call_output", "custom_tool_call_output":
			if _, ok := pending[strings.TrimSpace(item.Get("call_id").String())]; ok {
				return true
			}
		}
	}
	return false
}

// inputRestatesToolCalls reports whether input carries the call item of every pending call.
func inputRestatesToolCalls(input ojson.Result, pendingCallIDs []string) bool {
	calls := make(map[string]struct{}, len(pendingCallIDs))
	for _, item := range input.Array() {
		switch strings.TrimSpace(item.Get("type").String()) {
		case "function_call", "custom_tool_call":
			if callID := strings.TrimSpace(item.Get("call_id").String()); callID != "" {
				calls[callID] = struct{}{}
			}
		}
	}
	for _, callID := range pendingCallIDs {
		if callID = strings.TrimSpace(callID); callID == "" {
			continue
		}
		if _, ok := calls[callID]; !ok {
			return false
		}
	}
	return true
}

// sameJSONValue compares two raw JSON values ignoring insignificant whitespace.
func sameJSONValue(a, b string) bool {
	if a == b {
		return true
	}
	return ojson.Get(a, "@ugly").Raw == ojson.Get(b, "@ugly").Raw
}

// provimuxSocketTurn is one turn of a Responses websocket: the statement of the credential whose upstream answers it,
// and the keeper turn of its response.create.
//
// A keeper pins only an answer it can prove on the wire, so a turn records a row only from an HTTP upstream's answer. A
// delivered answer from an upstream websocket clears the conversation's rows instead. A delivered answer ends the keeper
// turn as a success; one that never reached the client changes nothing.
type provimuxSocketTurn struct {
	negotiated bool
	requestID  string
	keeper     *coreauth.KeeperTurn
	delivered  bool
	answered   atomic.Value // logging.AuthStatement, set and read as one
}

func (h *OpenAIResponsesAPIHandler) beginProvimuxSocketTurn(c *gin.Context, requestJSON []byte, parent context.Context) (*provimuxSocketTurn, context.Context) {
	parent = cliproxyexecutor.WithProvimuxRequest(parent)
	return &provimuxSocketTurn{
		negotiated: handlers.ProvimuxProtocolNegotiated(c),
		requestID:  cliproxyexecutor.ProvimuxRequestID(parent),
		keeper:     h.ProvimuxKeeperWebsocketTurn(c, requestJSON),
	}, parent
}

// observe has the conductor state on an attempt's context the credential whose upstream answers it. It withdraws the
// statement at each selection: response.created carries it, as response headers would.
func (t *provimuxSocketTurn) observe(ctx context.Context) context.Context {
	t.answered.Store(logging.AuthStatement{})
	if t.keeper != nil {
		ctx = keeperpin.WithObservation(ctx)
	}
	return handlers.WithAnsweredStatementCallback(ctx, func(statement logging.AuthStatement) { t.answered.Store(statement) })
}

func (t *provimuxSocketTurn) statement() logging.AuthStatement {
	statement, _ := t.answered.Load().(logging.AuthStatement)
	return statement
}

func (t *provimuxSocketTurn) forwardOptions(ctx context.Context) provimuxForwardOptions {
	return provimuxForwardOptions{
		authStatement:      t.statement,
		provimuxNegotiated: t.negotiated,
		provimuxCtx:        ctx,
		provimuxRequestID:  t.requestID,
		onTerminal:         t.keeper.Pending,
		onTerminalDelivered: func(duplex bool) {
			t.delivered = true
			if duplex {
				// A duplex socket answers its later turns on the same upstream stream and returns only when the socket
				// ends. Each answer came over an upstream websocket, so it supersedes the conversation's rows as it is
				// delivered.
				t.end()
			}
		},
	}
}

// finish ends the turn once its answer was forwarded. Only an answer over HTTP has a winner a keeper can pin.
func (t *provimuxSocketTurn) finish(answeredOverHTTP bool) {
	if answeredOverHTTP {
		winner, _ := t.statement().Provimux.KeeperWinner.(*coreauth.KeeperWinner)
		t.keeper.SetWinner(winner)
	}
	t.end()
}

func (t *provimuxSocketTurn) end() {
	if t == nil {
		return
	}
	t.keeper.Finish(t.delivered)
	t.delivered = false
}

// provimuxForwardOptions is what forwardResponsesWebsocket is told of the turn.
type provimuxForwardOptions struct {
	// authStatement returns the statement (kind, provider, host) of the credential whose upstream answered this turn,
	// named on response.created: a websocket has no per-turn response headers.
	authStatement      func() logging.AuthStatement
	provimuxNegotiated bool
	provimuxCtx        context.Context
	provimuxRequestID  string
	// onTerminal runs before each successful terminal is written or held, and
	// onTerminalDelivered after one reaches the client.
	onTerminal          func()
	onTerminalDelivered func(duplex bool)
}

// provimuxForwarder is what one forwardResponsesWebsocket call keeps for Provimux. On a negotiated turn it writes the
// receipt before the successful terminal: at once on a duplex stream, else when the stream ends, holding the terminal
// until then.
type provimuxForwarder struct {
	provimuxForwardOptions
	duplexStream func() bool
	write        func(payload []byte) error
	turns        int
	held         []byte
}

func newProvimuxForwarder(opts responsesWebsocketForwardOptions, write func(payload []byte) error) *provimuxForwarder {
	return &provimuxForwarder{provimuxForwardOptions: opts.provimuxForwardOptions, duplexStream: opts.duplexStream, write: write}
}

func (f *provimuxForwarder) duplex() bool {
	return f.duplexStream != nil && f.duplexStream()
}

// drops reports a receipt an upstream sent itself, which a negotiated client must not read as the gateway's.
func (f *provimuxForwarder) drops(eventType string, payload []byte) bool {
	return f.provimuxNegotiated && (eventType == handlers.ProvimuxAnsweredAttemptEvent || handlers.IsProvimuxReceiptJSONPayload(payload))
}

// created puts on response.created what names this turn's answer, in place of anything the upstream put there.
func (f *provimuxForwarder) created(payload []byte) []byte {
	payload = removeResponsesWebsocketAuthOrigin(payload)
	payload = setResponsesWebsocketAuthStatement(payload, f.authStatement)
	payload = removeResponsesWebsocketProvimux(payload)
	if !f.provimuxNegotiated {
		return setResponsesWebsocketProvimux(payload, f.authStatement)
	}
	f.turns++
	if f.turns > 1 && f.duplex() {
		f.provimuxRequestID = uuid.NewString()
		cliproxyexecutor.ProvimuxBeginDuplexTurn(f.provimuxCtx)
	}
	return setResponsesWebsocketProvimuxRequestID(payload, f.provimuxRequestID)
}

// successfulTerminal reports a terminal that finished the response: completed, or stopped only by max_output_tokens.
func (f *provimuxForwarder) successfulTerminal(eventType string, payload []byte) bool {
	return isResponsesWebsocketCompletionEvent(eventType) ||
		(eventType == "response.incomplete" && responsesPayloadIsMaxOutputTokensIncomplete(payload))
}

// beforeWrite writes what goes ahead of a payload. held says the payload itself waits for its receipt.
func (f *provimuxForwarder) beforeWrite(eventType string, payload []byte) (held bool, err error) {
	terminal := f.successfulTerminal(eventType, payload)
	if terminal && f.onTerminal != nil {
		f.onTerminal()
	}
	if terminal && f.provimuxNegotiated && f.duplex() {
		return false, f.writeReceipt(cliproxyexecutor.ProvimuxSettleDuplexTurn(f.provimuxCtx, f.provimuxRequestID))
	}
	if errWrite := f.releaseHeld(); errWrite != nil || !terminal || !f.provimuxNegotiated {
		return false, errWrite
	}
	f.held = append([]byte(nil), payload...)
	return true, nil
}

// afterWrite notes a payload that reached the client.
func (f *provimuxForwarder) afterWrite(c *gin.Context, eventType string, payload []byte) {
	if f.successfulTerminal(eventType, payload) {
		f.terminalDelivered()
	}
	if !f.provimuxNegotiated {
		provimuxNoteResponsesWebsocketTurn(c, eventType, payload, f.authStatement)
	}
}

func (f *provimuxForwarder) holding() bool { return len(f.held) > 0 }

// finish writes the receipt of a stream that ended cleanly, and the terminal held for it.
func (f *provimuxForwarder) finish() error {
	if errWrite := f.writeReceipt(cliproxyexecutor.ProvimuxAnswerUsage(f.provimuxCtx)); errWrite != nil {
		return errWrite
	}
	return f.releaseHeld()
}

func (f *provimuxForwarder) writeReceipt(settled cliproxyexecutor.ProvimuxSettledUsage, ok bool) error {
	if !ok {
		return nil
	}
	receipt := handlers.ProvimuxAnsweredAttemptWSFrame(f.provimuxCtx, f.authStatement(), settled)
	if len(receipt) == 0 {
		return nil
	}
	if errWrite := f.write(receipt); errWrite != nil {
		return errWrite
	}
	provimuxNoteNegotiatedWebsocketTurn(f.authStatement)
	return nil
}

func (f *provimuxForwarder) releaseHeld() error {
	if !f.holding() {
		return nil
	}
	if errWrite := f.write(f.held); errWrite != nil {
		return errWrite
	}
	f.held = nil
	f.terminalDelivered()
	return nil
}

func (f *provimuxForwarder) terminalDelivered() {
	if f.onTerminalDelivered != nil {
		f.onTerminalDelivered(f.duplex())
	}
}
