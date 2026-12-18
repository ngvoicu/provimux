package keeperpin

import (
	"bytes"
	"io"
	"strconv"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/clienterror"
)

// The receipt fields only this gateway writes: the stamp on a keeper Message's
// terminal, and the protocol-3 receipt on a Responses answer
// (handlers.ProvimuxAnsweredAttemptField).
const (
	receipt         = "provimux_account"
	billingReceipt  = "provimux_billing_mode"
	answeredReceipt = "provimux_answered_attempt"
)

// carriesReceipt reports whether an upstream object already holds a receipt field.
func carriesReceipt(value ojson.Result) bool {
	return value.Get(receipt).Exists() || value.Get(billingReceipt).Exists()
}

// carriesResponsesReceipt also counts the receipt a Responses answer carries.
func carriesResponsesReceipt(value ojson.Result) bool {
	return carriesReceipt(value) || value.Get(answeredReceipt).Exists()
}

// ResponsesFramesCarryReceipt reports whether a data line of the SSE frames
// holds a receipt field, on the event or on the response it carries. A guarded
// stream forwards no such frame.
func ResponsesFramesCarryReceipt(frames []byte) bool {
	for line := range bytes.SplitSeq(frames, []byte("\n")) {
		data, ok := bytes.CutPrefix(bytes.TrimSuffix(line, []byte("\r")), []byte("data:"))
		if !ok {
			continue
		}
		if value, isObject := Object(bytes.TrimPrefix(data, []byte(" "))); isObject &&
			(carriesResponsesReceipt(value) || carriesResponsesReceipt(value.Get("response"))) {
			return true
		}
	}
	return false
}

func successfulStop(result ojson.Result) bool {
	switch result.String() {
	case "end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn":
		return result.Type == ojson.String
	default:
		return false
	}
}

func Message(raw []byte) bool {
	msg, ok := Object(raw)
	_, refusal := clienterror.ClaudePolicyRefusalMessage(raw)
	return ok && !refusal && msg.Get("type").String() == "message" && msg.Get("role").String() == "assistant" &&
		msg.Get("id").Type == ojson.String && msg.Get("id").String() != "" &&
		msg.Get("model").Type == ojson.String && msg.Get("model").String() != "" &&
		msg.Get("content").IsArray() && msg.Get("usage").IsObject() && successfulStop(msg.Get("stop_reason")) &&
		!msg.Get("error").Exists() && !carriesReceipt(msg)
}

// Stamp writes the answering account's marker and the billing mode this answer
// stated ("included" or "usage_credits"; null when it stated none) on a
// verified terminal.
func Stamp(raw []byte, marker string, billing *string) ([]byte, error) {
	doc := ojson.NewDoc(raw)
	if err := doc.Set(receipt, marker); err != nil {
		return nil, err
	}
	var err error
	if billing == nil {
		err = doc.SetRaw(billingReceipt, "null")
	} else {
		err = doc.Set(billingReceipt, *billing)
	}
	if err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

// SSE accepts complete frames, including a terminal split over reader chunks.
// Forward receives only nonterminal frames. A stop remains private until EOF.
type SSE struct {
	frame                    []byte
	lineStart                int
	started, stopped, failed bool
	reason                   bool
	stop                     []byte
	bare                     bool
	openBlocks               map[uint64]struct{}
}

func (s *SSE) Complete(allowBare bool) bool {
	return !s.failed && ((s.stopped && len(s.frame) == 0) ||
		(allowBare && (s.bare || (!s.started && Message(bytes.TrimSpace(s.frame))))))
}

func (s *SSE) Terminal() []byte { return s.stop }
func (s *SSE) Pending() bool    { return s.stopped || s.bare }

func (s *SSE) Feed(chunk []byte, forward func([]byte)) {
	for len(chunk) > 0 && !s.failed {
		newline := bytes.IndexByte(chunk, '\n')
		n := len(chunk)
		if newline >= 0 {
			n = newline + 1
		}
		if len(s.frame)+n > 52_428_800 {
			s.failed = true
			return
		}
		s.frame = append(s.frame, chunk[:n]...)
		chunk = chunk[n:]
		if newline < 0 {
			break
		}
		line := s.frame[s.lineStart:]
		s.lineStart = len(s.frame)
		if bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n")) {
			terminal := s.observeFrame()
			if !terminal && !s.failed && forward != nil {
				forward(s.frame)
			}
			s.frame = s.frame[:0]
			s.lineStart = 0
		}
	}
}

