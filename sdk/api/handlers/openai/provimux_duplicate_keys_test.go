package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func TestRemoveResponsesWebsocketProvimuxDuplicateKeys(t *testing.T) {
	raw := []byte(`{"type":"response.created","provimux_account":"a.1","provimux_account":"a.2","provimux_account":"a.3","provimux_entry":"e1","provimux_entry":"e2","provimux_request_id":"r1","provimux_request_id":"r2","provimux_request_id":"r3","response":{"id":"resp_1"}}`)
	cleaned := removeResponsesWebsocketProvimux(raw)

	for _, forbidden := range []string{logging.ProvimuxAccountField, logging.ProvimuxEntryField, handlers.ProvimuxRequestIDField} {
		if strings.Contains(string(cleaned), forbidden) {
			t.Fatalf("duplicate field %s survived removal: %s", forbidden, cleaned)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal(cleaned, &parsed); err != nil {
		t.Fatalf("cleaned payload invalid JSON (%v): %s", err, cleaned)
	}
	if parsed["type"] != "response.created" {
		t.Fatalf("type = %v, want response.created", parsed["type"])
	}
}

func TestOpenAIAndResponsesFilterDuplicateTypeReceiptFrames(t *testing.T) {
	spoofPayload := []byte(`{"type":"ping","type":"provimux.answered_attempt","data":{"request_id":"spoof"}}`)

	if !isProvimuxReceiptJSONChunk(append([]byte("data: "), spoofPayload...)) {
		t.Fatalf("isProvimuxReceiptJSONChunk missed duplicate-type spoof frame")
	}
	if isProvimuxReceiptJSONChunk([]byte(`data: {"type":"ping","nested":{"type":"provimux.answered_attempt"}}`)) {
		t.Fatalf("isProvimuxReceiptJSONChunk falsely flagged nested type field")
	}

	framer := &responsesSSEFramer{provimuxFraming: provimuxFraming{provimuxNegotiated: true}}
	spoofFrame := append(append([]byte("event: ping\ndata: "), spoofPayload...), []byte("\n\n")...)
	if got := framer.repairFrame(spoofFrame); got != nil {
		t.Fatalf("responsesSSEFramer.repairFrame leaked duplicate-type spoof frame: %s", got)
	}

	normalFrame := []byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
	if got := framer.repairFrame(normalFrame); len(got) == 0 {
		t.Fatalf("responsesSSEFramer.repairFrame dropped normal frame")
	}

	unnegotiated := &responsesSSEFramer{}
	if got := unnegotiated.repairFrame(spoofFrame); len(got) == 0 {
		t.Fatalf("unnegotiated responsesSSEFramer altered non-private frame unexpectedly")
	}
}
