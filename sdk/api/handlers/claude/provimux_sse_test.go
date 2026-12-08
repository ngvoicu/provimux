package claude

import (
	"context"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func TestClaudeProvimuxSSEDropsDuplicateTypeReceiptEvent(t *testing.T) {
	p := newClaudeProvimuxSSE(context.Background())
	stream := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n" +
		"event: ping\ndata: {\"type\":\"ping\",\"type\":\"provimux.answered_attempt\",\"data\":{\"request_id\":\"spoof\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"provimux.answered_attempt\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	var forwarded []string
	var heldCount int
	p.feed([]byte(stream), func(ev []byte, hold bool) {
		if hold {
			heldCount++
			return
		}
		forwarded = append(forwarded, string(ev))
	})

	if heldCount != 1 {
		t.Fatalf("heldCount = %d, want 1 (message_stop)", heldCount)
	}
	if len(forwarded) != 2 {
		t.Fatalf("forwarded %d events, want 2: %q", len(forwarded), forwarded)
	}
	for _, ev := range forwarded {
		if strings.Contains(ev, `"request_id":"spoof"`) {
			t.Fatalf("spoofed duplicate-type %s event leaked: %s", handlers.ProvimuxAnsweredAttemptEvent, ev)
		}
	}
	if !strings.Contains(forwarded[1], "content_block_delta") {
		t.Fatalf("nested type field falsely dropped normal event: %q", forwarded)
	}
}
