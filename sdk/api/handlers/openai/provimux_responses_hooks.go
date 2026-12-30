package openai

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/codexvideo"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// Provimux: what openai_responses_handlers.go calls. The keeper's own answers are in provimux_keeper_responses.go.

// handleGuardedResponses answers a request that carries a keeper's quote, and reports whether it did.
func (h *OpenAIResponsesAPIHandler) handleGuardedResponses(c *gin.Context, rawJSON []byte) bool {
	quote, guarded := keeperpin.RequestQuote(c.Request.Context())
	if !guarded {
		return false
	}
	// A hosted video requires multiple upstream calls outside the keeper proof.
	if _, video, _ := codexvideo.Reference(rawJSON); video {
		c.Data(http.StatusPreconditionFailed, "application/json", []byte(keeperpin.RefusalBody))
		return true
	}
	turn := h.ProvimuxKeeperTurn(c, rawJSON, keeperpin.Responses)
	body := h.prepareCodexRequestPayload(c, rawJSON)
	model := strings.Clone(ojson.GetBytesNoCopy(body, "model").String())
	h.handleKeeperResponses(c, turn, quote, model, body, ojson.GetBytesNoCopy(body, "stream").Type == ojson.True)
	return true
}

// provimuxFraming is what Provimux adds to the state of a responsesSSEFramer.
type provimuxFraming struct {
	terminalMaxOutputTokens bool
	provimuxNegotiated      bool
	provimuxCtx             context.Context
	// heldTerminal is a negotiated answer's successful terminal, kept until its receipt is written.
	heldTerminal []byte
	// onTerminal runs once, before a successful terminal is written or held.
	onTerminal func()
}

// responsesStreamEnd is the first end of a stream, which decides an observed keeper turn: a clean end after a delivered
// successful terminal records the answer.
type responsesStreamEnd struct{ ended, clean bool }

func (e *responsesStreamEnd) note(err error) {
	if !e.ended {
		e.ended, e.clean = true, err == nil
	}
}

// beginProvimux prepares the framer of an ordinary stream for its receipt and its observed keeper turn, and returns what
// the handler defers. A negotiated stream never completes early: its receipt needs the attempt's settled usage.
func (f *responsesSSEFramer) beginProvimux(c *gin.Context, cliCtx context.Context, end *responsesStreamEnd) func() {
	f.provimuxCtx = cliCtx
	if handlers.ProvimuxProtocolNegotiated(c) {
		f.provimuxNegotiated, f.canComplete = true, nil
	}
	turn := handlers.ObservedProvimuxKeeperTurn(c)
	if turn == nil {
		return func() {}
	}
	f.onTerminal = turn.Pending
	return func() {
		turn.Finish(end.clean && f.successfulTerminal() && f.writeErr == nil && len(f.heldTerminal) == 0 &&
			c.Request.Context().Err() == nil)
	}
}

// receiptPayload reports a receipt an upstream sent itself, which a negotiated client must not read as the gateway's.
func (f *responsesSSEFramer) receiptPayload(payload []byte) bool {
	return f != nil && f.provimuxNegotiated && handlers.IsProvimuxReceiptJSONPayload(payload)
}

// writeOrHoldFrame is writeResponsesSSEChunk, except that it holds a negotiated answer's successful terminal. A frame
// that follows a held terminal releases it.
func (f *responsesSSEFramer) writeOrHoldFrame(w io.Writer, frame []byte) error {
	if len(frame) == 0 {
		return nil
	}
	if onTerminal := f.onTerminal; onTerminal != nil && f.successfulTerminal() {
		f.onTerminal = nil
		onTerminal()
	}
	held := f.heldTerminal
	f.heldTerminal = nil
	if errWrite := writeResponsesSSEChunk(w, held); errWrite != nil {
		return errWrite
	}
	if f.shouldHoldTerminalForReceipt() {
		f.heldTerminal = append([]byte(nil), frame...)
		return nil
	}
	return writeResponsesSSEChunk(w, frame)
}

// writeWithHeldTerminal writes the output framed before the stream ended, and the held terminal behind it.
func (f *responsesSSEFramer) writeWithHeldTerminal(c *gin.Context, output []byte, withReceipt bool) error {
	if errWrite := writeResponsesSSEChunk(c.Writer, output); errWrite != nil {
		return errWrite
	}
	f.flushHeldTerminal(c, c.Writer, withReceipt)
	return f.writeErr
}

func (f *responsesSSEFramer) shouldHoldTerminalForReceipt() bool {
	return f != nil && f.provimuxNegotiated && f.successfulTerminal()
}

// successfulTerminal reports a terminal that finished the response: completed,
// or stopped only by max_output_tokens.
func (f *responsesSSEFramer) successfulTerminal() bool {
	if f == nil || f.terminalError != nil {
		return false
	}
	switch f.terminalEvent {
	case "response.completed", "response.done":
		return true
	case "response.incomplete":
		return f.terminalMaxOutputTokens
	default:
		return false
	}
}

// flushHeldTerminal writes the held terminal, behind its receipt if the answer succeeded.
func (f *responsesSSEFramer) flushHeldTerminal(c *gin.Context, w io.Writer, withReceipt bool) {
	if f == nil || len(f.heldTerminal) == 0 {
		return
	}
	held := f.heldTerminal
	f.heldTerminal = nil
	if f.writeErr != nil {
		return
	}
	if withReceipt && f.shouldHoldTerminalForReceipt() {
		if receipt := handlers.ProvimuxAnsweredAttemptSSE(c, f.provimuxCtx); len(receipt) > 0 {
			f.writeErr = writeResponsesSSEChunk(w, receipt)
			if f.writeErr != nil {
				return
			}
			handlers.NoteProvimuxReceiptWritten(c)
		}
	}
	f.writeErr = writeResponsesSSEChunk(w, held)
}

func responsesPayloadIsMaxOutputTokensIncomplete(payload []byte) bool {
	if len(payload) == 0 || !ojson.ValidBytes(payload) {
		return false
	}
	root := ojson.ParseBytes(payload)
	if !root.IsObject() {
		return false
	}
	var respResult ojson.Result
	typeCount, respCount := 0, 0
	invalid := false
	root.ForEach(func(key, value ojson.Result) bool {
		switch key.String() {
		case "type":
			typeCount++
			if typeCount > 1 || value.Type != ojson.String {
				invalid = true
				return false
			}
		case "error":
			if value.Type != ojson.Null {
				invalid = true
				return false
			}
		case "response":
			respCount++
			respResult = value
		}
		return true
	})
	if invalid || respCount != 1 || !respResult.IsObject() {
		return false
	}
	var detailsResult ojson.Result
	detailsCount := 0
	respResult.ForEach(func(key, value ojson.Result) bool {
		switch key.String() {
		case "error":
			if value.Type != ojson.Null {
				invalid = true
				return false
			}
		case "status":
			if value.Type != ojson.String {
				invalid = true
				return false
			}
			if st := strings.ToLower(strings.TrimSpace(value.String())); st != "" && st != "incomplete" {
				invalid = true
				return false
			}
		case "incomplete_details":
			detailsCount++
			detailsResult = value
		}
		return true
	})
	if invalid || detailsCount != 1 || !detailsResult.IsObject() {
		return false
	}
	reasonCount := 0
	reasonOK := false
	detailsResult.ForEach(func(key, value ojson.Result) bool {
		if key.String() == "reason" {
			reasonCount++
			reasonOK = value.Type == ojson.String && strings.TrimSpace(value.String()) == "max_output_tokens"
		}
		return true
	})
	return reasonCount == 1 && reasonOK
}
