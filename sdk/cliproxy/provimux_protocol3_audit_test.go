package cliproxy

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func proto3ModelAnswered(t *testing.T, h *sentHarness, key, model string) []string {
	t.Helper()
	st, _, raw := proto3Do(t, h, http.MethodGet, "/v1/models", "", key, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
	if st != http.StatusOK {
		t.Fatalf("GET /v1/models = %d: %s", st, raw)
	}
	var doc struct {
		Data []struct {
			ID       string `json:"id"`
			Accounts []struct {
				Forecast *struct {
					Answered []string `json:"answered"`
				} `json:"forecast"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range doc.Data {
		if m.ID != model {
			continue
		}
		for _, a := range m.Accounts {
			if a.Forecast != nil {
				out = append(out, a.Forecast.Answered...)
			}
		}
	}
	return out
}

func TestProvimuxProtocol3KeepAliveEmitsReceiptAndRecordsAnswered(t *testing.T) {
	cfg := sentMatrixConfig + "\nstreaming:\n  keepalive-seconds: 1\n  send-keepalive-before-ft: true\n"
	h := newSentHarness(t, cfg)
	useAnsweredBook(t, newSentClock())
	sentLogins(t, h)

	release := make(chan struct{})
	var releaseOnce sync.Once
	unlock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unlock)

	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.ReadAll(r.Body)
			_ = r.Body.Close()
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ka\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"provimux-test-claude-sent\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sse)),
			Request:    r,
		}, nil
	}))

	body := `{"model":"provimux-test-claude-key","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+sentClientKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(handlers.ProvimuxProtocolHeader, "3")

	resp, err := h.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, raw)
	}
	assertNoLegacyProvimuxHeaders(t, resp.Header)
	reqID := resp.Header.Get(handlers.ProvimuxRequestIDHeader)
	if reqID == "" {
		t.Fatalf("missing %s header on keep-alive SSE response", handlers.ProvimuxRequestIDHeader)
	}
	if got := resp.Header.Get(logging.CPAAuthKindHeader); got != "" {
		t.Fatalf("unexpected %s=%q committed during pre-first-token keep-alive", logging.CPAAuthKindHeader, got)
	}

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read keep-alive line: %v", err)
	}
	if strings.TrimSpace(firstLine) != ": keep-alive" {
		t.Fatalf("first SSE line = %q, want : keep-alive", firstLine)
	}
	unlock()

	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read remainder of SSE stream: %v", err)
	}
	frames := parseSSEFrames(rest)
	var receiptFound bool
	for _, f := range frames {
		if f.Event == handlers.ProvimuxAnsweredAttemptEvent {
			receiptFound = true
			if !strings.Contains(f.Data, reqID) {
				t.Fatalf("receipt %s does not reference request_id %q", f.Data, reqID)
			}
			figuresValidate(t, figuresContractSchemas(t), "AnsweredAttempt", []byte(f.Data))
		}
	}
	if !receiptFound {
		t.Fatalf("missing %s event after pre-first-token keep-alive; stream=%s", handlers.ProvimuxAnsweredAttemptEvent, rest)
	}
	answered := proto3ModelAnswered(t, h, sentClientKey, "provimux-test-claude-key")
	if len(answered) != 1 {
		t.Fatalf("answered[] after keep-alive receipt = %v, want 1 entry", answered)
	}
}

func TestProvimuxProtocol3TruncatedAndErrorSSELeaveAnsweredEmpty(t *testing.T) {
	t.Run("truncated-claude-sse", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		useAnsweredBook(t, newSentClock())
		sentLogins(t, h)
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_tr\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"provimux-test-claude-sent\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"half\"}}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", `{"model":"provimux-test-claude-key","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("truncated Claude SSE emitted receipt: %s", raw)
		}
		if got := proto3ModelAnswered(t, h, sentClientKey, "provimux-test-claude-key"); len(got) != 0 {
			t.Fatalf("truncated Claude SSE recorded answered[] = %v, want empty", got)
		}
	})

	t.Run("mid-stream-claude-error", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		useAnsweredBook(t, newSentClock())
		sentLogins(t, h)
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_err\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"provimux-test-claude-sent\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"boom\"}}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", `{"model":"provimux-test-claude-key","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("mid-stream error emitted receipt: %s", raw)
		}
		if got := proto3ModelAnswered(t, h, sentClientKey, "provimux-test-claude-key"); len(got) != 0 {
			t.Fatalf("mid-stream error recorded answered[] = %v, want empty", got)
		}
	})

	t.Run("truncated-openai-chat-sse", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		useAnsweredBook(t, newSentClock())
		sentLogins(t, h)
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "data: {\"id\":\"chatcmpl-tr\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"provimux-test-lab/provimux-test-router-sent\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half\"},\"finish_reason\":null}]}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/chat/completions", chatBody("provimux-test-router", true, ""), sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("truncated OpenAI SSE emitted receipt: %s", raw)
		}
		if got := proto3ModelAnswered(t, h, sentClientKey, "provimux-test-router"); len(got) != 0 {
			t.Fatalf("truncated OpenAI SSE recorded answered[] = %v, want empty", got)
		}
	})

	t.Run("truncated-responses-sse", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		useAnsweredBook(t, newSentClock())
		sentLogins(t, h)
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_tr\",\"model\":\"provimux-test-codex-sent\"}}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/responses", `{"model":"provimux-test-codex-key","stream":true,"input":"hi"}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("truncated Responses SSE emitted receipt: %s", raw)
		}
		if got := proto3ModelAnswered(t, h, sentClientKey, "provimux-test-codex-key"); len(got) != 0 {
			t.Fatalf("truncated Responses SSE recorded answered[] = %v, want empty", got)
		}
	})
}
