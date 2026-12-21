package keeperpin

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestChatCompletionObject(t *testing.T) {
	const good = `{"choices":[{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":1}}`
	for _, reason := range []string{"stop", "length", "tool_calls"} {
		if !ChatCompletionObject([]byte(strings.Replace(good, "stop", reason, 1))) {
			t.Errorf("refused %s", reason)
		}
	}
	for _, bad := range []string{
		"{}", good + good, strings.Replace(good, `"index":0`, `"index":1`, 1),
		strings.Replace(good, `"index":0`, `"index":0,"index":0`, 1),
		strings.Replace(good, "stop", "content_filter", 1),
		strings.Replace(good, `"stop"`, "null", 1),
		strings.Replace(good, `"usage"`, `"other"`, 1),
		strings.Replace(good, `"prompt_tokens":12`, `"prompt_tokens":"12"`, 1),
		strings.Replace(good, `"index":0`, `"index":0,"error":null`, 1),
		strings.Replace(good, `"index":0`, `"index":0,"message":{"provimux_answered_attempt":{}}`, 1),
		strings.Replace(good, `"index":0`, `"index":0},{"index":0`, 1),
	} {
		if ChatCompletionObject([]byte(bad)) {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestChatCompletionStream(t *testing.T) {
	const delta = "data: " + `{"choices":[{"index":0,"finish_reason":null}],"usage":null}` + "\r\n\r\n"
	const stop = "data: " + `{"choices":[{"index":0,"finish_reason":"stop"}]}` + "\n\n"
	const usage = "data: " + `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":1}}` + "\n\n"
	const done = "data: [DONE]\n\n"
	const good = delta + stop + usage + done
	valid := func(reader io.Reader) bool {
		s := &ChatCompletionStream{Wire: &Wire{}}
		scanner := bufio.NewScanner(iotest.OneByteReader(reader))
		for scanner.Scan() {
			s.Observe(scanner.Bytes())
			if s.done && len(scanner.Bytes()) == 0 {
				break
			}
		}
		s.Finish(scanner)
		return s.Wire.ValidTerminal.Load()
	}
	if !valid(strings.NewReader(good)) {
		t.Fatal("refused split stream")
	}
	for _, bad := range []string{
		delta + stop + usage, delta + usage + done, delta + stop + done,
		stop + stop + usage + done, stop + usage + delta + done, good + done, good + delta,
		"event: error\n" + good, "data: {}\n\n" + good,
		"data: {\"error\":{}}\n\n" + good, "data: {\"provimux_account\":null}\n\n" + good,
		strings.Replace(good, "stop", "content_filter", 1),
		strings.Replace(good, `"index":0`, `"index":1`, 1),
	} {
		if valid(strings.NewReader(bad)) {
			t.Errorf("accepted %s", bad)
		}
	}
	if valid(io.MultiReader(strings.NewReader(good), iotest.ErrReader(errors.New("stream reset")))) {
		t.Error("accepted read failure after DONE")
	}
}
