package keeperpin

import (
	"bufio"
	"strings"
	"testing"
	"testing/iotest"
)

const openRouterMarker = `"cache_control":{"type":"ephemeral"}`
const openRouterFixture = `{"model":"anthropic/claude-haiku-5.5","messages":[{"role":"user","content":[{"type":"text","text":"hi",` + openRouterMarker + `}]}]}`

func TestOpenRouterWire(t *testing.T) {
	session := []string{"session"}
	for _, good := range []string{
		openRouterFixture,
		strings.Replace(openRouterFixture, `{"model"`, `{"n":1,"model"`, 1),
		strings.Replace(openRouterFixture, "claude-haiku-5.5", "claude-haiku-5.5:free", 1),
		// A tool can name an argument as a routing field does.
		strings.Replace(openRouterFixture, `{"model"`, `{"tools":[{"type":"function","function":{"name":"f","parameters":{"properties":{"provider":{},"models":{},"route":{}}}}}],"model"`, 1),
	} {
		if _, terms, ok := OpenRouterWire([]byte(good), session); !ok || terms != (Terms{SessionID: "session"}) {
			t.Errorf("refused %s: %+v", good, terms)
		}
	}
	for _, sessions := range [][]string{nil, {""}, {"session", "session"}} {
		if _, _, ok := OpenRouterWire([]byte(openRouterFixture), sessions); ok {
			t.Errorf("accepted sessions %q", sessions)
		}
	}
	for _, model := range []string{"auto", "openrouter/auto", "openrouter/pareto-code", "openai/gpt-6.2-sol:nitro", "openai/gpt-6.2-sol:floor",
		"openai/gpt-6.2-sol:online", "@preset/fixture", "openai/gpt-6.2-sol@preset/fixture"} {
		if _, _, ok := OpenRouterWire([]byte(strings.Replace(openRouterFixture, "anthropic/claude-haiku-5.5", model, 1)), session); ok {
			t.Errorf("accepted model %s", model)
		}
	}
	for _, marker := range []string{
		`"cache":1`, `"cache_control":{"type":"ephemeral","ttl":"5m"}`, `"cache_control":{"type":"ephemeral","ttl":"1h"}`,
		`"cache_control":{"type":"ephemeral","scope":"global"}`, `"cache_control":null`, `"cache_control":{}`,
		openRouterMarker + `},{"type":"text","text":"more","cache_control":{"type":"ephemeral","ttl":"1h"}`,
	} {
		if _, _, ok := OpenRouterWire([]byte(strings.Replace(openRouterFixture, openRouterMarker, marker, 1)), session); ok {
			t.Errorf("accepted marker %s", marker)
		}
	}
	const function = `{"type":"function","function":{"name":"f"}}`
	withTools := func(tools string) []byte {
		return []byte(strings.Replace(openRouterFixture, "{", `{"tools":`+tools+",", 1))
	}
	for _, tools := range []string{`[]`, `[` + function + `]`, `[` + function + `,{"type":"function","function":{"name":"g"},` + openRouterMarker + `}]`} {
		if _, _, ok := OpenRouterWire(withTools(tools), session); !ok {
			t.Errorf("refused tools %s", tools)
		}
	}
	for _, tool := range []string{
		`{"type":"openrouter:web_search"}`, `{"type":"web_search"}`, `{"type":"openrouter:web_search","function":{"name":"f"}}`,
		`{"function":{"name":"f"}}`, `{"type":null}`, `{"type":1}`, `{"type":["function"]}`, `{"type":"Function"}`,
		`null`, `"function"`, `[` + function + `]`,
	} {
		for _, tools := range []string{`[` + tool + `]`, `[` + tool + `,` + function + `]`, `[` + function + `,` + tool + `]`} {
			if _, _, ok := OpenRouterWire(withTools(tools), session); ok {
				t.Errorf("accepted tools %s", tools)
			}
		}
	}
	for _, tools := range []string{`null`, `{}`, function, `"function"`} {
		if _, _, ok := OpenRouterWire(withTools(tools), session); ok {
			t.Errorf("accepted tools %s", tools)
		}
	}
	for _, field := range []string{`"session_id":"other"`, `"session_id":null`} {
		if _, _, ok := OpenRouterWire([]byte(strings.Replace(openRouterFixture, "{", "{"+field+",", 1)), session); ok {
			t.Errorf("accepted %s", field)
		}
	}
}

