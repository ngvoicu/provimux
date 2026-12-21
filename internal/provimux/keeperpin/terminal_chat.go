package keeperpin

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

// ChatCompletionObject judges the upstream JSON before the Responses
// translator can manufacture a completed answer.
func ChatCompletionObject(raw []byte) bool {
	var s ChatCompletionStream
	return s.accept(raw) && s.finish != "" && s.usage
}

// ChatCompletionStream observes the compat executor's raw scanner lines.
// A finish may be followed by one usage-only frame, then [DONE] and EOF.
type ChatCompletionStream struct {
	Wire                *Wire
	finish              string // the finish_reason as sent, "" until the answer finished
	usage, done, failed bool
	data, event         bool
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
		return s.finish != "" && usage.IsObject()
	}
	if choice.Get("index").Raw != "0" {
		return false
	}
	reason := choice.Get("finish_reason").Raw
	if s.finish != "" {
		return usage.IsObject() && s.Wire != nil && s.Wire.Host == OpenRouterHost && reason == s.finish && emptyDelta(choice.Get("delta"))
	}
	switch reason {
	case "", "null":
		return !s.usage
	case `"stop"`, `"length"`, `"tool_calls"`:
		s.finish = strings.Clone(reason)
		return true
	}
	return false
}

// emptyDelta accepts the choice of OpenRouter's usage frame, which repeats the
// finish with a delta of no content where OpenAI sends no choice.
func emptyDelta(delta ojson.Result) bool {
	empty := delta.IsObject()
	delta.ForEach(func(key, value ojson.Result) bool {
		empty = key.String() == "role" || value.Raw == `""` || value.Raw == "null" || value.Raw == "[]"
		return empty
	})
	return empty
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
	if s == nil || s.failed || !s.done || s.finish == "" || !s.usage {
		return
	}
	for scanner.Scan() {
		if len(scanner.Bytes()) != 0 {
			return
		}
	}
	s.Wire.ValidTerminal.Store(scanner.Err() == nil)
}
