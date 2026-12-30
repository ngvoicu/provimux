package provimux

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Claude's opt-in request compression (upstream.claude.upstream-request-compression) through the gateway, with
// bodies above its 4096-byte threshold:
//   - off: a /v1/messages turn goes out uncompressed, its answer names the account, the entry and the model sent, and
//     a keeper pin can follow it;
//   - on: /v1/messages and /v1/chat/completions turns go out gzip and their answers still name the account, the entry
//     and the model sent (the answered-by reader decodes gzip); a keeper pin after a compressed /v1/messages turn is
//     refused locally, with no upstream call (a compressed turn records no wire).
func TestKeeperPinGatewayOptInGzip(t *testing.T) {
	pad := `,"system":"` + strings.Repeat("compressible system prompt ", 300) + `"`
	const entry = "anthropic/" + keeperModel
	start := func(t *testing.T, compress bool) (*keeperFixture, func() []string) {
		t.Helper()
		f := newKeeperFixture(t, func(cfg *config.Config) { cfg.Claude.UpstreamRequestCompression = compress }, "k")
		var mu sync.Mutex
		var encodings []string
		f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
			encoding := req.Header.Get("Content-Encoding")
			mu.Lock()
			encodings = append(encodings, encoding)
			mu.Unlock()
			if encoding != "gzip" {
				return nil
			}
			// The peer reads "stream" from the body it received; a gzip body is read from its gunzipped bytes here.
			if req.GetBody == nil {
				t.Errorf("a gzip request without GetBody")
				return nil
			}
			compressed, errBody := req.GetBody()
			if errBody != nil {
				t.Errorf("GetBody: %v", errBody)
				return nil
			}
			reader, errGzip := gzip.NewReader(compressed)
			if errGzip != nil {
				t.Errorf("gunzip: %v", errGzip)
				return nil
			}
			plain, errRead := io.ReadAll(reader)
			if errRead != nil {
				t.Errorf("gunzip: %v", errRead)
				return nil
			}
			if ojson.GetBytes(plain, "stream").Bool() {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: keeperSSE})
			}
			return keeperPeerReply(req, 200, "application/json", strings.NewReader(keeperResponse))
		})
		return f, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(encodings)
		}
	}
	named := func(t *testing.T, out *httptest.ResponseRecorder) string {
		t.Helper()
		marker, gotEntry, gotModel := out.Header().Get("X-Provimux-Account"), out.Header().Get("X-Provimux-Entry"), out.Header().Get("X-Provimux-Model")
		if out.Code != 200 || marker == "" || gotEntry != entry || gotModel != keeperModel {
			t.Fatalf("answer %d: account=%q entry=%q model=%q, want an account, %q and %q; body=%s", out.Code, marker, gotEntry, gotModel, entry, keeperModel, out.Body)
		}
		return marker
	}
	quote := func(marker string) string { return marker + `; entry="` + entry + `"; cache="5m"` }

	t.Run("compression off: /v1/messages uncompressed, named, and a keeper pin follows", func(t *testing.T) {
		f, sent := start(t, false)
		hdr := keeperHeaders()
		marker := named(t, f.send("/v1/messages", keeperClient, pad, hdr))
		if got := sent(); !slices.Equal(got, []string{""}) {
			t.Fatalf("upstream Content-Encoding %q, want one uncompressed request", got)
		}
		before := len(f.peer.calls())
		keeperReceipt(t, f.guarded(hdr, quote(marker), pad), marker)
		if calls := f.peer.calls()[before:]; len(calls) != 1 || !calls[0].guarded {
			t.Fatalf("keeper pin arrivals %v, want one guarded request", calls)
		}
	})
	t.Run("compression on: /v1/messages gzip and named; a keeper pin is refused locally", func(t *testing.T) {
		f, sent := start(t, true)
		hdr := keeperHeaders()
		marker := named(t, f.send("/v1/messages", keeperClient, pad, hdr))
		if got := sent(); !slices.Equal(got, []string{"gzip"}) {
			t.Fatalf("upstream Content-Encoding %q, want one gzip request", got)
		}
		f.refuse(hdr, quote(marker), pad)
	})
	t.Run("compression on: /v1/chat/completions gzip and named", func(t *testing.T) {
		f, sent := start(t, true)
		body := `{"model":"` + keeperModel + `","messages":[{"role":"user","content":"` + strings.Repeat("compressible user text ", 300) + `"}]}`
		out := httptest.NewRecorder()
		f.handler.ServeHTTP(out, f.request(http.MethodPost, "/v1/chat/completions", keeperClient, body, keeperHeaders()))
		named(t, out)
		if got := sent(); !slices.Equal(got, []string{"gzip"}) {
			t.Fatalf("upstream Content-Encoding %q, want one gzip request", got)
		}
	})
}
