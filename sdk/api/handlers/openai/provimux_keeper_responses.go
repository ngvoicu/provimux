package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// handleKeeperResponses answers a guarded keeper pin on Responses. Nothing is
// written before the transport releases the one send, so a refusal stays a 412
// with no upstream request; keep-alives start only after the release. The
// answer settles by its protocol-3 receipt, so an unnegotiated pin is refused.
func (h *OpenAIResponsesAPIHandler) handleKeeperResponses(c *gin.Context, turn *coreauth.KeeperTurn, quote keeperpin.Quote, model string, body []byte, stream bool) {
	if !handlers.ProvimuxProtocolNegotiated(c) {
		c.Data(http.StatusPreconditionFailed, "application/json", []byte(keeperpin.RefusalBody))
		return
	}
	ctx, cancel := h.GetContextWithCancel(h, c, context.Background())
	defer cancel()
	released := make(chan struct{})
	type outcome struct {
		result coreauth.KeeperResult
		err    error
	}
	ready := make(chan outcome, 1)
	go func() {
		result, err := h.ExecuteProvimuxKeeper(ctx, turn, quote, sdktranslator.FormatOpenAIResponse, model, body, "", stream, func() { close(released) })
		ready <- outcome{result, err}
	}()
	var ticker <-chan time.Time
	stopTicker := func() {}
	defer func() { stopTicker() }()
	var headers http.Header
	commitStream := func() {
		if !c.Writer.Written() {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache")
			c.Header("Connection", "keep-alive")
			c.Header("Access-Control-Allow-Origin", "*")
			handlers.WriteUpstreamHeaders(c.Writer.Header(), headers)
		}
	}
	ping := func() {
		commitStream()
		_, _ = c.Writer.Write([]byte(": keep-alive\n\n"))
		c.Writer.Flush()
	}

	for {
		select {
		case <-ctx.Done():
			<-ready
			return
		case <-released:
			released = nil
			if stream {
				ticker, stopTicker = handlers.NewPreFirstTokenKeepAliveTicker(h.CurrentConfig())
			} else {
				c.Header("Content-Type", "application/json")
				stopTicker = h.StartNonStreamingKeepAlive(c, ctx)
			}
		case <-ticker:
			ping()
		case completed := <-ready:
			if !stream {
				stopTicker()
			}
			if completed.err != nil {
				var framer *responsesSSEFramer
				if stream {
					framer = &responsesSSEFramer{isCodexClient: isCodexResponsesClientRequest(c)}
				}
				h.writeKeeperError(c, framer, completed.err)
				return
			}
			result := completed.result
			logging.OfferGinCPAAuthStatement(c, result.Statement)
			if stream {
				headers = h.KeeperResponseHeaders(result.Stream.Headers)
				h.forwardKeeperResponses(c, ctx, quote, result, commitStream, ping, ticker, stopTicker)
				return
			}
			h.writeKeeperResponse(c, ctx, quote, result)
			return
		}
	}
}

// keeperVerified accepts a guarded answer only from the proved wire's valid
// terminal and when its receipt will name the pinned account and entry.
func keeperVerified(ctx context.Context, quote keeperpin.Quote, result coreauth.KeeperResult) bool {
	if result.Winner == nil || !result.Winner.Wire.ValidTerminal.Load() || ctx.Err() != nil {
		return false
	}
	settled, settledOK := coreexecutor.ProvimuxAnswerUsage(ctx)
	attempt, ok := handlers.ProvimuxAnsweredAttemptFromStatement(ctx, result.Statement, settled)
	return settledOK && ok && attempt.Account == quote.Marker && attempt.Entry != nil && string(*attempt.Entry) == quote.Entry
}

func (h *OpenAIResponsesAPIHandler) writeKeeperResponse(c *gin.Context, ctx context.Context, quote keeperpin.Quote, result coreauth.KeeperResult) {
	body := result.Response.Payload
	if !keeperpin.ResponseObject(body) || !keeperVerified(ctx, quote, result) {
		h.writeKeeperError(c, nil, errors.New("unverified responses answer"))
		return
	}
	handlers.WriteUpstreamHeaders(c.Writer.Header(), h.KeeperResponseHeaders(result.Response.Headers))
	c.Header("Content-Type", "application/json")
	handlers.ConfirmAnswer(c)
	body, hasReceipt := handlers.ProvimuxAttachAnsweredAttemptJSON(c, ctx, body)
	if !hasReceipt {
		h.writeKeeperError(c, nil, errors.New("unverified responses answer"))
		return
	}
	if n, errWrite := c.Writer.Write(body); errWrite == nil && n == len(body) && ctx.Err() == nil {
		handlers.NoteProvimuxReceiptWritten(c)
		result.Finish()
	}
}

