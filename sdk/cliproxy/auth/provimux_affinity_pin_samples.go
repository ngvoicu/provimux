package auth

import (
	"encoding/json"
	"strings"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// provimuxAffinityPinSamples: every way the selector names a conversation in its session cache.
// Explicit ids from each header and body field upstream reads (with parents, forks, subagents and
// the prompt-cache key with its conversation alias), the execution session, the derived identity
// and the first-message hashes of each request format; then what an entry does over time: reuse
// and refresh, a result, an expiry, a failure, eviction at capacity.
func provimuxAffinityPinSamples() []ProvimuxAffinityPinSample {
	const model = "Pin-Model(high)"
	pick := func(headers map[string]string, body string, metadata map[string]string) ProvimuxAffinityPinStep {
		return ProvimuxAffinityPinStep{Op: "pick", Model: model, Format: string(sdktranslator.FormatOpenAI), Headers: headers, Body: body, Metadata: metadata}
	}
	pickFormat := func(format sdktranslator.Format, body string) ProvimuxAffinityPinStep {
		return ProvimuxAffinityPinStep{Op: "pick", Model: model, Format: string(format), Body: body}
	}
	h := func(pairs ...string) map[string]string {
		out := map[string]string{}
		for i := 0; i+1 < len(pairs); i += 2 {
			out[pairs[i]] = pairs[i+1]
		}
		return out
	}
	chat := `{"model":"m","messages":[{"role":"system","content":"pin system"},{"role":"user","content":"pin first question"},{"role":"assistant","content":"pin answer"},{"role":"user","content":"pin second question"}]}`
	chatOne := `{"model":"m","messages":[{"role":"user","content":"pin only question"}]}`
	claudeBody := `{"model":"m","system":[{"type":"text","text":"pin system"}],"messages":[{"role":"user","content":"pin first question"},{"role":"assistant","content":"pin answer"},{"role":"user","content":"pin second question"}]}`
	geminiBody := `{"systemInstruction":{"parts":[{"text":"pin system"}]},"contents":[{"role":"user","parts":[{"text":"pin first question"}]},{"role":"model","parts":[{"text":"pin answer"}]},{"role":"user","parts":[{"text":"pin second question"}]}]}`
	responsesBody := `{"model":"m","instructions":"pin system","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"pin first question"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"pin answer"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"pin second question"}]}]}`
	claudeUserID := `{"model":"m","metadata":{"user_id":"{\"device_id\":\"pin-device\",\"account_uuid\":\"\",\"session_id\":\"pin-claude-meta\"}"},"messages":[{"role":"user","content":"pin"}]}`
	scope := map[string]string{cliproxyexecutor.CallerScopeMetadataKey: "pin-scope"}

	single := func(name, provider string, steps ...ProvimuxAffinityPinStep) ProvimuxAffinityPinSample {
		return ProvimuxAffinityPinSample{Name: name, Provider: provider, Steps: steps}
	}
	rule := func(name, provider string, steps ...ProvimuxAffinityPinStep) ProvimuxAffinityPinSample {
		return ProvimuxAffinityPinSample{Name: name, Provider: provider, Rule: true, Steps: steps}
	}
	twice := func(name, provider string, step ProvimuxAffinityPinStep) ProvimuxAffinityPinSample {
		return single(name, provider, step, ProvimuxAffinityPinStep{Op: "ok"}, step)
	}
	otherModel := ProvimuxAffinityPinStep{Op: "pick", Model: "pin-other-model", Format: string(sdktranslator.FormatOpenAI), Headers: h("X-Session-Id", "pin-generic"), Body: chatOne}
	s1 := pick(h("X-Session-Id", "pin-s1"), chatOne, nil)
	s2 := pick(h("X-Session-Id", "pin-s2"), chatOne, nil)
	s3 := pick(h("X-Session-Id", "pin-s3"), chatOne, nil)
	samples := []ProvimuxAffinityPinSample{
		twice("claude code header", "claude", pick(h("X-Claude-Code-Session-Id", "pin-cc"), chatOne, nil)),
		twice("claude code subagent", "claude", pick(h("X-Claude-Code-Session-Id", "pin-cc", "X-Claude-Code-Agent-Id", "pin-agent"), chatOne, nil)),
		twice("claude code subagent of a subagent", "claude", pick(h("X-Claude-Code-Session-Id", "pin-cc", "X-Claude-Code-Agent-Id", "pin-agent", "X-Claude-Code-Parent-Agent-Id", "pin-parent-agent"), chatOne, nil)),
		twice("claude metadata user_id", "claude", pick(nil, claudeUserID, nil)),
		twice("codex session", "codex", pick(h("Session-Id", "pin-codex"), chatOne, nil)),
		twice("codex session and thread", "codex", pick(h("Session-Id", "pin-codex", "Thread-Id", "pin-thread"), chatOne, nil)),
		twice("codex parent thread", "codex", pick(h("Session-Id", "pin-codex-child", "X-Codex-Parent-Thread-Id", "pin-codex"), chatOne, nil)),
		twice("codex fork", "codex", pick(h("Session-Id", "pin-codex-fork", "X-Codex-Turn-Metadata", `{"forked_from_thread_id":"pin-codex"}`), chatOne, nil)),
		twice("codex guardian subagent", "codex", pick(h("Session-Id", "pin-codex", "X-Openai-Subagent", "guardian"), chatOne, nil)),
		twice("antigravity session", "mixed", pick(h("X-Http-Session-Id", "pin-agy"), chatOne, nil)),
		twice("session header", "mixed", pick(h("X-Session-Id", "pin-generic"), chatOne, nil)),
		twice("session header with parent", "mixed", pick(h("X-Session-Id", "pin-child", "X-Parent-Session-Id", "pin-parent"), chatOne, nil)),
		twice("opencode affinity", "mixed", pick(h("X-Session-Affinity", "pin-opencode"), chatOne, nil)),
		twice("slot session", "mixed", pick(h("X-Slot-Session-Id", "pin-slot", "X-Parent-Slot-Session-Id", "pin-slot-parent"), chatOne, nil)),
		twice("task header", "mixed", pick(h("X-Task-Id", "pin-task", "X-Parent-Task-Id", "pin-task-parent"), chatOne, nil)),
		twice("conversation header", "mixed", pick(h("X-Conversation-Id", "pin-conversation"), chatOne, nil)),
		twice("thread header", "mixed", pick(h("X-Thread-Id", "pin-thread"), chatOne, nil)),
		twice("pi request id and prompt cache key", "mixed", pick(h("X-Client-Request-Id", "pin-pi"), `{"model":"m","prompt_cache_key":"pin-pi","messages":[{"role":"user","content":"pin"}]}`, nil)),
		twice("prompt cache key with conversation", "codex", pick(nil, `{"model":"m","prompt_cache_key":"pin-pck","conversation":{"id":"pin-conv"},"input":"pin"}`, nil)),
		twice("prompt cache key alone", "codex", pick(nil, `{"model":"m","prompt_cache_key":"pin-pck","input":"pin"}`, nil)),
		twice("body session id", "mixed", pick(nil, `{"model":"m","session_id":"pin-body-session","parent_session_id":"pin-body-parent","messages":[{"role":"user","content":"pin"}]}`, nil)),
		twice("body thread and conversation ids", "mixed", pick(nil, `{"model":"m","thread_id":"pin-body-thread","conversation_id":"pin-body-conversation","messages":[{"role":"user","content":"pin"}]}`, nil)),
		twice("body chat and task ids", "mixed", pick(nil, `{"model":"m","chat_id":"pin-chat","task_id":"pin-task","messages":[{"role":"user","content":"pin"}]}`, nil)),
		twice("gemini cached content", "mixed", ProvimuxAffinityPinStep{Op: "pick", Model: model, Format: string(sdktranslator.FormatGemini), Body: `{"cachedContent":"cachedContents/pin","contents":[{"role":"user","parts":[{"text":"pin"}]}]}`}),
		twice("execution session", "mixed", pick(nil, chatOne, map[string]string{cliproxyexecutor.ExecutionSessionMetadataKey: "pin-execution"})),
		twice("a long id is bounded", "mixed", pick(h("X-Session-Id", strings.Repeat("pin-long-", 28)[:250]), chatOne, nil)),
		twice("explicit id with a client key", "mixed", pick(h("X-Session-Id", "pin-scoped"), chatOne, scope)),
		twice("derived identity given", "mixed", pick(nil, chatOne, map[string]string{cliproxyexecutor.DerivedSessionIDMetadataKey: "pin-derived"})),
		twice("no id: chat messages", "mixed", pickFormat(sdktranslator.FormatOpenAI, chat)),
		twice("no id: one chat message", "mixed", pickFormat(sdktranslator.FormatOpenAI, chatOne)),
		twice("no id: claude messages", "claude", pickFormat(sdktranslator.FormatClaude, claudeBody)),
		twice("no id: gemini contents", "mixed", pickFormat(sdktranslator.FormatGemini, geminiBody)),
		twice("no id: responses input", "codex", pickFormat(sdktranslator.FormatOpenAIResponse, responsesBody)),
		twice("no id, nothing derived: chat message hashes", "mixed", ProvimuxAffinityPinStep{Op: "pick-raw", Model: model, Body: chat}),
		twice("no id, nothing derived: claude message hashes", "claude", ProvimuxAffinityPinStep{Op: "pick-raw", Model: model, Body: claudeBody}),
		twice("no id, nothing derived: gemini message hashes", "mixed", ProvimuxAffinityPinStep{Op: "pick-raw", Model: model, Body: geminiBody}),
		twice("no id, nothing derived: responses message hashes", "codex", ProvimuxAffinityPinStep{Op: "pick-raw", Model: model, Body: responsesBody}),
		twice("no id, nothing derived: one message hash", "mixed", ProvimuxAffinityPinStep{Op: "pick-raw", Model: model, Body: chatOne}),
		rule("model key", "mixed", otherModel, ProvimuxAffinityPinStep{Op: "ok"}, otherModel),
		rule("recency: reuse and a result reorder the cache", "mixed", s1, s2, s3, s1, ProvimuxAffinityPinStep{Op: "ok"}, s2, ProvimuxAffinityPinStep{Op: "ok"}),
		rule("refresh: a hit and a result renew the lifetime", "mixed", s1, ProvimuxAffinityPinStep{Op: "age", Value: 0.5}, s1,
			ProvimuxAffinityPinStep{Op: "age", Value: 0.25}, ProvimuxAffinityPinStep{Op: "ok"}),
		rule("expiry: an entry past its lifetime is not used", "mixed", s1, s2, s3, ProvimuxAffinityPinStep{Op: "age", Value: -0.01}, s1, s1, s2),
		rule("expiry: an entry one millisecond past its lifetime is not used", "mixed", s1, s2, s3, ProvimuxAffinityPinStep{Op: "age-ms", Value: -1}, s1, s1, s2),
		rule("capacity: the default limit", "mixed", ProvimuxAffinityPinStep{Op: "show-capacity"}),
		rule("failure: a 429 releases the binding", "mixed", s1, ProvimuxAffinityPinStep{Op: "fail"}, s1, s1),
		rule("capacity: the oldest group is evicted", "mixed", ProvimuxAffinityPinStep{Op: "capacity", Value: 2}, s1, s2, s1, s3, s2),
	}
	// Unusual ids for every kind of key: case, surrounding space, a control character, longer than
	// upstream accepts, just under its bound, non-ASCII, empty after trimming.
	jsonString := func(value string) string {
		data, _ := json.Marshal(value)
		return string(data)
	}
	kinds := []struct {
		name, provider string
		step           func(id string) ProvimuxAffinityPinStep
	}{
		{"claude code header", "claude", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Claude-Code-Session-Id", id), chatOne, nil) }},
		{"claude metadata user_id", "claude", func(id string) ProvimuxAffinityPinStep {
			userID, _ := json.Marshal(map[string]string{"device_id": "pin-device", "account_uuid": "", "session_id": id})
			return pick(nil, `{"model":"m","metadata":{"user_id":`+jsonString(string(userID))+`},"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"metadata user_id", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","metadata":{"user_id":`+jsonString(id)+`},"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"codex session", "codex", func(id string) ProvimuxAffinityPinStep { return pick(h("Session-Id", id), chatOne, nil) }},
		{"codex fork", "codex", func(id string) ProvimuxAffinityPinStep {
			return pick(h("Session-Id", "pin-codex-fork", "X-Codex-Turn-Metadata", `{"forked_from_thread_id":`+jsonString(id)+`}`), chatOne, nil)
		}},
		{"antigravity session", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Http-Session-Id", id), chatOne, nil) }},
		{"session header", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Session-Id", id), chatOne, nil) }},
		{"parent session header", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(h("X-Session-Id", "pin-child", "X-Parent-Session-Id", id), chatOne, nil)
		}},
		{"opencode affinity", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Session-Affinity", id), chatOne, nil) }},
		{"slot session", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Slot-Session-Id", id), chatOne, nil) }},
		{"task header", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Task-Id", id), chatOne, nil) }},
		{"conversation header", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Conversation-Id", id), chatOne, nil) }},
		{"thread header", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Thread-Id", id), chatOne, nil) }},
		{"pi request id", "mixed", func(id string) ProvimuxAffinityPinStep { return pick(h("X-Client-Request-Id", id), chatOne, nil) }},
		{"prompt cache key", "codex", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","prompt_cache_key":`+jsonString(id)+`,"input":"pin"}`, nil)
		}},
		{"conversation of a prompt cache key", "codex", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","prompt_cache_key":"pin-pck","conversation":{"id":`+jsonString(id)+`},"input":"pin"}`, nil)
		}},
		{"body session id", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","session_id":`+jsonString(id)+`,"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"body thread id", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","thread_id":`+jsonString(id)+`,"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"body conversation id", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","conversation_id":`+jsonString(id)+`,"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"body chat id", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","chat_id":`+jsonString(id)+`,"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"body task id", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, `{"model":"m","task_id":`+jsonString(id)+`,"messages":[{"role":"user","content":"pin"}]}`, nil)
		}},
		{"gemini cached content", "mixed", func(id string) ProvimuxAffinityPinStep {
			return ProvimuxAffinityPinStep{Op: "pick", Model: model, Format: string(sdktranslator.FormatGemini), Body: `{"cachedContent":` + jsonString(id) + `,"contents":[{"role":"user","parts":[{"text":"pin"}]}]}`}
		}},
		{"execution session", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, chatOne, map[string]string{cliproxyexecutor.ExecutionSessionMetadataKey: id})
		}},
		{"derived identity given", "mixed", func(id string) ProvimuxAffinityPinStep {
			return pick(nil, chatOne, map[string]string{cliproxyexecutor.DerivedSessionIDMetadataKey: id})
		}},
	}
	variants := []struct{ name, id string }{
		{"mixed case", "Pin-Mixed-CASE-Id"},
		{"surrounding space", "  pin-Spaced-id  "},
		{"a control character", "pin-tab\tid"},
		{"longer than accepted", strings.Repeat("Pin-Long-", 40)},
		{"just under the bound", strings.Repeat("Pin-Bound-", 26)[:250]},
		{"non-ASCII", "pin-Ünïcødé-会话-ид"},
		{"empty after trimming", " \t "},
	}
	for _, kind := range kinds {
		for _, variant := range variants {
			samples = append(samples, twice(kind.name+": "+variant.name, kind.provider, kind.step(variant.id)))
		}
	}
	return samples
}