// What a client asks for and what a payload rule writes are refused alike.
func TestOpenRouterRefusedFields(t *testing.T) {
	const input = `{"model":"alias","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	if _, ok := OpenRouterPayload([]byte(input)); !ok {
		t.Fatal("refused a plain request")
	}
	if _, ok := OpenRouterPayload([]byte(strings.Replace(input, `"text":"hi"`, `"text":"hi",`+openRouterMarker, 1))); ok {
		t.Error("accepted a client's own cache marker")
	}
	for _, field := range []string{
		`"prompt_cache_options":{"ttl":"12h"}`, `"prompt_cache_options":{"ttl":"30m"}`, `"prompt_cache_options":{}`, `"prompt_cache_retention":"24h"`,
		`"metadata":{"prompt_cache_breakpoint":{}}`, `"previous_response_id":"old"`, `"service_tier":"auto"`,
		`"n":0`, `"n":2`, `"n":"1"`, `"n":null`,
		`"provider":{"order":["openai"]}`, `"provider":{}`, `"provider":null`, `"models":["other/model"]`, `"plugins":[{"id":"web"}]`,
		`"preset":"@preset/fixture"`, `"preset":null`, `"route":"sort"`,
	} {
		if _, ok := OpenRouterPayload([]byte(strings.Replace(input, "{", "{"+field+",", 1))); ok {
			t.Errorf("payload accepted %s", field)
		}
		if _, _, ok := OpenRouterWire([]byte(strings.Replace(openRouterFixture, "{", "{"+field+",", 1)), []string{"session"}); ok {
			t.Errorf("wire accepted %s", field)
		}
	}
}

// OpenRouter ends a stream with a usage frame that repeats the finished choice
// without content (its streaming guide, "The final usage chunk").
func TestOpenRouterStream(t *testing.T) {
	const comment = ": OPENROUTER PROCESSING\r\n\r\n"
	const delta = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}` + "\r\n\r\n"
	const stop = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop","native_finish_reason":"stop"}]}` + "\r\n\r\n"
	const usage = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop","native_finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":1,"cost":0.1}}` + "\r\n\r\n"
	const done = "data: [DONE]\r\n\r\n"
	valid := func(host, stream string) bool {
		s := &ChatCompletionStream{Wire: &Wire{Host: host}}
		scanner := bufio.NewScanner(iotest.OneByteReader(strings.NewReader(stream)))
		for !s.done && scanner.Scan() {
			s.Observe(scanner.Bytes())
		}
		s.Finish(scanner)
		return s.Wire.ValidTerminal.Load()
	}
	for name, good := range map[string]string{
		"documented":       comment + delta + comment + stop + usage + done,
		"finish and usage": delta + usage + done,
		"OpenAI's own":     delta + stop + `data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":1}}` + "\n\n" + done,
		"tool calls":       strings.ReplaceAll(delta+stop+usage+done, `"stop"`, `"tool_calls"`),
	} {
		if !valid(OpenRouterHost, good) {
			t.Errorf("refused %s", name)
		}
	}
	for name, bad := range map[string]string{
		"duplicate usage":      delta + stop + usage + usage + done,
		"usage after both":     delta + usage + usage + done,
		"finish repeated":      delta + stop + stop + usage + done,
		"another finish":       delta + stop + strings.Replace(usage, `"finish_reason":"stop"`, `"finish_reason":"length"`, 1) + done,
		"no finish on usage":   delta + stop + strings.Replace(usage, `"finish_reason":"stop"`, `"finish_reason":null`, 1) + done,
		"content on usage":     delta + stop + strings.Replace(usage, `"content":""`, `"content":"more"`, 1) + done,
		"tool call on usage":   delta + stop + strings.Replace(usage, `"content":""`, `"tool_calls":[{"index":0}]`, 1) + done,
		"second usage choice":  delta + stop + strings.Replace(usage, `"index":0`, `"index":1`, 1) + done,
		"provider error":       delta + strings.Replace(stop, `"choices"`, `"error":{"code":502},"choices"`, 1) + usage + done,
		"error finish":         delta + strings.ReplaceAll(stop+usage, `"stop"`, `"error"`) + done,
		"missing done":         delta + stop + usage,
		"missing usage":        delta + stop + done,
		"upstream receipt":     delta + stop + strings.Replace(usage, `"cost"`, `"provimux_account":"a","cost"`, 1) + done,
		"frame after the done": delta + stop + usage + done + delta,
	} {
		if valid(OpenRouterHost, bad) {
			t.Errorf("accepted %s", name)
		}
	}
	if valid(MoonshotHost, delta+stop+usage+done) {
		t.Error("Moonshot's stream may not repeat the finish")
	}
}
