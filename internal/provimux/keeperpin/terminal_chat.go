package keeperpin

import (
	"bufio"
	"bytes"
	"strconv"

	"github.com/MoeForge/moego/ojson"
)

// ChatCompletionObject judges the upstream JSON before the Responses
// translator can manufacture a completed answer.
func ChatCompletionObject(raw []byte) bool {
	var s ChatCompletionStream
	return s.accept(raw) && s.finished && s.usage
}

// ChatCompletionStream observes the compat executor's raw scanner lines.
// A finish may be followed by one usage-only frame, then [DONE] and EOF.
type ChatCompletionStream struct {
	Wire                          *Wire
	finished, usage, done, failed bool
	data, event                   bool
}

func (s *ChatCompletionStream) accept(raw []byte) bool {
	value, ok := Object(raw)
	if !ok || hasField(value, "error", receipt, billingReceipt, answeredReceipt) {
		return false
	}
	choices := value.Get("choices")
	if !choices.IsArray() || len(choices.Array()) > 1 {
		return false
	}
	usage := value.Get("usage")
	if usage.Exists() && usage.Type != ojson.Null {
		if s.usage || !usage.IsObject() {
			return false
		}
		for _, key := range []string{"prompt_tokens", "completion_tokens"} {
			if _, err := strconv.ParseUint(usage.Get(key).Raw, 10, 63); err != nil {
				return false
			}
		}
		s.usage = true
	}
	choice := choices.Get("0")
	if !choice.Exists() {
		return s.finished && usage.IsObject()
	}
	if s.finished || choice.Get("index").Raw != "0" {
		return false
	}
	switch reason := choice.Get("finish_reason"); reason.Raw {
	case "", "null":
		return !s.usage
	case `"stop"`, `"length"`, `"tool_calls"`:
		s.finished = true
		return true
	}
	return false
}

// Observe accepts one JSON object per SSE data line, including CRLF frames.
// It never sees the synthetic [DONE] the translator may receive at EOF.
func (s *ChatCompletionStream) Observe(line []byte) {
	if s == nil || s.failed {
		return
	}
	if len(line) == 0 {
		s.data, s.event = false, false
		return
	}
	if s.done {
		s.failed = true
		return
	}
	field, raw, _ := bytes.Cut(line, []byte(":"))
	raw = bytes.TrimPrefix(raw, []byte(" "))
	switch string(field) {
	case "", "id", "retry":
	case "event":
		s.failed = s.event || !bytes.Equal(raw, []byte("message"))
		s.event = true
	case "data":
		if s.data {
			s.failed = true
			return
		}
		s.data = true
		if bytes.Equal(raw, []byte("[DONE]")) {
			s.done = true
			return
		}
		s.failed = !s.accept(raw)
	default:
		s.failed = true
	}
}

// Finish checks for trailing data and read errors. The executor normally
// stops at [DONE], which by itself cannot establish a clean end of stream.
func (s *ChatCompletionStream) Finish(scanner *bufio.Scanner) {
	if s == nil || s.failed || !s.done || !s.finished || !s.usage {
		return
	}
	for scanner.Scan() {
		if len(scanner.Bytes()) != 0 {
			return
		}
	}
	s.Wire.ValidTerminal.Store(scanner.Err() == nil)
}
