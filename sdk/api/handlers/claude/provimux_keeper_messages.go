package claude

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/httpwire"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func (h *ClaudeCodeAPIHandler) handleKeeperMessages(c *gin.Context, turn *coreauth.KeeperTurn, quote keeperpin.Quote, model string, body []byte, stream bool) {
	ctx, cancel := h.GetContextWithCancel(h, c, context.Background())
	defer cancel()
	released := make(chan struct{})
	type outcome struct {
		result coreauth.KeeperResult
		err    error
	}
	ready := make(chan outcome, 1)
	alt := h.GetAlt(c)
	go func() {
		result, err := h.ExecuteProvimuxKeeperMessages(ctx, turn, quote, model, body, alt, stream, func() { close(released) })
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
				h.writeKeeperError(c, completed.err, stream)
				return
			}
			result := completed.result
			logging.OfferGinCPAAuthStatement(c, result.Statement)
			if stream {
				headers = h.keeperResponseHeaders(result.Stream.Headers)
				h.forwardKeeperStream(c, ctx, result, commitStream, ping, ticker, stopTicker)
				return
			}
			h.writeKeeperMessage(c, ctx, result)
			return
		}
	}
}

func (h *ClaudeCodeAPIHandler) keeperResponseHeaders(headers http.Header) http.Header {
	if !handlers.PassthroughHeadersEnabled(h.CurrentConfig()) {
		return nil
	}
	out := handlers.FilterUpstreamHeaders(headers)
	for _, field := range []string{"Content-Type", "Content-Encoding", "Content-Length", "Content-Md5", "Digest", "Etag"} {
		out.Del(field)
	}
	return out
}

func (h *ClaudeCodeAPIHandler) writeKeeperMessage(c *gin.Context, ctx context.Context, result coreauth.KeeperResult) {
	body := result.Response.Payload
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			h.writeKeeperError(c, err, false)
			return
		}
		defer func() { _ = gz.Close() }()
		body, err = io.ReadAll(gz)
		if err != nil {
			h.writeKeeperError(c, err, false)
			return
		}
	}
	if result.Winner == nil || !result.Winner.Wire.ValidTerminal.Load() || !keeperpin.Message(body) || ctx.Err() != nil {
		h.writeKeeperError(c, errors.New("unverified Claude Message"), false)
		return
	}
	stamped, err := keeperpin.Stamp(body, result.Winner.Marker, result.Billing)
	if err != nil {
		h.writeKeeperError(c, err, false)
		return
	}
	handlers.WriteUpstreamHeaders(c.Writer.Header(), h.keeperResponseHeaders(result.Response.Headers))
	c.Header("Content-Type", "application/json")
	handlers.ConfirmAnswer(c)
	stamped, hasReceipt := handlers.ProvimuxAttachAnsweredAttemptJSON(c, ctx, stamped)
	if n, errWrite := c.Writer.Write(stamped); errWrite == nil && n == len(stamped) && ctx.Err() == nil {
		if hasReceipt {
			handlers.NoteProvimuxReceiptWritten(c)
		}
		result.Finish()
	}
}

func (h *ClaudeCodeAPIHandler) forwardKeeperStream(c *gin.Context, ctx context.Context, result coreauth.KeeperResult, commit, ping func(), preFirst <-chan time.Time, stopPreFirst func()) {
	defer stopPreFirst()
	var state keeperpin.SSE
	var writeErr error
	var ticker <-chan time.Time
	stop, reset := func() {}, func() {}
	defer func() { stop() }()
	started := false
	forward := func(frame []byte) {
		if writeErr != nil {
			return
		}
		if !started {
			started = true
			stopPreFirst()
			preFirst = nil
			ticker, stop, reset = handlers.NewStreamingKeepAliveTickerWithReset(handlers.StreamingKeepAliveInterval(h.CurrentConfig()))
		}
		commit()
		handlers.ConfirmAnswer(c)
		_, writeErr = c.Writer.Write(frame)
		c.Writer.Flush()
		reset()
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
				if result.Winner == nil || !result.Winner.Wire.ValidTerminal.Load() || !state.Complete(false) || ctx.Err() != nil {
					h.writeKeeperError(c, errors.New("unverified Claude stream"), true)
					return
				}
				stamped, err := keeperpin.Stamp(state.Terminal(), result.Winner.Marker, result.Billing)
				if err != nil {
					h.writeKeeperError(c, err, true)
					return
				}
				if handlers.ProvimuxProtocolNegotiated(c) {
					if receipt := handlers.ProvimuxAnsweredAttemptSSE(c, ctx); len(receipt) > 0 {
						forward(receipt)
						if writeErr == nil {
							handlers.NoteProvimuxReceiptWritten(c)
						}
					}
				}
				forward(fmt.Appendf(nil, "event: message_stop\ndata: %s\n\n", stamped))
				if writeErr == nil && ctx.Err() == nil {
					result.Finish()
				}
				return
			}
			if chunk.Err != nil || chunk.Incomplete {
				err := chunk.Err
				if err == nil {
					err = errors.New("incomplete Claude stream")
				}
				h.writeKeeperError(c, err, true)
				return
			}
			state.Feed(chunk.Payload, forward)
			if writeErr != nil {
				return
			}
		}
	}
}

func (h *ClaudeCodeAPIHandler) writeKeeperError(c *gin.Context, err error, stream bool) {
	if errors.Is(err, keeperpin.ErrRefused) && !c.Writer.Written() {
		c.Data(http.StatusPreconditionFailed, "application/json", []byte(keeperpin.RefusalBody))
		return
	}
	// The attempted error cannot reuse an upstream body, reserved code or
	// redirect. Keep the upstream status where it has normal error semantics.
	status := handlers.ExecutionErrorMessage(err).StatusCode
	if status < 400 || status == http.StatusPreconditionFailed {
		status = http.StatusBadGateway
	}
	safe := &interfaces.ErrorMessage{StatusCode: status, Error: errors.New(http.StatusText(status))}
	if retry := coreauth.SafeResponseHeaders(err).Get("Retry-After"); retry != "" && !c.Writer.Written() {
		c.Header("Retry-After", retry)
	}
	if stream && c.Writer.Written() {
		payload, _ := json.Marshal(h.toClaudeError(safe))
		_, _ = fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", payload)
		c.Writer.Flush()
		return
	}
	h.WriteErrorResponse(c, safe)
}

// onKeeperResponseFinish hands delivery off to the writer that drains the body.
func onKeeperResponseFinish(w http.ResponseWriter, finish func(error)) bool {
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

func (s *claudeSSEStreamState) observeKeeper(c *gin.Context, chunk []byte) {
	turn := handlers.ObservedProvimuxKeeperTurn(c)
	if turn == nil {
		return
	}
	if s.keeper == nil {
		s.keeper = &keeperpin.SSE{}
	}
	s.keeper.Feed(chunk, nil)
	if s.keeper.Pending() || s.keeper.Complete(true) {
		turn.Pending()
	}
}

func (s *claudeSSEStreamState) writeObserved(w io.Writer, data []byte) {
	n, err := w.Write(data)
	s.keeperWriteFailed = s.keeperWriteFailed || err != nil || n != len(data)
}

func (s *claudeSSEStreamState) flushObserved(c *gin.Context, flusher http.Flusher) {
	if handlers.ObservedProvimuxKeeperTurn(c) == nil {
		flusher.Flush()
		return
	}
	err := httpwire.FlushResponse(c.Writer)
	s.keeperWriteFailed = s.keeperWriteFailed || err != nil
}
