package keeperpin

import (
	"io"
	"strings"
	"testing"
)

const geminiUsage = `"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1,"totalTokenCount":9}`

// geminiAnswerObject is a generateContent answer whose candidate ends with
// finish ("" for none), with extra members after its usage.
func geminiAnswerObject(finish, extra string) string {
	candidate := `{"content":{"role":"model","parts":[{"text":"ok"}]},"index":0`
	if finish != "" {
		candidate += `,"finishReason":"` + finish + `"`
	}
	return `{"candidates":[` + candidate + `}],` + geminiUsage + extra + `,"modelVersion":"gemini-3.8-flash"}`
}

func TestGeminiObject(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want bool
	}{
		"stopped":                    {geminiAnswerObject("STOP", ""), true},
		"capped by maxOutputTokens":  {geminiAnswerObject("MAX_TOKENS", ""), true},
		"stopped by safety":          {geminiAnswerObject("SAFETY", ""), false},
		"stopped by recitation":      {geminiAnswerObject("RECITATION", ""), false},
		"a malformed function call":  {geminiAnswerObject("MALFORMED_FUNCTION_CALL", ""), false},
		"an unspecified finish":      {geminiAnswerObject("FINISH_REASON_UNSPECIFIED", ""), false},
		"no finish":                  {geminiAnswerObject("", ""), false},
		"a finish that is no string": {strings.Replace(geminiAnswerObject("STOP", ""), `"STOP"`, `1`, 1), false},
		"no usage":                   {strings.Replace(geminiAnswerObject("STOP", ""), geminiUsage+",", "", 1), false},
		"usage that is no object":    {strings.Replace(geminiAnswerObject("STOP", ""), geminiUsage, `"usageMetadata":[]`, 1), false},
		"no candidates":              {`{` + geminiUsage + `}`, false},
		"empty candidates":           {`{"candidates":[],` + geminiUsage + `}`, false},
		"two candidates": {strings.Replace(geminiAnswerObject("STOP", ""), `"index":0,"finishReason":"STOP"}`,
			`"index":0,"finishReason":"STOP"},{"index":1,"finishReason":"STOP"}`, 1), false},
		"a blocked prompt":   {geminiAnswerObject("STOP", `,"promptFeedback":{"blockReason":"SAFETY"}`), false},
		"an error":           {geminiAnswerObject("STOP", `,"error":{"code":500,"status":"INTERNAL"}`), false},
		"a duplicate member": {geminiAnswerObject("STOP", `,"modelVersion":"another"`), false},
		"an account stamp":   {geminiAnswerObject("STOP", `,"provimux_account":"a.aaaaaaaaaaaaaaaaaaaa"`), false},
		"not JSON":           {`{"candidates":`, false},
		"an array":           {`[` + geminiAnswerObject("STOP", "") + `]`, false},
		"invalid UTF-8":      {strings.Replace(geminiAnswerObject("STOP", ""), "ok", "o\xffk", 1), false},
	} {
		if got := GeminiObject([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: GeminiObject = %v, want %v", name, got, tc.want)
		}
	}
}

func geminiEvent(data string) string { return "data: " + data + "\r\n\r\n" }

