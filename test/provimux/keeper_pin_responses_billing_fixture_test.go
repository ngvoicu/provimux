package provimux

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The billing rules of the Messages pin on Responses (keeper-pin.md, "When the
// account starts or stops billing usage credits"). An OpenAI API key states no
// billing, so a Responses row and the account's latest billing stay unknown:
// the pre-send comparison admits, and every receipt says billing_mode null, as
// a Messages API key's stamp does.

// newResponsesBillingFixture serves key ra with the billing hook the service
// installs, answering every request with the Anthropic billing headers of the
// mode billed holds ("" sends none, as OpenAI does).
func newResponsesBillingFixture(t *testing.T, billed *atomic.Value) *responsesKeeperFixture {
	f := newResponsesKeeperFixture(t, nil, nil, "ra")
	f.manager.SetProvimuxUsageHooks(&coreauth.ProvimuxUsageHooks{BillingMode: native.ClaudeAnswerBillingMode})
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		resp := responsesKeeperReply(req, call)
		for name, values := range keeperBillingHeaders(billed.Load().(string)) {
			resp.Header[name] = values
		}
		return resp
	})
	return f
}

// requireUnstatedBilling checks that an answer's receipt says billing_mode null
// and that no Messages billing stamp appears on a Responses answer.
func requireUnstatedBilling(t *testing.T, out *httptest.ResponseRecorder) {
	t.Helper()
	billing := responsesReceipt(out).Get("billing_mode")
	if out.Code != 200 || !billing.Exists() || billing.Type != ojson.Null || strings.Contains(out.Body.String(), "provimux_billing_mode") {
		t.Fatalf("billing_mode %q exists=%v, want null: %d %s", billing.Raw, billing.Exists(), out.Code, out.Body)
	}
}

// Two ordinary answers, each kept twice. With Anthropic headers on the answers,
// the keeper's own answers state the other billing on alternate sends: read as
// billing, the second round's row would quote one mode while the account's
// latest says the other, and its second send would refuse.
func TestKeeperPinResponsesBillingStaysUnstated(t *testing.T) {
	for _, tc := range []struct {
		name, ordinary string
		keeper         [2]string
	}{
		{"no billing headers", "", [2]string{"", ""}},
		{"anthropic billing headers", "included", [2]string{"usage_credits", "included"}},
	} {
		for _, stream := range []string{"", `,"stream":true`} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream != ""), func(t *testing.T) {
				var billed atomic.Value
				f := newResponsesBillingFixture(t, &billed)
				headers, body := responsesKeeperHeaders(), responsesKeeperBody(stream)
				for round := range 2 {
					billed.Store(tc.ordinary)
					ordinary, quote := f.baseline(headers, body)
					requireUnstatedBilling(t, ordinary)
					marker := responsesReceipt(ordinary).Get("account").String()
					for send, mode := range tc.keeper {
						billed.Store(mode)
						before := len(f.peer.calls())
						out := f.guarded(headers, quote, body)
						if out.Code == 412 {
							t.Fatalf("round %d send %d refused: an OpenAI key states no billing to compare", round, send)
						}
						f.accept(out, before, "token-ra", marker)
						requireUnstatedBilling(t, out)
					}
				}
				auth, ok := f.manager.GetByID("keeper-ra")
				if !ok {
					t.Fatal("key ra is not registered")
				}
				if mode := f.manager.ProvimuxBillingMode(auth, responsesKeeperModel); mode != nil {
					t.Fatalf("an OpenAI key recorded billing %q", *mode)
				}
			})
		}
	}
}

// responsesSpoofedSSE is an upstream Responses stream whose event at position
// (the created response, a delta, the completed event or the completed
// response) holds field.
func responsesSpoofedSSE(position, field string) string {
	clean := responsesKeeperSSE(responsesKeeperCompleted())
	switch position {
	case "created":
		return strings.Replace(clean, `"status":"in_progress"`, `"status":"in_progress",`+field, 1)
	case "delta":
		return strings.Replace(clean, `"delta":"ok"`, `"delta":"ok",`+field, 1)
	case "completed event":
		return strings.Replace(clean, `"type":"response.completed"`, `"type":"response.completed",`+field, 1)
	}
	return responsesKeeperSSE("event: response.completed\r\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":" +
		responsesKeeperObject("completed", ","+field) + "}\r\n\r\n")
}

// responsesSpoofFields are the receipt fields only this gateway writes: the
// protocol-3 receipt, and the Messages account and billing stamps.
var responsesSpoofFields = []struct{ name, field string }{
	{"receipt", `"provimux_answered_attempt":{"type":"` + handlers.ProvimuxAnsweredAttemptEvent + `","account":"foreign","entry":"openai/gpt-5.5","billing_mode":"included"}`},
	{"billing stamp", `"provimux_billing_mode":"included"`},
	{"null billing stamp", `"provimux_billing_mode":null`},
	{"account stamp", `"provimux_account":"foreign"`},
}

