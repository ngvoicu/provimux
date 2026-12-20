package keeperpin

import (
	"bytes"
	"io"
	"strconv"

	"github.com/MoeForge/moego/ojson"
)

// GeminiObject accepts one finished generateContent answer of the Gemini API:
// its one candidate stopped or reached its output limit, it states its usage,
// and it holds no error, no blocked prompt and no receipt field.
func GeminiObject(raw []byte) bool {
	value, ok := Object(raw)
	if !ok {
		return false
	}
	finished, failed := geminiAnswer(value)
	return finished && !failed && value.Get("usageMetadata").IsObject()
}

// geminiAnswer reads one generateContent object, whole or streamed. failed is
// true for an error, a blocked prompt, a receipt field, any number of
// candidates but one, and a finish other than STOP or MAX_TOKENS (SAFETY,
// RECITATION, a malformed call, an unspecified one); finished is true once the
// candidate states a successful finish.
func geminiAnswer(value ojson.Result) (finished, failed bool) {
	if value.Get("error").Exists() || value.Get("promptFeedback.blockReason").Exists() || carriesReceipt(value) {
		return false, true
	}
	if usage := value.Get("usageMetadata"); usage.Exists() && !usage.IsObject() {
		return false, true
	}
	candidates := value.Get("candidates")
	if !candidates.Exists() {
		return false, false
	}
	if !candidates.IsArray() || len(candidates.Array()) != 1 || !candidates.Get("0").IsObject() {
		return false, true
	}
	reason := candidates.Get("0.finishReason")
	if !reason.Exists() {
		return false, false
	}
	if reason.Type != ojson.String || (reason.String() != "STOP" && reason.String() != "MAX_TOKENS") {
		return false, true
	}
	return true, false
}

// geminiEventLimit bounds the bytes of one event, as the line of a Responses
// stream is bounded.
const geminiEventLimit = 52_428_800

// GeminiStream proves a streamGenerateContent answer (alt=sse) from the decoded
// upstream bytes as the Gemini executor reads them, to their end: every event
// is one object of the answer, one event states a successful finish and none
// follows it, an event states the usage, and the stream ends cleanly. The
// executor reads to EOF, so Wire.ValidTerminal holds the verdict once it has.
// A failure is final: nothing read later clears it.
type GeminiStream struct {
	io.ReadCloser
	Wire                         *Wire
	line, data                   []byte
	event                        string
	candidate                    *uint64
	hasData                      bool
	finished, usage, failed, eof bool
}

func (r *GeminiStream) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	for chunk := p[:n]; len(chunk) > 0 && !r.failed; {
		newline := bytes.IndexByte(chunk, '\n')
		if newline < 0 {
			r.line = append(r.line, chunk...)
			r.failed = len(r.line)+len(r.data) > geminiEventLimit
			break
		}
		r.line = append(r.line, chunk[:newline]...)
		chunk = chunk[newline+1:]
		r.observe(bytes.TrimSuffix(r.line, []byte("\r")))
		r.line = r.line[:0]
	}
	switch {
	case err == io.EOF:
		if !r.failed {
			if len(r.line) > 0 {
				r.observe(bytes.TrimSuffix(r.line, []byte("\r")))
			}
			r.dispatch()
		}
		r.line, r.data = nil, nil
		r.eof = true
	case err != nil:
		r.failed = true
	}
	r.Wire.ValidTerminal.Store(r.eof && r.finished && r.usage && !r.failed)
	return n, err
}

func (r *GeminiStream) observe(line []byte) {
	if len(line) == 0 {
		r.dispatch()
		return
	}
	if line[0] == ':' {
		return
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "data":
		if r.hasData {
			r.data = append(r.data, '\n')
		}
		r.data = append(r.data, value...)
		r.hasData = true
		r.failed = len(r.data) > geminiEventLimit
	case "event":
		r.event = string(value)
	case "id", "retry":
	default:
		r.failed = true
	}
}

// dispatch judges the event whose data lines end at a blank line or at EOF.
func (r *GeminiStream) dispatch() {
	event := r.event
	r.event = ""
	if !r.hasData {
		return
	}
	value, ok := Object(r.data)
	r.data, r.hasData = r.data[:0], false
	if !ok || r.finished || (event != "" && event != "message") {
		r.failed = true
		return
	}
	finished, failed := geminiAnswer(value)
	if failed || !r.sameCandidate(value) {
		r.failed = true
		return
	}
	r.finished = finished
	r.usage = r.usage || value.Get("usageMetadata").IsObject()
}

// A metadata-only event does not choose a candidate. An omitted index on a
// candidate means zero, including after a chunk that named another index.
func (r *GeminiStream) sameCandidate(value ojson.Result) bool {
	candidates := value.Get("candidates")
	if !candidates.Exists() {
		return true
	}
	var index uint64
	if field := candidates.Get("0.index"); field.Exists() {
		n, err := strconv.ParseUint(field.Raw, 10, 31)
		if err != nil {
			return false
		}
		index = n
	}
	if r.candidate == nil {
		r.candidate = new(index)
	}
	return *r.candidate == index
}
