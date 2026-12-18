package keeperpin

import (
	"io"
	"strings"
	"testing"
)

func responsesObject(status, extra string) string {
	return `{"id":"resp_1","object":"response","model":"gpt-5.5","status":"` + status + `"` + extra + `,"output":[]}`
}

func TestResponseObject(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want bool
	}{
		"completed":                   {responsesObject("completed", ""), true},
		"capped by max_output_tokens": {responsesObject("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`), true},
		"cut by the content filter":   {responsesObject("incomplete", `,"incomplete_details":{"reason":"content_filter"}`), false},
		"incomplete without a reason": {responsesObject("incomplete", ""), false},
		"failed":                      {responsesObject("failed", ""), false},
		"null error":                  {responsesObject("completed", `,"error":null`), true},
		"an error":                    {responsesObject("completed", `,"error":{"code":"server_error"}`), false},
		"another object":              {strings.Replace(responsesObject("completed", ""), `"response"`, `"chat.completion"`, 1), false},
		"no id":                       {strings.Replace(responsesObject("completed", ""), `"id":"resp_1",`, "", 1), false},
		"duplicate status":            {responsesObject("completed", `,"status":"failed"`), false},
		"no output":                   {strings.Replace(responsesObject("completed", ""), `,"output":[]`, "", 1), false},
		"not an object":               {`[]`, false},
		"an upstream receipt":         {responsesObject("completed", `,"provimux_answered_attempt":{"account":"foreign"}`), false},
		"an upstream billing stamp":   {responsesObject("completed", `,"provimux_billing_mode":null`), false},
		"an upstream account stamp":   {responsesObject("completed", `,"provimux_account":"foreign"`), false},
	} {
		if got := ResponseObject([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: ResponseObject = %v, want %v", name, got, tc.want)
		}
	}
}

// sevenBytes hands a stream over in reads of seven bytes, as a slow upstream would.
type sevenBytes struct{ data string }

func (r *sevenBytes) Read(b []byte) (int, error) {
	if r.data == "" {
		return 0, io.EOF
	}
	n := copy(b[:min(7, len(b))], r.data)
	r.data = r.data[n:]
	return n, nil
}

func (*sevenBytes) Close() error { return nil }

func TestResponsesStream(t *testing.T) {
	event := func(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }
	created := event("response.created", `{"type":"response.created","response":`+responsesObject("in_progress", "")+`}`)
	completed := event("response.completed", `{"type":"response.completed","response":`+responsesObject("completed", "")+`}`)
	capped := event("response.incomplete", `{"type":"response.incomplete","response":`+responsesObject("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`)+`}`)
	for name, tc := range map[string]struct {
		stream string
		want   bool
	}{
		"completed":                  {created + completed, true},
		"completed over CRLF":        {strings.ReplaceAll(created+completed, "\n", "\r\n"), true},
		"capped":                     {created + capped, true},
		"data lines without names":   {"data: " + `{"type":"response.completed","response":` + responsesObject("completed", "") + "}\n\n", true},
		"comment, id and DONE":       {": keep-alive\n\nid: 1\n" + created + completed + "data: [DONE]\n\n", true},
		"no terminal":                {created, false},
		"event name disagrees":       {strings.Replace(created+completed, "event: response.completed", "event: response.created", 1), false},
		"error event":                {created + event("error", `{"type":"error","error":{"code":"server_error"}}`) + completed, false},
		"failed":                     {created + event("response.failed", `{"type":"response.failed","response":`+responsesObject("failed", "")+`}`), false},
		"a failed terminal response": {created + event("response.completed", `{"type":"response.completed","response":`+responsesObject("failed", "")+`}`), false},
		"data after the terminal":    {created + completed + created, false},
		"a second terminal":          {created + completed + completed, false},
		"an unknown field":           {created + "retry: 10\nfoo: bar\n" + completed, false},
		"a body that is not JSON":    {created + "data: {\n\n" + completed, false},
		"terminal at EOF over CRLF":  {created + strings.TrimSuffix(strings.ReplaceAll(completed, "\n", "\r\n"), "\n\r\n"), true},
		"a terminal with a receipt": {created + event("response.completed", `{"type":"response.completed","response":`+
			responsesObject("completed", `,"provimux_billing_mode":"included"`)+`}`), false},
		"a receipt beside the terminal response": {created + event("response.completed", `{"type":"response.completed","provimux_billing_mode":null,"response":`+
			responsesObject("completed", "")+`}`), false},
		"a receipt on the created response": {event("response.created", `{"type":"response.created","response":`+
			responsesObject("in_progress", `,"provimux_answered_attempt":{"account":"foreign"}`)+`}`) + completed, false},
		"a receipt on a delta": {created + event("response.output_text.delta", `{"type":"response.output_text.delta","delta":"ok","provimux_account":"foreign"}`) + completed, false},
	} {
		wire := &Wire{}
		reader := &ResponsesStream{ReadCloser: &sevenBytes{data: tc.stream}, Wire: wire}
		if _, err := io.ReadAll(reader); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := wire.ValidTerminal.Load(); got != tc.want {
			t.Errorf("%s: ValidTerminal = %v, want %v", name, got, tc.want)
		}
	}
}

// The executor stops reading at the terminal: the verdict holds on every read.
func TestResponsesStreamVerdictWithoutEOF(t *testing.T) {
	wire := &Wire{}
	created := "event: response.created\ndata: {\"type\":\"response.created\"}\n\n"
	terminal := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + responsesObject("completed", "") + "}\n\n"
	reader := &ResponsesStream{ReadCloser: &sevenBytes{data: created + terminal + "event: response.created\n"}, Wire: wire}
	buf := make([]byte, 7)
	for read := 0; read < len(created+terminal); {
		n, err := reader.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		read += n
	}
	if !wire.ValidTerminal.Load() {
		t.Fatal("a delivered terminal is not valid before EOF")
	}
}

// A failure is final. A line over the limit fails the stream before EOF, and a
// valid terminal in that same unterminated line must not clear the failure.
func TestResponsesStreamFailureIsFinal(t *testing.T) {
	terminal := `data: {"type":"response.completed","response":` +
		responsesObject("completed", `,"instructions":"`+strings.Repeat("a", 52_428_800)+`"`) + "}"
	wire := &Wire{}
	reader := &ResponsesStream{ReadCloser: io.NopCloser(strings.NewReader(terminal)), Wire: wire}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	if !reader.failed || wire.ValidTerminal.Load() {
		t.Fatalf("an oversized terminal line at EOF: failed=%v ValidTerminal=%v", reader.failed, wire.ValidTerminal.Load())
	}

	failed := &ResponsesStream{Wire: &Wire{}, failed: true}
	failed.observeData([]byte(`{"type":"response.completed","response":` + responsesObject("completed", "") + `}`))
	if !failed.failed {
		t.Fatal("a valid terminal cleared an earlier failure")
	}
}

// ResponsesFramesCarryReceipt finds a receipt field wherever a frame can hold one.
func TestResponsesFramesCarryReceipt(t *testing.T) {
	for name, tc := range map[string]struct {
		frames string
		want   bool
	}{
		"clean frames":               {"event: response.created\ndata: {\"type\":\"response.created\",\"response\":" + responsesObject("in_progress", "") + "}\n\n", false},
		"a comment and DONE":         {": keep-alive\n\ndata: [DONE]\n\n", false},
		"the receipt event's fields": {"event: provimux.answered_attempt\ndata: {\"type\":\"provimux.answered_attempt\",\"account\":\"a\",\"billing_mode\":null}\n\n", false},
		"a stamp on the event":       {"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\",\"provimux_billing_mode\":null}\n\n", true},
		"a stamp over CRLF":          {"event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"provimux_account\":\"x\"}\r\n\r\n", true},
		"a receipt on the response":  {"data: {\"type\":\"response.created\",\"response\":" + responsesObject("in_progress", `,"provimux_answered_attempt":{}`) + "}\n\n", true},
		"a later frame":              {"data: {\"type\":\"response.created\"}\n\ndata: {\"type\":\"response.in_progress\",\"provimux_billing_mode\":\"included\"}\n\n", true},
	} {
		if got := ResponsesFramesCarryReceipt([]byte(tc.frames)); got != tc.want {
			t.Errorf("%s: ResponsesFramesCarryReceipt = %v, want %v", name, got, tc.want)
		}
	}
}
