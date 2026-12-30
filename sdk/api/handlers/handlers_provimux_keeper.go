package handlers

import (
	"context"
	"net/http"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	executor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const keeperTurnKey = "provimux.keeper.turn"

// keeperOrdinaryPaths are the ordinary routes whose answers a keeper of each
// protocol can pin. Every route that serves an ordinary answer of a protocol
// records and clears its rows, so a pin never trusts a superseded answer. The
// two Responses paths also take websocket turns (GET).
var keeperOrdinaryPaths = map[string]string{
	"/v1/messages":                 keeperpin.Messages,
	"/v1/responses":                keeperpin.Responses,
	"/backend-api/codex/responses": keeperpin.Responses,
}

// ProvimuxKeeperTurn reads the caller, public model and conversation of a
// request of protocol from the original body, before any rewriting.
func (h *BaseAPIHandler) ProvimuxKeeperTurn(c *gin.Context, original []byte, protocol string) *coreauth.KeeperTurn {
	if h.AuthManager == nil || !logging.ProvimuxAnsweredBy() {
		return nil
	}
	model := ojson.GetBytesNoCopy(original, "model")
	if model.Type != ojson.String || len(model.String()) > 1024 {
		return nil
	}
	identity := session.ProvimuxKeeperIdentity
	if protocol == keeperpin.Responses {
		identity = session.ProvimuxKeeperResponsesIdentity
	}
	id, valid := identity(c.Request.Header, original)
	return h.AuthManager.ProvimuxKeeperTurn(RequestCallerScope(c), model.String(), protocol, id, valid)
}

func (h *BaseAPIHandler) ObserveProvimuxKeeperTurn(c *gin.Context, original []byte) *coreauth.KeeperTurn {
	protocol, ordinary := keeperOrdinaryPaths[c.FullPath()]
	if !ordinary {
		return nil
	}
	turn := h.ProvimuxKeeperTurn(c, original, protocol)
	if turn != nil {
		c.Set(keeperTurnKey, turn)
	}
	return turn
}

// ProvimuxKeeperWebsocketTurn reads one response.create of a websocket on an
// ordinary route, as ObserveProvimuxKeeperTurn reads a request. Every turn of
// the socket owns its own, so none is bound to the connection's context.
func (h *BaseAPIHandler) ProvimuxKeeperWebsocketTurn(c *gin.Context, body []byte) *coreauth.KeeperTurn {
	protocol, ordinary := keeperOrdinaryPaths[c.FullPath()]
	if !ordinary {
		return nil
	}
	return h.ProvimuxKeeperTurn(c, body, protocol)
}

func ObservedProvimuxKeeperTurn(c *gin.Context) *coreauth.KeeperTurn {
	if c == nil {
		return nil
	}
	value, _ := c.Get(keeperTurnKey)
	turn, _ := value.(*coreauth.KeeperTurn)
	return turn
}

func WithKeeperObservation(c *gin.Context, ctx context.Context) context.Context {
	if ObservedProvimuxKeeperTurn(c) != nil {
		return keeperpin.WithObservation(ctx)
	}
	return ctx
}

func offerProvimuxKeeperWinner(c *gin.Context, statement logging.AuthStatement) {
	if turn := ObservedProvimuxKeeperTurn(c); turn != nil {
		winner, _ := statement.Provimux.KeeperWinner.(*coreauth.KeeperWinner)
		turn.SetWinner(winner)
	}
}

// ExecuteProvimuxKeeper shares the native route's access and request options
// for a request in format. It takes the constrained dispatch before any
// pluggable route code.
func (h *BaseAPIHandler) ExecuteProvimuxKeeper(ctx context.Context, turn *coreauth.KeeperTurn, quote keeperpin.Quote, format translator.Format, model string, body []byte, alt string, stream bool, released func()) (coreauth.KeeperResult, error) {
	if turn == nil || h.AuthManager == nil || h.AuthManager.HomeEnabled() {
		return coreauth.KeeperResult{}, keeperpin.ErrRefused
	}
	providers, normalized, routeErr := h.providersForExecution(model, model, false, modelRouteDecision{}, modelExecutionOptions{})
	if routeErr != nil {
		return coreauth.KeeperResult{}, keeperpin.ErrRefused
	}
	providers = adjustExecutionProvidersForEntryProtocol(format.String(), providers)
	meta := requestExecutionMetadata(ctx)
	meta[executor.RequestedModelMetadataKey] = model
	setReasoningEffortMetadata(meta, format.String(), normalized, body)
	setServiceTierMetadata(meta, body)
	setGenerateMetadata(meta, body)
	opts := executor.Options{
		Stream: stream, Alt: alt, SourceFormat: format, ResponseFormat: format,
		OriginalRequest: body, Headers: modelExecutionHeaders(ctx, nil), Query: modelExecutionQuery(ctx, nil), Metadata: meta,
	}
	ctx = coreauth.WithFreshRequestContinuitySession(enrichContextWithSessionHierarchy(ctx, opts.Headers, body, meta))
	return h.AuthManager.ExecuteKeeper(ctx, turn, providers, executor.Request{Model: normalized, Payload: body}, opts, quote, released)
}

// EndProvimuxKeeperTurn observes the turn of an ordinary request, read from the body the client sent, and returns what
// its handler defers. A successful terminal reserves the turn and Finish records or clears it: here on every exit, unless
// *finishDeferred says a buffered writer finishes it later.
func (h *BaseAPIHandler) EndProvimuxKeeperTurn(c *gin.Context, original []byte, finishDeferred *bool) func() {
	turn := h.ObserveProvimuxKeeperTurn(c, original)
	return func() {
		if !*finishDeferred {
			turn.Finish(false)
		}
	}
}

// WriteProvimuxAnswer writes a whole JSON answer, with the receipt a negotiated client asked for, and reports whether
// the writer took all of it.
func WriteProvimuxAnswer(c *gin.Context, cliCtx context.Context, resp []byte) bool {
	resp, hasReceipt := ProvimuxAttachAnsweredAttemptJSON(c, cliCtx, resp)
	n, errWrite := c.Writer.Write(resp)
	written := errWrite == nil && n == len(resp)
	if hasReceipt && written {
		NoteProvimuxReceiptWritten(c)
	}
	return written
}

// DeliverProvimuxAnswer is WriteProvimuxAnswer for an answer that also ends the observed keeper turn, if complete
// accepts it, and then the request. It reports whether a buffered writer took over finishing both.
func DeliverProvimuxAnswer(c *gin.Context, cliCtx context.Context, cliCancel APIHandlerCancelFunc, resp []byte, complete func([]byte) bool) (finishDeferred bool) {
	turn := ObservedProvimuxKeeperTurn(c)
	if turn == nil || !complete(resp) {
		WriteProvimuxAnswer(c, cliCtx, resp)
		cliCancel()
		return false
	}
	turn.Pending()
	requestCtx := c.Request.Context()
	written := WriteProvimuxAnswer(c, cliCtx, resp) && cliCtx.Err() == nil && requestCtx.Err() == nil
	// Compression can drain the body only after the handler returns.
	if written && OnKeeperResponseFinish(c.Writer, func(finalErr error) {
		defer cliCancel()
		turn.Finish(finalErr == nil && cliCtx.Err() == nil && requestCtx.Err() == nil)
	}) {
		return true
	}
	turn.Finish(written)
	cliCancel()
	return false
}

// OnKeeperResponseFinish hands delivery off to the writer that drains the body.
func OnKeeperResponseFinish(w http.ResponseWriter, finish func(error)) bool {
	for w != nil {
		if buffered, ok := w.(interface{ OnFinish(func(error)) }); ok {
			buffered.OnFinish(finish)
			return true
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = unwrapper.Unwrap()
	}
	return false
}

// KeeperResponseHeaders keeps the upstream headers a guarded answer may pass
// through, without any that describe the body the gateway rewrites.
func (h *BaseAPIHandler) KeeperResponseHeaders(headers http.Header) http.Header {
	if !PassthroughHeadersEnabled(h.CurrentConfig()) {
		return nil
	}
	out := FilterUpstreamHeaders(headers)
	for _, field := range []string{"Content-Type", "Content-Encoding", "Content-Length", "Content-Md5", "Digest", "Etag"} {
		out.Del(field)
	}
	return out
}