// forwardKeeperResponses passes the answer through the Responses framer and
// holds its terminal. The terminal goes out only behind a receipt that names
// the pinned account; any other end is an error event in its place. A frame
// that holds a receipt field is never forwarded: it fails the answer.
func (h *OpenAIResponsesAPIHandler) forwardKeeperResponses(c *gin.Context, ctx context.Context, quote keeperpin.Quote, result coreauth.KeeperResult, commit, ping func(), preFirst <-chan time.Time, stopPreFirst func()) {
	defer stopPreFirst()
	framer := &responsesSSEFramer{failureEvent: "error", provimuxFraming: provimuxFraming{provimuxNegotiated: true, provimuxCtx: ctx}}
	if isCodexResponsesClientRequest(c) {
		framer.failureEvent, framer.isCodexClient = "response.failed", true
	}
	var ticker <-chan time.Time
	stop, reset := func() {}, func() {}
	defer func() { stop() }()
	var out bytes.Buffer
	var writeErr error
	forward := func(frame []byte) {
		if writeErr != nil || len(frame) == 0 {
			return
		}
		if ticker == nil {
			stopPreFirst()
			preFirst = nil
			ticker, stop, reset = handlers.NewStreamingKeepAliveTickerWithReset(handlers.StreamingKeepAliveInterval(h.CurrentConfig()))
		}
		commit()
		handlers.ConfirmAnswer(c)
		writeErr = writeResponsesSSEChunk(c.Writer, frame)
		if writeErr == nil {
			writeErr = flushResponsesSSE(c.Writer)
		}
		reset()
	}
	// drain forwards the framed bytes, or nothing when a frame holds a receipt field.
	drain := func() bool {
		defer out.Reset()
		if keeperpin.ResponsesFramesCarryReceipt(out.Bytes()) {
			return false
		}
		forward(out.Bytes())
		return true
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-preFirst:
			ping()
		case <-ticker:
			ping()
		case chunk, ok := <-result.Stream.Chunks:
			if !ok {
				framer.Flush(&out)
				clean := drain()
				terminal := framer.heldTerminal
				framer.heldTerminal = nil
				if !clean || writeErr != nil || framer.writeErr != nil || len(terminal) == 0 || !framer.successfulTerminal() || !keeperVerified(ctx, quote, result) {
					h.writeKeeperError(c, framer, errors.New("unverified responses stream"))
					return
				}
				// The receipt reads the confirmed statement, even when the
				// terminal is the stream's first frame.
				commit()
				handlers.ConfirmAnswer(c)
				receipt := handlers.ProvimuxAnsweredAttemptSSE(c, ctx)
				if len(receipt) == 0 {
					h.writeKeeperError(c, framer, errors.New("unverified responses stream"))
					return
				}
				forward(receipt)
				if writeErr == nil {
					handlers.NoteProvimuxReceiptWritten(c)
					forward(terminal)
				}
				if writeErr == nil && ctx.Err() == nil {
					result.Finish()
				}
				return
			}
			if chunk.Err != nil {
				drain()
				h.writeKeeperError(c, framer, chunk.Err)
				return
			}
			framer.WriteChunk(&out, chunk.Payload)
			if framer.terminalError != nil || framer.writeErr != nil {
				out.Reset()
				h.writeKeeperError(c, framer, errors.New("responses stream failed"))
				return
			}
			if !drain() {
				h.writeKeeperError(c, framer, errors.New("responses stream carried a receipt field"))
				return
			}
			if writeErr != nil {
				return
			}
		}
	}
}

// writeKeeperError refuses with the 412 while nothing is written. Otherwise it
// answers with a sanitized status, never an upstream body: as JSON before the
// stream starts, then as the stream's failure event.
func (h *OpenAIResponsesAPIHandler) writeKeeperError(c *gin.Context, framer *responsesSSEFramer, err error) {
	if errors.Is(err, keeperpin.ErrRefused) && !c.Writer.Written() {
		c.Data(http.StatusPreconditionFailed, "application/json", []byte(keeperpin.RefusalBody))
		return
	}
	status := handlers.ExecutionErrorMessage(err).StatusCode
	if status < 400 || status == http.StatusPreconditionFailed {
		status = http.StatusBadGateway
	}
	if retry := coreauth.SafeResponseHeaders(err).Get("Retry-After"); retry != "" && !c.Writer.Written() {
		c.Header("Retry-After", retry)
	}
	text := http.StatusText(status)
	if framer == nil || !c.Writer.Written() {
		h.WriteErrorResponse(c, &interfaces.ErrorMessage{StatusCode: status, Error: errors.New(text)})
		return
	}
	if framer.isCodexClient {
		_, _ = fmt.Fprintf(c.Writer, "\nevent: response.failed\ndata: %s\n\n", handlers.BuildOpenAIResponsesStreamFailedChunk(status, text, framer.dataFrames))
	} else {
		_, _ = fmt.Fprintf(c.Writer, "\nevent: error\ndata: %s\n\n", handlers.BuildOpenAIResponsesStreamErrorChunk(status, text, framer.dataFrames))
	}
	c.Writer.Flush()
}
