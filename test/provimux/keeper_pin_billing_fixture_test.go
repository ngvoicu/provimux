package provimux

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// A Claude subscription can start billing usage credits, or return to its plan,
// on the same credential between the ordinary answer a keeper quoted and the
// keeper's send. Anthropic states the billing of each answer on its headers.

// keeperBillingHeaders are the headers of an answer billed as mode.
func keeperBillingHeaders(mode string) http.Header {
	switch mode {
	case "included":
		return http.Header{"Anthropic-Ratelimit-Unified-Status": {"allowed"}}
	case "usage_credits":
		return http.Header{"Anthropic-Ratelimit-Unified-Status": {"rejected"}, "Anthropic-Ratelimit-Unified-Overage-Status": {"allowed"}}
	}
	return nil
}

// newKeeperBillingFixture serves one credential with the billing hook the service installs.
func newKeeperBillingFixture(t *testing.T, name string) *keeperFixture {
	f := newKeeperFixture(t, nil, name)
	f.manager.SetProvimuxUsageHooks(&coreauth.ProvimuxUsageHooks{BillingMode: native.ClaudeAnswerBillingMode})
	return f
}

// An ordinary turn ends its stream at end_turn. A keeper refresh is capped at
// max_tokens (keeperSSE), which the stream settlement does not count as complete.
var keeperEndTurnSSE = strings.Replace(keeperSSE, "max_tokens", "end_turn", 1)

// bill makes the peer answer every request as billed by mode ("" states nothing).
func (f *keeperFixture) bill(mode string, stream bool) {
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		resp := keeperPeerReply(req, 200, "application/json", strings.NewReader(keeperResponse))
		if stream {
			sse := keeperEndTurnSSE
			if call.guarded {
				sse = keeperSSE
			}
			resp = keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: sse})
		}
		for name, values := range keeperBillingHeaders(mode) {
			resp.Header[name] = values
		}
		return resp
	})
}

func keeperExtra(stream bool) string {
	if stream {
		return `,"stream":true`
	}
	return ""
}

// keeperBilled checks a keeper answer's receipt and returns its terminal's
// raw provimux_billing_mode. A streamed terminal must be exactly the stamped stop.
func keeperBilled(t *testing.T, out *httptest.ResponseRecorder, marker string, stream bool) string {
	t.Helper()
	terminal := out.Body.Bytes()
	if stream {
		_, data, found := bytes.Cut(terminal, []byte("event: message_stop\ndata: "))
		if !found {
			t.Fatalf("no message_stop: %d %s", out.Code, out.Body)
		}
		terminal, _, _ = bytes.Cut(data, []byte("\n"))
	}
	billing := ojson.GetBytes(terminal, "provimux_billing_mode")
	if out.Code != 200 || ojson.GetBytes(terminal, "provimux_account").String() != marker || !billing.Exists() {
		t.Fatalf("receipt status=%d body=%s", out.Code, out.Body)
	}
	want := `{"type":"message_stop","provimux_account":"` + marker + `","provimux_billing_mode":` + billing.Raw + `}`
	if stream && string(terminal) != want {
		t.Fatalf("stamped stop %s, want %s", terminal, want)
	}
	return billing.Raw
}

func keeperQuoted(mode string) string {
	if mode == "" {
		return "null"
	}
	return `"` + mode + `"`
}

// Case 1: another answer on the same account already showed the flip before the
// keeper sends. The gateway refuses with zero upstream requests.
func TestKeeperPinBillingObservedFlipRefusesBeforeSend(t *testing.T) {
	for i, tc := range []struct {
		name, quoted, observed string
		refused                bool
	}{
		{"included to usage credits", "included", "usage_credits", true},
		{"usage credits to included", "usage_credits", "included", true},
		{"included unchanged", "included", "included", false},
		{"usage credits unchanged", "usage_credits", "usage_credits", false},
		{"unstated after included", "included", "", false},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				f := newKeeperBillingFixture(t, fmt.Sprintf("observed-%d-%v", i, stream))
				hdr, extra := keeperHeaders(), keeperExtra(stream)
				f.bill(tc.quoted, stream)
				out, quote := f.baseline(hdr, extra)
				marker := out.Header().Get("X-Provimux-Account")
				f.bill(tc.observed, stream)
				other := f.send("/v1/messages", keeperClient, extra, http.Header{"X-Session-Affinity": {"keeper-billing-other"}})
				if other.Code != 200 || other.Header().Get("X-Provimux-Account") != marker {
					t.Fatalf("other conversation %d %s", other.Code, other.Body)
				}
				if tc.refused {
					f.refuse(hdr, quote, extra)
					return
				}
				before := len(f.peer.calls())
				if got := keeperBilled(t, f.guarded(hdr, quote, extra), marker, stream); got != keeperQuoted(tc.observed) {
					t.Fatalf("stamped billing %s, want %s", got, keeperQuoted(tc.observed))
				}
				if calls := f.peer.calls()[before:]; len(calls) != 1 || !calls[0].guarded {
					t.Fatalf("keeper arrivals %v", calls)
				}
			})
		}
	}
}

