package claude

import (
	"bytes"
	"context"
	"io"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

type claudeProvimuxSSE struct {
	cliCtx   context.Context
	buf      bytes.Buffer
	heldStop []byte
}

func newClaudeProvimuxSSE(cliCtx context.Context) *claudeProvimuxSSE {
	return &claudeProvimuxSSE{cliCtx: cliCtx}
}

func claudeSSEEventLen(b []byte) int {
	lf := bytes.Index(b, []byte("\n\n"))
	crlf := bytes.Index(b, []byte("\r\n\r\n"))
	switch {
	case lf < 0:
		if crlf < 0 {
			return 0
		}
		return crlf + 4
	case crlf < 0:
		return lf + 2
	case lf < crlf:
		return lf + 2
	default:
		return crlf + 4
	}
}

func claudeSSEEventParts(ev []byte) (eventName string, data []byte) {
	var dataParts [][]byte
	for _, rawLine := range bytes.Split(ev, []byte("\n")) {
		line := bytes.TrimSpace(bytes.TrimRight(rawLine, "\r"))
		if len(line) == 0 {
			continue
		}
		if bytes.HasPrefix(line, []byte("event:")) {
			eventName = strings.TrimSpace(string(line[len("event:"):]))
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			payload := bytes.TrimSpace(line[len("data:"):])
			if len(payload) > 0 {
				dataParts = append(dataParts, payload)
			}
		}
	}
	if len(dataParts) > 0 {
		data = bytes.Join(dataParts, []byte("\n"))
	}
	return eventName, data
}

func claudeSSEEventNameAndType(ev []byte) (eventName, payloadType string) {
	eventName, joined := claudeSSEEventParts(ev)
	if len(joined) > 0 && ojson.ValidBytes(joined) {
		payloadType = ojson.GetBytesNoCopy(joined, "type").String()
	}
	return eventName, payloadType
}

func isProvimuxReceiptSSEEvent(ev []byte) bool {
	eventName, joined := claudeSSEEventParts(ev)
	return eventName == handlers.ProvimuxAnsweredAttemptEvent || handlers.IsProvimuxReceiptJSONPayload(joined)
}

func isClaudeMessageStopSSEEvent(ev []byte) bool {
	eventName, payloadType := claudeSSEEventNameAndType(ev)
	return eventName == "message_stop" || payloadType == "message_stop"
}

// feed buffers incoming bytes into complete SSE events, drops any upstream
// provimux.answered_attempt events, and retains at most a single message_stop
// frame until normal stream closure.
func (p *claudeProvimuxSSE) feed(chunk []byte, onEvent func(ev []byte, hold bool)) {
	if len(chunk) == 0 {
		return
	}
	p.buf.Write(chunk)
	data := p.buf.Bytes()
	consumed := 0
	for {
		n := claudeSSEEventLen(data[consumed:])
		if n == 0 {
			break
		}
		ev := append([]byte(nil), data[consumed:consumed+n]...)
		consumed += n
		p.dispatchEvent(ev, onEvent)
	}
	if consumed > 0 {
		remaining := append([]byte(nil), data[consumed:]...)
		p.buf.Reset()
		p.buf.Write(remaining)
	}
}

func (p *claudeProvimuxSSE) flushBuffered(onEvent func(ev []byte, hold bool)) {
	if p.buf.Len() == 0 {
		return
	}
	ev := append([]byte(nil), p.buf.Bytes()...)
	p.buf.Reset()
	p.dispatchEvent(ev, onEvent)
}

func (p *claudeProvimuxSSE) dispatchEvent(ev []byte, onEvent func(ev []byte, hold bool)) {
	if isProvimuxReceiptSSEEvent(ev) {
		return
	}
	if isClaudeMessageStopSSEEvent(ev) {
		if len(p.heldStop) > 0 {
			prev := p.heldStop
			p.heldStop = nil
			onEvent(prev, false)
		}
		p.heldStop = ev
		onEvent(ev, true)
		return
	}
	if len(p.heldStop) > 0 {
		prev := p.heldStop
		p.heldStop = nil
		onEvent(prev, false)
	}
	onEvent(ev, false)
}

func (p *claudeProvimuxSSE) flushHeld(w io.Writer, state *claudeSSEStreamState, receipt []byte) bool {
	if len(p.heldStop) == 0 {
		return false
	}
	receiptWritten := false
	if len(receipt) > 0 {
		state.ensureSSEEventBoundary(w)
		n, err := w.Write(receipt)
		state.keeperWriteFailed = state.keeperWriteFailed || err != nil || n != len(receipt)
		receiptWritten = err == nil && n == len(receipt)
		state.trailingNewlines = 2
	}
	state.ensureSSEEventBoundary(w)
	state.writeObserved(w, p.heldStop)
	state.trailingNewlines = advanceClaudeSSENewlineCount(state.trailingNewlines, p.heldStop)
	p.heldStop = nil
	return receiptWritten
}