func TestGeminiStream(t *testing.T) {
	delta := geminiEvent(`{"candidates":[{"content":{"role":"model","parts":[{"text":"o"}]},"index":0}],"modelVersion":"gemini-3.8-flash"}`)
	stopped := geminiEvent(geminiAnswerObject("STOP", ""))
	capped := geminiEvent(geminiAnswerObject("MAX_TOKENS", ""))
	for name, tc := range map[string]struct {
		stream string
		want   bool
	}{
		"stopped":                  {delta + stopped, true},
		"message event":            {"event: message\r\n" + delta + stopped, true},
		"empty event":              {"event:\r\n" + stopped, true},
		"event reset on blank":     {"event: ignored\r\n\r\n" + stopped, true},
		"error before STOP":        {"event: error\r\n" + geminiEvent(`{"code":503,"message":"error"}`) + stopped, false},
		"STOP under error":         {"event: error\r\n" + stopped, false},
		"other named event":        {"event: other\r\n" + stopped, false},
		"candidate changed":        {strings.Replace(delta, `"index":0`, `"index":1`, 1) + stopped, false},
		"same nonzero index":       {strings.ReplaceAll(delta+stopped, `"index":0`, `"index":1`), true},
		"implicit zero":            {strings.Replace(delta, `,"index":0`, "", 1) + stopped, true},
		"changed to implicit zero": {strings.Replace(delta, `"index":0`, `"index":1`, 1) + strings.Replace(stopped, `"index":0,`, "", 1), false},
		"invalid index":            {strings.Replace(delta, `"index":0`, `"index":"0"`, 1) + stopped, false},
		"capped":                   {delta + capped, true},
		"the finish alone":         {stopped, true},
		"over LF":                  {strings.ReplaceAll(delta+stopped, "\r\n", "\n"), true},
		"terminal at EOF":          {delta + strings.TrimSuffix(stopped, "\r\n\r\n"), true},
		"a comment and an id":      {": keep-alive\r\n\r\nid: 1\r\n" + delta + stopped, true},
		"one event on two lines":   {delta + "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\"}],\r\ndata: " + geminiUsage + "}\r\n\r\n", true},
		"usage on an earlier event": {geminiEvent(`{"candidates":[{"content":{"parts":[{"text":"o"}]},"index":0}],`+geminiUsage+`}`) +
			geminiEvent(`{"candidates":[{"content":{"parts":[{"text":""}]},"index":0,"finishReason":"STOP"}]}`), true},
		"no finish":                {delta, false},
		"no usage":                 {delta + geminiEvent(`{"candidates":[{"index":0,"finishReason":"STOP"}]}`), false},
		"an empty stream":          {"", false},
		"stopped by safety":        {delta + geminiEvent(geminiAnswerObject("SAFETY", "")), false},
		"stopped by recitation":    {delta + geminiEvent(geminiAnswerObject("RECITATION", "")), false},
		"an in-band error":         {delta + geminiEvent(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`) + stopped, false},
		"a blocked prompt":         {geminiEvent(`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},` + geminiUsage + `}`), false},
		"an event after the end":   {delta + stopped + delta, false},
		"a second finish":          {delta + stopped + stopped, false},
		"a body that is not JSON":  {delta + "data: {\r\n\r\n" + stopped, false},
		"a duplicate member":       {delta + geminiEvent(geminiAnswerObject("STOP", `,"modelVersion":"another"`)), false},
		"an unknown field":         {delta + "foo: bar\r\n" + stopped, false},
		"a DONE marker":            {delta + stopped + "data: [DONE]\r\n\r\n", false},
		"two candidates on a step": {geminiEvent(`{"candidates":[{"index":0},{"index":1}]}`) + stopped, false},
	} {
		wire := &Wire{}
		reader := &GeminiStream{ReadCloser: &sevenBytes{data: tc.stream}, Wire: wire}
		if raw, err := io.ReadAll(reader); err != nil || string(raw) != tc.stream {
			t.Fatalf("%s: stream changed or read failed: %v", name, err)
		}
		if got := wire.ValidTerminal.Load(); got != tc.want {
			t.Errorf("%s: ValidTerminal = %v, want %v", name, got, tc.want)
		}
	}
}

// The verdict needs the stream's clean end: a delivered finish is not valid
// before EOF, and a read error fails it.
func TestGeminiStreamNeedsCleanEOF(t *testing.T) {
	stopped := geminiEvent(geminiAnswerObject("STOP", ""))
	wire := &Wire{}
	reader := &GeminiStream{ReadCloser: io.NopCloser(strings.NewReader(stopped)), Wire: wire}
	buf := make([]byte, len(stopped))
	if n, err := io.ReadFull(reader, buf); err != nil || n != len(stopped) {
		t.Fatalf("read %d, %v", n, err)
	}
	if wire.ValidTerminal.Load() {
		t.Fatal("a finish is valid before EOF")
	}
	if _, err := reader.Read(buf); err != io.EOF || !wire.ValidTerminal.Load() {
		t.Fatalf("at EOF: err=%v ValidTerminal=%v", err, wire.ValidTerminal.Load())
	}

	broken := &Wire{}
	reader = &GeminiStream{ReadCloser: io.NopCloser(io.MultiReader(strings.NewReader(stopped), iotestErrReader{})), Wire: broken}
	if _, err := io.ReadAll(reader); err == nil || broken.ValidTerminal.Load() {
		t.Fatalf("a read error: err=%v ValidTerminal=%v", err, broken.ValidTerminal.Load())
	}
}

type iotestErrReader struct{}

func (iotestErrReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// A failure is final: an oversized event fails the stream, and a valid finish
// read later does not clear it.
func TestGeminiStreamFailureIsFinal(t *testing.T) {
	oversized := "data: " + strings.Repeat("a", geminiEventLimit) + "\r\n\r\n" + geminiEvent(geminiAnswerObject("STOP", ""))
	wire := &Wire{}
	reader := &GeminiStream{ReadCloser: io.NopCloser(strings.NewReader(oversized)), Wire: wire}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	if !reader.failed || wire.ValidTerminal.Load() {
		t.Fatalf("an oversized event: failed=%v ValidTerminal=%v", reader.failed, wire.ValidTerminal.Load())
	}
}

// An upstream Gemini answer that already holds any receipt field this gateway
// writes is refused, whole or streamed, on any event.
func TestGeminiAnswerCarriesNoReceipt(t *testing.T) {
	for _, field := range []string{
		`"provimux_account":"a.aaaaaaaaaaaaaaaaaaaa"`, `"provimux_billing_mode":"included"`, `"provimux_answered_attempt":{"account":"foreign"}`,
	} {
		if GeminiObject([]byte(geminiAnswerObject("STOP", ","+field))) {
			t.Errorf("an answer carrying an upstream %s was accepted", field)
		}
		for name, stream := range map[string]string{
			"on the finish": geminiEvent(geminiAnswerObject("STOP", ","+field)),
			"on a step": geminiEvent(`{"candidates":[{"content":{"parts":[{"text":"o"}]},"index":0}],`+field+`}`) +
				geminiEvent(geminiAnswerObject("STOP", "")),
		} {
			wire := &Wire{}
			if _, err := io.ReadAll(&GeminiStream{ReadCloser: &sevenBytes{data: stream}, Wire: wire}); err != nil || wire.ValidTerminal.Load() {
				t.Errorf("%s %s: err=%v ValidTerminal=%v", field, name, err, wire.ValidTerminal.Load())
			}
		}
	}
}
