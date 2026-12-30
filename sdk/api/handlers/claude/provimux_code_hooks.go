package claude

import (
	"context"
	"net/http"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// Provimux: what code_handlers.go calls. The keeper's own answers are in provimux_keeper_messages.go, the events of a
// negotiated stream in provimux_sse.go.

// handleGuardedMessages answers a request that carries a keeper's quote, and reports whether it did.
func (h *ClaudeCodeAPIHandler) handleGuardedMessages(c *gin.Context, rawJSON []byte) bool {
	quote, guarded := keeperpin.RequestQuote(c.Request.Context())
	if !guarded {
		return false
	}
	turn := h.ProvimuxKeeperTurn(c, rawJSON, keeperpin.Messages)
	body := rewriteClaudeDDModelInBody(rawJSON)
	stream := ojson.GetBytesNoCopy(body, "stream")
	h.handleKeeperMessages(c, turn, quote, ojson.GetBytesNoCopy(body, "model").String(), body, stream.Exists() && stream.Type != ojson.False)
	return true
}

// claudeProvimuxStream is what Provimux keeps of one Claude stream.
type claudeProvimuxStream struct {
	keeper            *keeperpin.SSE
	keeperCompleted   bool
	keeperWriteFailed bool
	provimuxSSE       *claudeProvimuxSSE // set on a protocol-3 negotiated request
}

func newClaudeProvimuxStreamState(c *gin.Context, cliCtx context.Context) *claudeSSEStreamState {
	state := &claudeSSEStreamState{trailingNewlines: 2}
	if handlers.ProvimuxProtocolNegotiated(c) {
		state.provimuxSSE = newClaudeProvimuxSSE(cliCtx)
	}
	return state
}

// deliverClaudeChunk observes one upstream chunk and writes it to the client: event by event on a negotiated request,
// whose message_stop waits for the receipt. It reports whether it wrote anything.
func (h *ClaudeCodeAPIHandler) deliverClaudeChunk(c *gin.Context, state *claudeSSEStreamState, chunk []byte) (wrote bool) {
	deliver := func(event []byte, hold bool) {
		state.observeKeeper(c, event)
		state.ObserveChunk(event)
		if state.policyRefusalErr != nil && !state.loggedTerminalError {
			h.LoggingAPIResponseError(c, state.policyRefusalErr)
			state.loggedTerminalError = true
		}
		if !hold {
			state.writeObserved(c.Writer, event)
			wrote = true
		}
	}
	if state.provimuxSSE != nil {
		state.provimuxSSE.feed(chunk, deliver)
	} else {
		deliver(chunk, false)
	}
	return wrote
}

// flushBufferedEvents delivers the event a negotiated stream ended in the middle of.
func (s *claudeSSEStreamState) flushBufferedEvents(c *gin.Context) {
	if s.provimuxSSE != nil {
		s.provimuxSSE.flushBuffered(func(event []byte, hold bool) {
			s.observeKeeper(c, event)
			s.ObserveChunk(event)
			if !hold {
				s.writeObserved(c.Writer, event)
			}
		})
	}
}

// dropReceipt writes the held message_stop of a stream that failed, without a receipt.
func (s *claudeSSEStreamState) dropReceipt(c *gin.Context) {
	if s.provimuxSSE != nil {
		_ = s.provimuxSSE.flushHeld(c.Writer, s, nil)
	}
}

// writeHeldStop writes the held message_stop of a stream that ended, behind the receipt of a successful answer.
func (s *claudeSSEStreamState) writeHeldStop(c *gin.Context) {
	if s.provimuxSSE == nil {
		return
	}
	var receipt []byte
	if !s.sawErrorEvent && s.policyRefusalErr == nil {
		receipt = handlers.ProvimuxAnsweredAttemptSSE(c, s.provimuxSSE.cliCtx)
	}
	if s.provimuxSSE.flushHeld(c.Writer, s, receipt) {
		handlers.NoteProvimuxReceiptWritten(c)
	}
}

// completeKeeper says whether the stream that just ended was a whole answer, for finishKeeper.
func (s *claudeSSEStreamState) completeKeeper() {
	s.keeperCompleted = s.keeper != nil && s.keeper.Complete(true)
}

// finishKeeper ends the observed keeper turn of a whole answer, as a success if it reached the client.
func (s *claudeSSEStreamState) finishKeeper(c *gin.Context) {
	if turn := handlers.ObservedProvimuxKeeperTurn(c); turn != nil && s.keeperCompleted {
		turn.Finish(!s.keeperWriteFailed && c.Request.Context().Err() == nil)
	}
}

// writeObservedBody writes an upstream's own body. Under a 200 it is an answer no keeper can prove, which clears the
// conversation's rows once delivered.
func writeObservedBody(c *gin.Context, status int, body []byte) {
	turn := handlers.ObservedProvimuxKeeperTurn(c)
	if status != http.StatusOK || turn == nil {
		_, _ = c.Writer.Write(body)
		return
	}
	turn.SetWinner(nil)
	turn.Pending()
	n, errWrite := c.Writer.Write(body)
	turn.Finish(errWrite == nil && n == len(body) && c.Request.Context().Err() == nil)
}