// Case 2: the flip happens upstream during idle and shows only on the keeper's
// own answer. That answer carries its real billing, and the next automated send
// on the old answer is refused with zero upstream requests. A new ordinary answer
// quotes the new billing and can be kept again.
func TestKeeperPinBillingSilentFlipStampsAndStopsTheNextSend(t *testing.T) {
	for i, tc := range []struct {
		name, quoted, upstream string
		refused                bool
	}{
		{"included to usage credits", "included", "usage_credits", true},
		{"usage credits to included", "usage_credits", "included", true},
		{"included unchanged", "included", "included", false},
		{"usage credits unchanged", "usage_credits", "usage_credits", false},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				name := fmt.Sprintf("silent-%d-%v", i, stream)
				f := newKeeperBillingFixture(t, name)
				hdr, extra := keeperHeaders(), keeperExtra(stream)
				f.bill(tc.quoted, stream)
				out, quote := f.baseline(hdr, extra)
				marker := out.Header().Get("X-Provimux-Account")
				f.bill(tc.upstream, stream)
				for send := 1; send <= 2; send++ {
					before := len(f.peer.calls())
					if send == 2 && tc.refused {
						f.refuse(hdr, quote, extra)
						break
					}
					if got := keeperBilled(t, f.guarded(hdr, quote, extra), marker, stream); got != keeperQuoted(tc.upstream) {
						t.Fatalf("send %d stamped billing %s, want %s", send, got, keeperQuoted(tc.upstream))
					}
					if calls := f.peer.calls()[before:]; len(calls) != 1 || !calls[0].guarded {
						t.Fatalf("send %d keeper arrivals %v", send, calls)
					}
					auth, _ := f.manager.GetByID("keeper-" + name)
					if mode := f.manager.ProvimuxBillingMode(auth, keeperModel); mode == nil || *mode != tc.upstream {
						t.Fatalf("send %d left the account's billing at %v, want %s", send, mode, tc.upstream)
					}
				}
				_, quote = f.baseline(hdr, extra)
				if got := keeperBilled(t, f.guarded(hdr, quote, extra), marker, stream); got != keeperQuoted(tc.upstream) {
					t.Fatalf("after a new ordinary answer: stamped billing %s", got)
				}
			})
		}
	}
}

// An API key's answers state no billing: the keeper answer says null and keeps working.
func TestKeeperPinBillingUnstatedStaysAdmitted(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			f := newKeeperBillingFixture(t, "k")
			hdr, extra := keeperHeaders(), keeperExtra(stream)
			f.bill("", stream)
			out, quote := f.baseline(hdr, extra)
			marker := out.Header().Get("X-Provimux-Account")
			for send := 1; send <= 2; send++ {
				before := len(f.peer.calls())
				if got := keeperBilled(t, f.guarded(hdr, quote, extra), marker, stream); got != "null" {
					t.Fatalf("send %d stamped billing %s, want null", send, got)
				}
				if len(f.peer.calls()) != before+1 {
					t.Fatalf("send %d made %d upstream requests", send, len(f.peer.calls())-before)
				}
			}
		})
	}
}

// Keeper sends, ordinary answers that flip the account's billing, forecast reads
// and health updates all run at once. Run with -race: no data race, no deadlock
// between Manager.mu and the billing and keeper tables, and every refusal is free.
func TestKeeperPinBillingConcurrentFlips(t *testing.T) {
	const name = "concurrent"
	f := newKeeperBillingFixture(t, name)
	hdr := keeperHeaders()
	f.bill("included", false)
	_, quote := f.baseline(hdr, "")
	var flip atomic.Bool
	f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
		resp := keeperPeerReply(req, 200, "application/json", strings.NewReader(keeperResponse))
		mode := "included"
		if flip.Load() {
			mode = "usage_credits"
		}
		for key, values := range keeperBillingHeaders(mode) {
			resp.Header[key] = values
		}
		return resp
	})
	auth, _ := f.manager.GetByID("keeper-" + name)
	var ordinary, kept, refused, other atomic.Int64
	var wg sync.WaitGroup
	run := func(n int, step func(int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range n {
				step(i)
			}
		}()
	}
	run(40, func(int) {
		switch out := f.guarded(hdr, quote, ""); out.Code {
		case 200:
			kept.Add(1)
		case 412:
			refused.Add(1)
		default:
			other.Add(1)
		}
	})
	run(40, func(i int) {
		flip.Store(i%2 == 1)
		session := fmt.Sprintf("keeper-billing-concurrent-%d", i%4)
		if out := f.send("/v1/messages", keeperClient, "", http.Header{"X-Session-Affinity": {session}}); out.Code == 200 {
			ordinary.Add(1)
		} else {
			other.Add(1)
		}
	})
	run(200, func(int) { _ = f.manager.ProvimuxBillingMode(auth, keeperModel) })
	run(40, func(int) { f.heal("keeper-" + name) })
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
		t.Fatal("concurrent keeper sends and billing flips did not finish: lock cycle")
	}
	// The baseline is one request; every other arrival is an answered ordinary
	// turn or an admitted keeper send. A refusal costs nothing.
	if got, want := int64(len(f.peer.calls())), 1+ordinary.Load()+kept.Load()+other.Load(); got != want {
		t.Fatalf("upstream requests %d, want %d (ordinary %d, kept %d, refused %d, other %d)",
			got, want, ordinary.Load(), kept.Load(), refused.Load(), other.Load())
	}
	if kept.Load()+refused.Load()+other.Load() != 40 || other.Load() != 0 {
		t.Fatalf("kept %d, refused %d, other %d", kept.Load(), refused.Load(), other.Load())
	}
	t.Logf("ordinary %d, keeper kept %d, keeper refused %d", ordinary.Load(), kept.Load(), refused.Load())
}