func (s *SSE) observeFrame() bool {
	var event []byte
	var data [][]byte
	for line := range bytes.SplitSeq(s.frame, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			if event != nil {
				s.failed = true
			}
			event = value
		case "data":
			data = append(data, value)
		default:
			if bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) && !s.started && !s.bare && Message(line) {
				s.bare = true
			} else if !bytes.Equal(field, []byte("id")) && !bytes.Equal(field, []byte("retry")) {
				s.failed = true
			}
		}
	}
	if len(data) == 0 && event == nil {
		return false
	}
	raw := bytes.Join(data, []byte("\n"))
	value, ok := Object(raw)
	kind := value.Get("type")
	_, refusal := clienterror.ClaudePolicyRefusalMessage(raw)
	if !ok || refusal || kind.Type != ojson.String || string(event) != kind.String() || carriesReceipt(value) ||
		value.Get("error").Exists() || kind.String() == "error" || failedStop(value.Get("stop_reason")) ||
		failedStop(value.Get("delta.stop_reason")) {
		s.failed = true
		return false
	}
	if kind.String() == "ping" {
		return false
	}
	if s.stopped || s.bare {
		s.failed = true
		return false
	}
	switch kind.String() {
	case "message_start":
		msg := value.Get("message")
		id := msg.Get("id")
		_, refusedMessage := clienterror.ClaudePolicyRefusalMessage([]byte(msg.Raw))
		initialStop := msg.Get("stop_reason")
		if s.started || refusedMessage || (initialStop.Exists() && initialStop.Raw != "null") || msg.Get("error").Exists() ||
			msg.Get("type").String() != "message" || msg.Get("role").String() != "assistant" || id.Type != ojson.String || id.String() == "" || msg.Get("model").Type != ojson.String || msg.Get("model").String() == "" || carriesReceipt(msg) {
			s.failed = true
		}
		s.started = true
	case "message_delta":
		reason := value.Get("delta.stop_reason")
		if reason.Exists() && reason.Raw != "null" {
			if s.reason || !successfulStop(reason) {
				s.failed = true
			}
			s.reason = true
		}
	case "message_stop":
		if !s.started || !s.reason || len(s.openBlocks) != 0 || value.Get("stop_reason").Exists() || value.Get("delta").Exists() {
			s.failed = true
		}
		s.stopped = true
		s.stop = raw
		return true
	case "content_block_start", "content_block_delta", "content_block_stop":
		index := value.Get("index")
		block, err := strconv.ParseUint(index.Raw, 10, 64)
		_, open := s.openBlocks[block]
		switch {
		case s.reason || index.Type != ojson.Number || err != nil:
			s.failed = true
		case kind.String() == "content_block_start":
			if open {
				s.failed = true
			} else {
				if s.openBlocks == nil {
					s.openBlocks = make(map[uint64]struct{})
				}
				s.openBlocks[block] = struct{}{}
			}
		case !open:
			s.failed = true
		case kind.String() == "content_block_stop":
			delete(s.openBlocks, block)
		}
	default:
		s.failed = true
	}
	if !s.started {
		s.failed = true
	}
	return false
}

func failedStop(reason ojson.Result) bool {
	return reason.Exists() && reason.Raw != "null" && !successfulStop(reason)
}

// StreamReader sees the decoded upstream bytes before the executor normalizes
// line endings or reconstructs provider events.
type StreamReader struct {
	io.Reader
	Wire      *Wire
	AllowBare bool
	sse       SSE
	failed    bool
}

func (r *StreamReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.sse.Feed(p[:n], nil)
	if err != nil && err != io.EOF {
		r.failed = true
	}
	if err == io.EOF {
		r.finish()
	}
	return n, err
}