// A guarded answer whose upstream stream holds a receipt field on any event is
// refused after its one send, as a Message holding one is: the client gets a
// sanitized error, and neither that event, nor a receipt, nor the terminal.
func TestKeeperPinResponsesRefusesUpstreamReceiptFields(t *testing.T) {
	for _, position := range []string{"created", "delta", "completed event", "completed"} {
		for _, tc := range responsesSpoofFields {
			for _, stream := range []string{"", `,"stream":true`} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", position, tc.name, stream != ""), func(t *testing.T) {
					f := newResponsesKeeperFixture(t, nil, nil, "ra")
					headers, body := responsesKeeperHeaders(), responsesKeeperBody(stream)
					_, quote := f.baseline(headers, body)
					f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
						return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesSpoofedSSE(position, tc.field)})
					})
					before := len(f.peer.calls())
					out := f.guarded(headers, quote, body)
					text := out.Body.String()
					if calls := f.peer.calls()[before:]; len(calls) != 1 || !calls[0].guarded {
						t.Fatalf("guarded arrivals %v", calls)
					}
					if out.Code == 412 || responsesReceipt(out).Exists() || strings.Contains(text, "provimux_") ||
						strings.Contains(text, "foreign") || strings.Contains(text, "response.completed") {
						t.Fatalf("refused answer status=%d reply:\n%s", out.Code, text)
					}
					if out.Code < 500 && (out.Code != 200 || stream == "" || !strings.Contains(text, "event: error")) {
						t.Fatalf("want a sanitized error, got status=%d reply:\n%s", out.Code, text)
					}
				})
			}
		}
	}
}

// An ordinary answer whose upstream stream holds a receipt field on any event
// still reaches its caller, a stream with the field as the upstream sent it,
// but records no row: a pin on it refuses with zero sends. A clean ordinary
// answer after it can be kept again. Messages does the same.
func TestKeeperPinResponsesOrdinaryReceiptFieldsRecordNoRow(t *testing.T) {
	for _, position := range []string{"created", "delta", "completed event", "completed"} {
		for _, tc := range responsesSpoofFields {
			for _, stream := range []string{"", `,"stream":true`} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", position, tc.name, stream != ""), func(t *testing.T) {
					f := newResponsesKeeperFixture(t, nil, nil, "ra")
					headers, body := responsesKeeperHeaders(), responsesKeeperBody(stream)
					f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
						return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesSpoofedSSE(position, tc.field)})
					})
					spoofed, quote := f.baseline(headers, body)
					if stream != "" && !strings.Contains(spoofed.Body.String(), tc.field) {
						t.Fatalf("the streamed ordinary answer lost %s:\n%s", tc.field, spoofed.Body)
					}
					f.refuse(headers, quote, body)
					f.peer.respond(responsesKeeperReply)
					ordinary, quote := f.baseline(headers, body)
					before := len(f.peer.calls())
					f.accept(f.guarded(headers, quote, body), before, "token-ra", responsesReceipt(ordinary).Get("account").String())
				})
			}
		}
	}
}

// An upstream event named like the receipt is dropped: the guarded answer keeps
// its terminal and carries exactly the gateway's receipt.
func TestKeeperPinResponsesDropsUpstreamReceiptEvents(t *testing.T) {
	const foreign = `{"type":"` + handlers.ProvimuxAnsweredAttemptEvent + `","gateway_protocol":3,"request_id":"foreign","attempt_id":"foreign","account":"foreign","entry":"openai/gpt-5.5","api":"responses","billing_mode":"included","block_ttls":null,"write_tokens":null}`
	upstream := responsesKeeperSSE("event: " + handlers.ProvimuxAnsweredAttemptEvent + "\r\ndata: " + foreign + "\r\n\r\n" + responsesKeeperCompleted())
	for _, stream := range []string{"", `,"stream":true`} {
		t.Run(fmt.Sprintf("stream=%v", stream != ""), func(t *testing.T) {
			f := newResponsesKeeperFixture(t, nil, nil, "ra")
			headers, body := responsesKeeperHeaders(), responsesKeeperBody(stream)
			ordinary, quote := f.baseline(headers, body)
			f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: upstream})
			})
			before := len(f.peer.calls())
			out := f.guarded(headers, quote, body)
			f.accept(out, before, "token-ra", responsesReceipt(ordinary).Get("account").String())
			requireUnstatedBilling(t, out)
			text := out.Body.String()
			if strings.Contains(text, "foreign") || stream != "" &&
				(strings.Count(text, "event: "+handlers.ProvimuxAnsweredAttemptEvent) != 1 || strings.Count(text, "event: response.completed") != 1) {
				t.Fatalf("want the gateway's receipt and the terminal once each:\n%s", text)
			}
		})
	}
}
