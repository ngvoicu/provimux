package responses

import (
	"context"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

const cacheWriteRequest = `{"model":"anthropic/claude-haiku-5.5"}`

// openRouterUsage is the usage object OpenRouter sends, with the token counts of one answer.
func openRouterUsage(prompt, output, cached, written, reasoning int) string {
	return fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d,"cost":0.001,"is_byok":false,`+
		`"prompt_tokens_details":{"cached_tokens":%d,"cache_write_tokens":%d,"audio_tokens":0,"video_tokens":0},`+
		`"cost_details":{"upstream_inference_cost":0.001},`+
		`"completion_tokens_details":{"reasoning_tokens":%d,"image_tokens":0,"audio_tokens":0}}`,
		prompt, output, prompt+output, cached, written, reasoning)
}

// openRouterStream has the shape of an OpenRouter stream: comments first, then a finish without
// usage, then the same finish again in the usage chunk.
func openRouterStream(finish, usage string) []string {
	chunk := func(delta, finishReason, more string) string {
		return `data: {"id":"gen-1","object":"chat.completion.chunk","created":1,"model":"anthropic/claude-haiku-5.5","provider":"Example",` +
			`"choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finishReason + `}]` + more + `}`
	}
	finish = `"` + finish + `"`
	return []string{
		`: OPENROUTER PROCESSING`,
		`: OPENROUTER PROCESSING`,
		chunk(`{"content":"READY","role":"assistant"}`, `null`, ``),
		chunk(`{"content":"","role":"assistant","reasoning":null}`, finish, ``),
		chunk(`{"content":"","role":"assistant"}`, finish, `,"usage":`+usage),
		`data: [DONE]`,
	}
}

// streamTerminal feeds a stream to the translator and returns its one terminal event.
func streamTerminal(t *testing.T, lines []string, param *any) (string, ojson.Result) {
	t.Helper()
	var name string
	var terminal ojson.Result
	count := 0
	for _, line := range lines {
		for _, out := range ConvertOpenAIChatCompletionsResponseToOpenAIResponses(context.Background(), "", []byte(cacheWriteRequest), nil, []byte(line), param) {
			event, data := parseOpenAIResponsesSSEEvent(t, out)
			if event == "response.completed" || event == "response.incomplete" {
				name, terminal = event, data
				count++
			}
		}
	}
	if count != 1 {
		t.Fatalf("terminal events = %d, want 1", count)
	}
	return name, terminal
}

func TestChatCompletionsCacheWriteTokensReachResponsesUsage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		finish  string
		usage   string
		status  string
		details string
	}{
		{"first turn writes the prompt", "stop", openRouterUsage(30767, 202, 0, 30763, 198), "completed", `{"cached_tokens":0,"cache_write_tokens":30763}`},
		{"later turn reads and writes", "stop", openRouterUsage(33013, 829, 32246, 763, 380), "completed", `{"cached_tokens":32246,"cache_write_tokens":763}`},
		{"write in an answer cut at max_tokens", "length", openRouterUsage(33013, 16, 32246, 763, 16), "incomplete", `{"cached_tokens":32246,"cache_write_tokens":763}`},
		{"refresh that writes nothing", "length", openRouterUsage(32250, 16, 32246, 0, 16), "incomplete", `{"cached_tokens":32246}`},
		{"implicit cache reports zero writes", "stop", openRouterUsage(34023, 42, 32256, 0, 39), "completed", `{"cached_tokens":32256}`},
		{"upstream without the field", "stop", `{"prompt_tokens":8,"completion_tokens":1,"total_tokens":9,"prompt_tokens_details":{"cached_tokens":4}}`, "completed", `{"cached_tokens":4}`},
	} {
		check := func(t *testing.T, response ojson.Result) {
			t.Helper()
			if got := response.Get("status").String(); got != tc.status {
				t.Errorf("status = %q, want %q", got, tc.status)
			}
			if got := response.Get("usage.input_tokens_details").Raw; got != tc.details {
				t.Errorf("input_tokens_details = %s, want %s", got, tc.details)
			}
			// input_tokens keeps counting the cached and written tokens, as the Responses API does.
			for responses, chat := range map[string]string{"input_tokens": "prompt_tokens", "output_tokens": "completion_tokens", "total_tokens": "total_tokens"} {
				if got, want := response.Get("usage."+responses).Int(), ojson.Get(tc.usage, chat).Int(); got != want {
					t.Errorf("%s = %d, want %d", responses, got, want)
				}
			}
		}
		t.Run(tc.name+"/stream", func(t *testing.T) {
			var param any
			event, terminal := streamTerminal(t, openRouterStream(tc.finish, tc.usage), &param)
			if event != "response."+tc.status {
				t.Errorf("terminal event = %q, want %q", event, "response."+tc.status)
			}
			check(t, terminal.Get("response"))
		})
		t.Run(tc.name+"/non-stream", func(t *testing.T) {
			body := `{"id":"gen-1","object":"chat.completion","created":1,"model":"anthropic/claude-haiku-5.5","provider":"Example",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":"READY"},"finish_reason":"` + tc.finish + `"}],"usage":` + tc.usage + `}`
			check(t, ojson.ParseBytes(ConvertOpenAIChatCompletionsResponseToOpenAIResponsesNonStream(context.Background(), "", []byte(cacheWriteRequest), nil, []byte(body), nil)))
		})
	}
}

func TestChatCompletionsCacheWriteTokensResetForNewStream(t *testing.T) {
	var param any
	_, first := streamTerminal(t, openRouterStream("stop", openRouterUsage(30767, 202, 0, 30763, 198)), &param)
	if got := first.Get("response.usage.input_tokens_details.cache_write_tokens").Int(); got != 30763 {
		t.Fatalf("first stream cache_write_tokens = %d, want 30763", got)
	}

	// A finished state ignores further chunks. Reopen it so that the next chunk starts a new response.
	st := param.(*oaiToResponsesState)
	st.Started, st.CompletedEmitted = false, false
	_, second := streamTerminal(t, openRouterStream("stop", `{"prompt_tokens":8,"completion_tokens":1,"total_tokens":9}`), &param)
	if got := second.Get("response.usage.input_tokens_details").Raw; got != `{"cached_tokens":0}` {
		t.Fatalf("second stream input_tokens_details = %s, want only cached_tokens 0", got)
	}
}