// FinishOrdinary checks the bytes already observed through message_stop. The
// unguarded executor ends at that protocol boundary without reading again.
func (r *StreamReader) FinishOrdinary() {
	r.finish()
}

func (r *StreamReader) finish() {
	r.Wire.ValidTerminal.Store(!r.failed && r.sse.Complete(r.AllowBare))
}

// ResponseObject accepts one finished Responses object: completed, or stopped
// only by max_output_tokens. A guarded JSON answer never arrives capped: the
// executor reports it incomplete and the keeper fails it, so a capped keeper
// refresh streams. An object that already holds a receipt field is refused, as
// a Message holding one is.
func ResponseObject(raw []byte) bool {
	resp, ok := Object(raw)
	return ok && finishedResponse(resp)
}

func finishedResponse(resp ojson.Result) bool {
	id, model, status := resp.Get("id"), resp.Get("model"), resp.Get("status")
	if !resp.IsObject() || resp.Get("object").String() != "response" || id.Type != ojson.String || id.String() == "" ||
		model.Type != ojson.String || model.String() == "" || !resp.Get("output").IsArray() || status.Type != ojson.String {
		return false
	}
	if failure := resp.Get("error"); (failure.Exists() && failure.Type != ojson.Null) || carriesResponsesReceipt(resp) {
		return false
	}
	switch status.String() {
	case "completed":
		return true
	case "incomplete":
		reason := resp.Get("incomplete_details.reason")
		return reason.Type == ojson.String && reason.String() == "max_output_tokens"
	}
	return false
}

// ResponsesStream proves a Responses SSE answer from the decoded upstream bytes,
// line by line as the Codex executor reads them: event names agree with the
// data types, no error event, and one finished terminal with no data after it.
// The executor stops reading at the terminal, so Wire.ValidTerminal holds the
// verdict on every line read so far. A failure is final: nothing read later
// clears it.
type ResponsesStream struct {
	io.ReadCloser
	Wire             *Wire
	line             []byte
	event            string
	terminal, failed bool
}

func (r *ResponsesStream) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	for chunk := p[:n]; len(chunk) > 0 && !r.failed; {
		newline := bytes.IndexByte(chunk, '\n')
		if newline < 0 {
			r.line = append(r.line, chunk...)
			if len(r.line) > 52_428_800 {
				r.failed = true
			}
			break
		}
		r.line = append(r.line, chunk[:newline]...)
		chunk = chunk[newline+1:]
		r.observe(bytes.TrimSuffix(r.line, []byte("\r")))
		r.line = r.line[:0]
	}
	if err == io.EOF && len(r.line) > 0 {
		if !r.failed {
			r.observe(bytes.TrimSuffix(r.line, []byte("\r")))
		}
		r.line = nil
	} else if err != nil && err != io.EOF {
		r.failed = true
	}
	r.Wire.ValidTerminal.Store(r.terminal && !r.failed)
	return n, err
}

func (r *ResponsesStream) observe(line []byte) {
	if len(line) == 0 {
		r.event = ""
		return
	}
	if line[0] == ':' {
		return
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "event":
		if r.event != "" || len(value) == 0 {
			r.failed = true
		}
		r.event = string(value)
	case "data":
		r.observeData(value)
	case "id", "retry":
	default:
		r.failed = true
	}
}

func (r *ResponsesStream) observeData(raw []byte) {
	if bytes.Equal(raw, []byte("[DONE]")) {
		return
	}
	value, ok := Object(raw)
	kind := value.Get("type")
	if !ok || r.terminal || kind.Type != ojson.String || (r.event != "" && r.event != kind.String()) {
		r.failed = true
		return
	}
	if failure := value.Get("error"); (failure.Exists() && failure.Type != ojson.Null) ||
		carriesResponsesReceipt(value) || carriesResponsesReceipt(value.Get("response")) {
		r.failed = true
		return
	}
	switch kind.String() {
	case "error", "response.failed", "response.error", "response.done":
		r.failed = true
	case "response.completed", "response.incomplete":
		r.terminal = finishedResponse(value.Get("response"))
		if !r.terminal {
			r.failed = true
		}
	}
}
