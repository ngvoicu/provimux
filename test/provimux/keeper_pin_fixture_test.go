package provimux

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/virtualmodels"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	_ "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	usage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const keeperModel = "claude-sonnet-4-6"
const keeperClient = "keeper-fixture-client-1"
const keeperOtherClient = "keeper-fixture-client-2"
const keeperSession = "keeper-fixture-session"
const keeperResponse = `{"type":"message","id":"msg_keeper_fixture","role":"assistant","model":"` + keeperModel + `","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":8,"output_tokens":1}}`

const keeperStart = "event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"type\":\"message\",\"id\":\"msg_keeper_fixture\",\"role\":\"assistant\",\"model\":\"" + keeperModel + "\"}}\r\n\r\n"
const keeperDelta = "event: message_delta\r\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":1}}\r\n\r\n"
const keeperStop = "event: message_stop\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n"
const keeperSSE = keeperStart + keeperDelta + keeperStop

type keeperArrival struct {
	token, model, path, body string
	guarded                  bool
}

type keeperPeer struct {
	mu       sync.Mutex
	arrivals []keeperArrival
	reply    func(*http.Request, keeperArrival) *http.Response
}

func (p *keeperPeer) RoundTripperFor(*coreauth.Auth) http.RoundTripper { return p }

func (p *keeperPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	signer := slices.Concat(keeperpin.Values(req.Header, "X-Api-Key"), keeperpin.Values(req.Header, "Authorization"), keeperpin.Values(req.Header, "X-Goog-Api-Key"))
	call := keeperArrival{token: strings.TrimPrefix(strings.Join(signer, ","), "Bearer "), model: ojson.GetBytes(body, "model").String(),
		path: req.URL.Path, body: string(body), guarded: req.GetBody == nil}
	p.mu.Lock()
	p.arrivals = append(p.arrivals, call)
	reply := p.reply
	p.mu.Unlock()
	if reply != nil {
		if response := reply(req, call); response != nil {
			return response, nil
		}
	}
	if ojson.GetBytes(body, "stream").Bool() {
		return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: keeperSSE}), nil
	}
	return keeperPeerReply(req, 200, "application/json", strings.NewReader(keeperResponse)), nil
}

func (p *keeperPeer) calls() []keeperArrival {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.arrivals)
}

func (p *keeperPeer) respond(reply func(*http.Request, keeperArrival) *http.Response) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reply = reply
}

func keeperPeerReply(req *http.Request, status int, media string, r io.Reader) *http.Response {
	return &http.Response{Request: req, StatusCode: status,
		Header: http.Header{"Content-Type": {media}}, Body: io.NopCloser(r)}
}

type keeperSplitReader struct{ data string }

func (r *keeperSplitReader) Read(b []byte) (int, error) {
	if r.data == "" {
		return 0, io.EOF
	}
	n := copy(b[:min(7, len(b))], r.data)
	r.data = r.data[n:]
	return n, nil
}

type keeperFixture struct {
	t       *testing.T
	manager *coreauth.Manager
	peer    *keeperPeer
	handler http.Handler
	cfg     *config.Config
}

func newKeeperFixture(t *testing.T, setup func(*config.Config), only ...string) *keeperFixture {
	t.Helper()
	sessionRouteStart(t)
	restore := origin.ShippedGatewayForTests(true)
	t.Cleanup(restore)
	tmp := t.TempDir()
	cfg := &config.Config{}
	cfg.APIKeys = []string{keeperClient, keeperOtherClient}
	cfg.AuthDir = filepath.Join(tmp, "auth")
	cfg.Routing.SessionAffinity = true
	if setup != nil {
		setup(cfg)
	}
	manager := coreauth.NewManager(nil, nil, nil)
	affinity := coreauth.NewSessionAffinitySelectorWithConfig(coreauth.SessionAffinityConfig{
		Fallback: &coreauth.FillFirstSelector{}, TTL: time.Hour, RebindOn: coreauth.SessionAffinityRebindOnQuota,
	})
	manager.SetSelector(affinity)
	t.Cleanup(affinity.Stop)
	peer := &keeperPeer{}
	manager.SetRoundTripperProvider(peer)
	manager.RegisterExecutor(native.NewClaudeExecutor(cfg))
	f := &keeperFixture{t: t, manager: manager, peer: peer, cfg: cfg}
	if len(only) == 0 {
		only = []string{"a", "b", "k"}
	}
	for _, name := range only {
		auth := &coreauth.Auth{ID: "keeper-" + name, Provider: "claude", Status: coreauth.StatusActive,
			Attributes: map[string]string{"priority": "-13"}}
		if name == "k" {
			auth.Attributes["api_key"] = "token-k"
		} else {
			auth.Metadata = map[string]any{"access_token": "token-" + name, "expired": time.Now().Add(24 * time.Hour).Format(time.RFC3339)}
			if name == "b" {
				auth.Metadata["organization_uuid"] = "0f0e0d0c-0b0a-4909-8807-060504030201"
				auth.Metadata["account_uuid"] = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
			}
		}
		if _, err := manager.Register(coreauth.WithSkipPersist(t.Context()), auth); err != nil {
			t.Fatal(err)
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, "claude", []*registry.ModelInfo{{ID: keeperModel, OwnedBy: "anthropic"}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
	}
	server := api.NewServer(cfg, manager, sdkaccess.NewManager(), filepath.Join(tmp, "config.yaml"))
	prior := logging.SetProvimuxAnsweredBy(true)
	coreauth.SetProvimuxMarkerKey([]byte("keeper-fixture-test-marker-key"))
	t.Cleanup(func() {
		coreauth.SetProvimuxMarkerKey(nil)
		logging.SetProvimuxAnsweredBy(prior)
	})
	f.handler = server.Handler()
	return f
}

func keeperBody(extra string) string {
	return `{"model":"` + keeperModel + `","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"keep fixture","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]` + extra + "}"
}

func (f *keeperFixture) request(method, path, client, body string, headers http.Header) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Authorization", "Bearer "+client)
	req.Header.Set("Content-Type", "application/json")
	return req
}

func (f *keeperFixture) send(path, client, extra string, headers http.Header) *httptest.ResponseRecorder {
	r := f.request(http.MethodPost, path, client, keeperBody(extra), headers)
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, r)
	return out
}

func keeperHeaders() http.Header {
	return http.Header{"X-Session-Affinity": {keeperSession}}
}

func (f *keeperFixture) baseline(headers http.Header, extra string) (*httptest.ResponseRecorder, string) {
	f.t.Helper()
	out := f.send("/v1/messages", keeperClient, extra, headers)
	marker, entry := out.Header().Get("X-Provimux-Account"), out.Header().Get("X-Provimux-Entry")
	if out.Code != 200 || marker == "" || entry == "" {
		f.t.Fatalf("ordinary answer %d, account=%q entry=%q body=%s", out.Code, marker, entry, out.Body)
	}
	return out, fmt.Sprintf(`%s; entry="%s"; cache="5m"`, marker, entry)
}

func keeperQuoteHeader(source http.Header, quote string) http.Header {
	result := source.Clone()
	result.Set(keeperpin.Header, quote)
	return result
}

func (f *keeperFixture) guarded(headers http.Header, quote, extra string) *httptest.ResponseRecorder {
	return f.send(keeperpin.MessagesPath, keeperClient, extra, keeperQuoteHeader(headers, quote))
}

func (f *keeperFixture) heal(id string) {
	f.manager.MarkResult(f.t.Context(), coreauth.Result{
		AuthID: id, Provider: "claude", Model: keeperModel, RouteModel: keeperModel, Success: true,
	})
}

func (f *keeperFixture) refuse(headers http.Header, quote, extra string) {
	f.t.Helper()
	before := len(f.peer.calls())
	out := f.guarded(headers, quote, extra)
	if out.Code != 412 || out.Body.String() != keeperpin.RefusalBody || len(f.peer.calls()) != before {
		f.t.Fatalf("refusal status=%d body=%s arrivals=%v", out.Code, out.Body, f.peer.calls()[before:])
	}
}

func keeperReceipt(t *testing.T, out *httptest.ResponseRecorder, marker string) {
	t.Helper()
	if out.Code != 200 || ojson.GetBytes(out.Body.Bytes(), "provimux_account").String() != marker {
		t.Fatalf("receipt status=%d body=%s", out.Code, out.Body)
	}
}

func TestKeeperPinGatewayIngressAndIdentity(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	root := keeperHeaders()
	root.Set("X-Claude-Code-Session-Id", keeperSession)
	ordinary, quote := f.baseline(root, "")
	marker := ordinary.Header().Get("X-Provimux-Account")
	keeperReceipt(t, f.guarded(root, quote, ""), marker)
	child := root.Clone()
	child.Set("X-Agent-Id", "worker")
	f.refuse(child, quote, "")
	f.baseline(child, "")
	keeperReceipt(t, f.guarded(child, quote, ""), marker)
	literal := http.Header{"X-Claude-Code-Session-Id": {keeperSession + ":agent:worker"}}
	f.refuse(literal, quote, "")
	nativeChild := http.Header{"X-Claude-Code-Session-Id": {keeperSession}, "X-Claude-Code-Agent-Id": {"worker"}}
	keeperReceipt(t, f.guarded(nativeChild, quote, ""), marker)
	fork := root.Clone()
	fork.Set("X-Forked-From-Id", "fork-source")
	f.refuse(fork, quote, "")
	f.baseline(fork, "")
	keeperReceipt(t, f.guarded(fork, quote, ""), marker)

	conflict := child.Clone()
	conflict.Set("X-Claude-Code-Agent-Id", "someone-else")
	f.baseline(conflict, "")
	f.refuse(root, quote, "")
	f.refuse(child, quote, "")
	f.baseline(root, "")
	out := f.send(keeperpin.MessagesPath, keeperOtherClient, "", keeperQuoteHeader(root, quote))
	if out.Code != 412 {
		t.Fatalf("other caller status=%d", out.Code)
	}
	for _, tc := range []struct {
		method, path string
		fields       []string
	}{
		{http.MethodPost, keeperpin.MessagesPath, nil},
		{http.MethodPost, keeperpin.MessagesPath, []string{quote, quote}},
		{http.MethodPost, keeperpin.MessagesPath, []string{quote + `; entry="again"`}},
		{http.MethodPost, keeperpin.MessagesPath, []string{quote + `; extra="unknown"`}},
		{http.MethodPost, keeperpin.MessagesPath, []string{strings.Replace(quote, "5m", "\\x", 1)}},
		{http.MethodPost, "/v1/messages", []string{quote}},
		{http.MethodPost, "/v1/messages/count_tokens", []string{quote}},
		{http.MethodPost, keeperpin.MessagesPath + "/", []string{quote}},
		{http.MethodGet, keeperpin.MessagesPath, []string{quote}},
		{http.MethodGet, "/unknown", []string{quote}},
	} {
		hdr := root.Clone()
		for _, field := range tc.fields {
			hdr.Add(keeperpin.Header, field)
		}
		before := len(f.peer.calls())
		out := httptest.NewRecorder()
		f.handler.ServeHTTP(out, f.request(tc.method, tc.path, keeperClient, keeperBody(""), hdr))
		if out.Code != 400 || len(f.peer.calls()) != before {
			t.Errorf("%s %s status=%d calls=%d", tc.method, tc.path, out.Code, len(f.peer.calls())-before)
		}
	}
}

func TestKeeperPinGatewayAmbiguousMetadataUserID(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	root := keeperHeaders()
	root.Set("X-Claude-Code-Session-Id", keeperSession)
	ordinary, quote := f.baseline(root, "")
	prefix := `,"metadata":{"user_id":`
	for _, extra := range []string{
		`" {\"session_id\":\"other\"}"}`,
		`" {\"session_id\":"}`,
		`"unrecognized-user-id"}`,
	} {
		f.refuse(root, quote, prefix+extra)
		if out := f.send("/v1/messages", keeperClient, prefix+extra, root); out.Code != 200 {
			t.Fatalf("ambiguous ordinary Messages returned %d %s", out.Code, out.Body)
		}
		f.refuse(root, quote, "")
		f.baseline(root, "")
	}
	extra := prefix + fmt.Sprintf(`" {\"session_id\":\"%s\"}"}`, keeperSession)
	keeperReceipt(t, f.guarded(root, quote, extra), ordinary.Header().Get("X-Provimux-Account"))
}

func TestKeeperPinGatewayWireAndTerminal(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	hdr := keeperHeaders()
	out, quote := f.baseline(hdr, `,"stream":true`)
	marker := out.Header().Get("X-Provimux-Account")
	success := f.guarded(hdr, quote, `,"stream":true`)
	if success.Code != 200 || !strings.Contains(success.Body.String(), "event: message_stop\ndata: {\"type\":\"message_stop\",\"provimux_account\":\""+marker+"\",\"provimux_billing_mode\":null}") {
		t.Fatalf("split CRLF stream %d %s", success.Code, success.Body)
	}
	const blockStart = "event: content_block_start\r\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"ok\"}}\r\n\r\n"
	const blockStop = "event: content_block_stop\r\ndata: {\"type\":\"content_block_stop\",\"index\":0}\r\n\r\n"
	f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
		return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: keeperStart + blockStart + blockStop + keeperDelta + keeperStop})
	})
	success = f.guarded(hdr, quote, `,"stream":true`)
	if success.Code != 200 || !strings.Contains(success.Body.String(), `"provimux_account":"`+marker+`"`) {
		t.Fatalf("closed content block did not earn a receipt: %d %s", success.Code, success.Body)
	}
	f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		_, _ = io.WriteString(writer, keeperResponse)
		_ = writer.Close()
		return keeperPeerReply(req, 200, "application/json", &compressed)
	})
	keeperReceipt(t, f.guarded(hdr, quote, ""), marker)

	for _, tc := range []struct {
		name, response string
		stream         bool
	}{
		{"bare", keeperResponse, true},
		{"truncated", keeperStart + keeperDelta, true},
		{"missing boundary", strings.TrimSuffix(keeperSSE, "\r\n"), true},
		{"late error", keeperSSE + "event: error\ndata: {\"type\":\"error\"}\n\n", true},
		{"mismatched type", keeperStart + keeperDelta + strings.Replace(keeperStop, "event: message_stop", "event: error", 1), true},
		{"duplicate stop", keeperSSE + keeperStop, true},
		{"policy refusal", strings.Replace(keeperSSE, "max_tokens", "refusal", 1), true},
		{"unclosed content block", keeperStart + blockStart + keeperDelta + keeperStop, true},
		{"duplicate open content block", keeperStart + blockStart + blockStart + blockStop + keeperDelta + keeperStop, true},
		{"unmatched block stop", keeperStart + blockStop + keeperDelta + keeperStop, true},
		{"initial refusal contradicted by delta", strings.Replace(keeperStart, `"role":"assistant"`, `"role":"assistant","stop_reason":"refusal"`, 1) + keeperDelta + keeperStop, true},
		{"stop details refusal contradicted by delta", strings.Replace(keeperStart, `"role":"assistant"`, `"role":"assistant","stop_details":{"type":"refusal"}`, 1) + keeperDelta + keeperStop, true},
		{"spoofed receipt", strings.Replace(keeperSSE, `"type":"message_stop"`, `"type":"message_stop","provimux_account":"foreign","provimux_account":"duplicate"`, 1), true},
		{"spoofed JSON", strings.Replace(keeperResponse, `"type":"message"`, `"type":"message","provimux_account":"foreign"`, 1), false},
		{"spoofed billing", strings.Replace(keeperSSE, `"type":"message_stop"`, `"type":"message_stop","provimux_billing_mode":"included"`, 1), true},
		{"spoofed JSON billing", strings.Replace(keeperResponse, `"type":"message"`, `"type":"message","provimux_billing_mode":"included"`, 1), false},
		{"spoofed attempt", strings.Replace(keeperSSE, `"type":"message_stop"`, `"type":"message_stop","provimux_answered_attempt":{"account":"foreign"}`, 1), true},
		{"spoofed JSON attempt", strings.Replace(keeperResponse, `"type":"message"`, `"type":"message","provimux_answered_attempt":{"account":"foreign"}`, 1), false},
		{"malformed JSON", keeperResponse + "junk", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.heal("keeper-k")
			f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
				media := "application/json"
				if tc.stream {
					media = "text/event-stream"
				}
				return keeperPeerReply(req, 200, media, &keeperSplitReader{data: tc.response})
			})
			extra := ""
			if tc.stream {
				extra = `,"stream":true`
			}
			before := len(f.peer.calls())
			result := f.guarded(hdr, quote, extra)
			if result.Code == 412 || strings.Contains(result.Body.String(), "provimux_") || len(f.peer.calls()) != before+1 {
				t.Fatalf("invalid terminal status=%d reply=%s calls=%d", result.Code, result.Body, len(f.peer.calls())-before)
			}
		})
	}
	for _, status := range []int{307, 308, 412} {
		for _, extra := range []string{"", `,"stream":true`} {
			f.heal("keeper-k")
			f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
				if req.URL.Path != "/v1/messages" {
					t.Errorf("unexpected redirect arrival %s", req.URL.Path)
				}
				resp := keeperPeerReply(req, status, "application/json", strings.NewReader(keeperpin.RefusalBody))
				resp.Header.Set("Location", "https://api.anthropic.com/redirect")
				return resp
			})
			before := len(f.peer.calls())
			result := f.guarded(hdr, quote, extra)
			calls := f.peer.calls()[before:]
			if result.Code != 502 || strings.Contains(result.Body.String(), keeperpin.Refusal) || len(calls) != 1 || !calls[0].guarded {
				t.Fatalf("upstream %d status=%d reply=%s calls=%v", status, result.Code, result.Body, calls)
			}
		}
	}
}

func TestKeeperPinGatewayCredentialAndSideEffects(t *testing.T) {
	f := newKeeperFixture(t, nil)
	hdr := keeperHeaders()
	ordinary, quoteA := f.baseline(hdr, "")
	a := ordinary.Header().Get("X-Provimux-Account")
	if !strings.HasPrefix(a, "s.") || f.peer.calls()[0].token != "token-a" {
		t.Fatalf("expected opaque A, got %q and %v", a, f.peer.calls())
	}
	keeperReceipt(t, f.guarded(hdr, quoteA, ""), a)
	before := len(f.peer.calls())
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		if call.token == "token-a" {
			resp := keeperPeerReply(req, 429, "application/json", strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"fixture quota"}}`))
			resp.Header.Set("Retry-After", "90")
			return resp
		}
		return nil
	})
	failed := f.guarded(hdr, quoteA, "")
	if failed.Code != 429 || len(f.peer.calls()) != before+1 || f.peer.calls()[before].token != "token-a" {
		t.Fatalf("guarded 429 status=%d calls=%v", failed.Code, f.peer.calls()[before:])
	}
	f.refuse(hdr, quoteA, "")
	ordinaryB, quoteB := f.baseline(hdr, "")
	b := ordinaryB.Header().Get("X-Provimux-Account")
	if !strings.HasPrefix(b, "a.") || b == a || f.peer.calls()[len(f.peer.calls())-1].token != "token-b" {
		t.Fatalf("expected verified B, got %q peers=%v", b, f.peer.calls())
	}
	f.refuse(hdr, quoteA, "")
	bAuth, _ := f.manager.GetByID("keeper-b")
	oldVersion := bAuth.CredentialVersion
	bAuth.Metadata["access_token"] = "token-b-renewed"
	bRenewed, err := f.manager.Update(coreauth.WithSkipPersist(context.Background()), bAuth)
	if err != nil || bRenewed.RegistrationEpoch != bAuth.RegistrationEpoch || bRenewed.CredentialVersion == oldVersion {
		t.Fatalf("verified renewal fixture %v", err)
	}
	keeperReceipt(t, f.guarded(hdr, quoteB, ""), b)
	if last := f.peer.calls()[len(f.peer.calls())-1]; last.token != "token-b-renewed" {
		t.Fatalf("renewal dispatched to %v", last)
	}
	bRenewed.Attributes["header:Authorization"] = "Bearer token-delegated"
	if _, err = f.manager.Update(coreauth.WithSkipPersist(context.Background()), bRenewed); err != nil {
		t.Fatal(err)
	}
	f.refuse(hdr, quoteB, "")
	if out := f.send("/v1/messages", keeperClient, "", hdr); out.Code != 200 {
		t.Fatalf("ordinary override status=%d body=%s", out.Code, out.Body)
	}
	bRenewed.Attributes = map[string]string{"priority": "-13"}
	if _, err = f.manager.Update(coreauth.WithSkipPersist(context.Background()), bRenewed); err != nil {
		t.Fatal(err)
	}
	f.refuse(hdr, quoteB, "")

	caller := session.CallerScope(keeperClient)
	session.RememberClaudeThreadAuth(caller, "msg_conflict", "keeper-k")
	f.baseline(hdr, "")
	f.refuse(hdr, quoteB, `,"thread":{"previous_message_id":"msg_conflict"}`)
	f.refuse(hdr, quoteB, `,"thread":{"previous_message_id":"msg_unknown"}`)
}

func (f *keeperFixture) cool(id string, status int) {
	delay := 2 * time.Minute
	f.manager.MarkResult(f.t.Context(), coreauth.Result{
		AuthID: id, Provider: "claude", Model: keeperModel, RouteModel: keeperModel,
		Error: &coreauth.Error{HTTPStatus: status, Message: "fixture cooldown"}, RetryAfter: &delay,
	})
}

func (f *keeperFixture) show(headers http.Header) ojson.Result {
	f.t.Helper()
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodPost, "/v1/provimux/session-route", keeperClient, `{"model":"`+keeperModel+`"}`, headers))
	if out.Code != 200 {
		f.t.Fatalf("show %d %s", out.Code, out.Body)
	}
	return ojson.Parse(out.Body.String())
}

func TestKeeperPinGatewayRespectsOnlyVirtualModels(t *testing.T) {
	f := newKeeperFixture(t, nil, "a")
	previous, _, _ := registry.ProvimuxVirtualModelsView()
	t.Cleanup(func() { registry.SetProvimuxVirtualModelsRule(previous) })
	registry.SetProvimuxVirtualModelsRule(virtualmodels.NewRule(false, false))

	headers := keeperHeaders()
	ordinary, quote := f.baseline(headers, "")
	marker := ordinary.Header().Get("X-Provimux-Account")
	keeperReceipt(t, f.guarded(headers, quote, ""), marker)

	// Change the routing rule without invalidating the keeper's observed answer.
	registry.SetProvimuxVirtualModelsRule(virtualmodels.NewRule(true, false))
	f.refuse(headers, quote, "")

	rule := virtualmodels.NewRule(true, false)
	rule.AddKeep([]string{keeperModel})
	registry.SetProvimuxVirtualModelsRule(rule)
	keeperReceipt(t, f.guarded(headers, quote, ""), marker)
}

func TestKeeperPinGatewayQuotaBindingAndRelease(t *testing.T) {
	f := newKeeperFixture(t, nil)
	hdr := keeperHeaders()
	ordinary, quoteA := f.baseline(hdr, "")
	a := ordinary.Header().Get("X-Provimux-Account")
	original := f.show(hdr)
	if original.Get("bound.route.account").String() != a || original.Get("binding").String() == "" {
		t.Fatalf("ordinary binding %s", original.Raw)
	}
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		if call.token == "token-a" {
			return keeperPeerReply(req, 503, "application/json", strings.NewReader(`{"type":"error","error":{"type":"overloaded_error","message":"fixture transient overload"}}`))
		}
		return nil
	})
	ordinary, quoteB := f.baseline(hdr, "")
	b := ordinary.Header().Get("X-Provimux-Account")
	if b == a || f.peer.calls()[len(f.peer.calls())-1].token != "token-b" {
		t.Fatalf("transient failover didn't answer on B: %v", f.peer.calls())
	}
	if shown := f.show(hdr); shown.Get("binding").String() != original.Get("binding").String() || shown.Get("bound.route.account").String() != a {
		t.Fatalf("transient success changed binding %s", shown.Raw)
	}
	f.refuse(hdr, quoteA, "")
	keeperReceipt(t, f.guarded(hdr, quoteB, ""), b)
	after := f.show(hdr)
	if original.Get("binding").String() != after.Get("binding").String() || original.Get("bound").Raw != after.Get("bound").Raw {
		t.Fatalf("guarded delivery changed binding %s", after.Raw)
	}
	rel := httptest.NewRecorder()
	f.handler.ServeHTTP(rel, f.request(http.MethodPost, "/v1/provimux/session-route/release", keeperClient,
		`{"model":"`+keeperModel+`","expect":"`+after.Get("binding").String()+`"}`, hdr))
	if rel.Code != 200 {
		t.Fatalf("release %d %s", rel.Code, rel.Body)
	}
	keeperReceipt(t, f.guarded(hdr, quoteB, ""), b)
	if shown := f.show(hdr); shown.Get("binding").Raw != "null" {
		t.Fatalf("guarded delivery recreated released binding %s", shown.Raw)
	}
	f.cool("keeper-b", 503)
	f.refuse(hdr, quoteB, "")
	outK, quoteK := f.baseline(hdr, "")
	if last := f.peer.calls()[len(f.peer.calls())-1]; last.token != "token-k" {
		t.Fatalf("expected K to win after A/B cooldowns: %v", last)
	}
	keeperReceipt(t, f.guarded(hdr, quoteK, ""), outK.Header().Get("X-Provimux-Account"))
}

func TestKeeperPinGatewayOpaqueReplacementAndAuthority(t *testing.T) {
	f := newKeeperFixture(t, nil, "a")
	hdr := keeperHeaders()
	first, quote := f.baseline(hdr, "")
	a, _ := f.manager.GetByID("keeper-a")
	version, epoch := a.CredentialVersion, a.RegistrationEpoch
	a.Metadata["access_token"] = "token-a-replaced"
	replacement, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), a)
	if err != nil || replacement.CredentialVersion != version+1 || replacement.RegistrationEpoch != epoch ||
		replacement.ProvimuxAccountMarker() != first.Header().Get("X-Provimux-Account") {
		t.Fatalf("opaque replacement fixture %v", err)
	}
	f.refuse(hdr, quote, "")
	f.baseline(hdr, "")
	keeperReceipt(t, f.guarded(hdr, quote, ""), replacement.ProvimuxAccountMarker())

	f.manager.Remove(coreauth.WithSkipPersist(t.Context()), replacement.ID)
	renewed, err := f.manager.Register(coreauth.WithSkipPersist(t.Context()), replacement)
	if err != nil || renewed.RegistrationEpoch == epoch {
		t.Fatalf("registration fixture %v", err)
	}
	f.refuse(hdr, quote, "")
	f.baseline(hdr, "")

	f.manager.SetConfig(f.cfg)
	f.refuse(hdr, quote, "")
	f.baseline(hdr, "")
	f.manager.RegisterExecutor(native.NewClaudeExecutor(f.cfg))
	f.refuse(hdr, quote, "")
}

type keeperBarrierProvider struct {
	peer            *keeperPeer
	once            sync.Once
	entered, resume chan struct{}
}

func (p *keeperBarrierProvider) RoundTripperFor(auth *coreauth.Auth) http.RoundTripper {
	// Block only the first lookup of A, so a concurrent ordinary call can use B.
	if auth.ID == "keeper-a" {
		p.once.Do(func() {
			close(p.entered)
			<-p.resume
		})
	}
	return p.peer
}

func TestKeeperPinGatewayCompletionOrdering(t *testing.T) {
	for _, order := range []string{"before admission", "after admission"} {
		t.Run(order, func(t *testing.T) {
			f := newKeeperFixture(t, nil, "a", "b")
			hdr := keeperHeaders()
			a, aQuote := f.baseline(hdr, "")
			entered, resume := make(chan struct{}), make(chan struct{})
			defer closeIfOpen(resume)
			if order == "before admission" {
				f.manager.SetRoundTripperProvider(&keeperBarrierProvider{peer: f.peer, entered: entered, resume: resume})
			} else {
				f.peer.respond(func(_ *http.Request, arrival keeperArrival) *http.Response {
					if arrival.guarded && arrival.token == "token-a" {
						close(entered)
						<-resume
					}
					return nil
				})
			}
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() { result <- f.guarded(hdr, aQuote, "") }()
			awaitKeeperSignal(t, entered)
			f.cool("keeper-a", 503)
			b, bQuote := f.baseline(hdr, "")
			f.heal("keeper-a")
			before := len(f.peer.calls())
			close(resume)
			out := <-result
			if order == "before admission" {
				if out.Code != 412 || out.Body.String() != keeperpin.RefusalBody || len(f.peer.calls()) != before {
					t.Fatalf("changed winner before admission: %d %s %v", out.Code, out.Body, f.peer.calls()[before:])
				}
			} else {
				keeperReceipt(t, out, a.Header().Get("X-Provimux-Account"))
			}
			f.refuse(hdr, aQuote, "")
			keeperReceipt(t, f.guarded(hdr, bQuote, ""), b.Header().Get("X-Provimux-Account"))
		})
	}
}

func closeIfOpen(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func awaitKeeperSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("keeper fixture barrier timed out")
	}
}

type keeperFlusher struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
}

func (w *keeperFlusher) Flush() {
	w.ResponseRecorder.Flush()
	select {
	case w.flushed <- struct{}{}:
	default:
	}
}

func TestKeeperPinGatewayHeartbeatsAndCancellation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint("stream=", stream), func(t *testing.T) {
			f := newKeeperFixture(t, func(cfg *config.Config) {
				cfg.NonStreamKeepAliveInterval = 1
				cfg.Streaming.KeepAliveSeconds = 1
				cfg.Streaming.SendKeepAliveBeforeFT = true
			}, "k")
			hdr := keeperHeaders()
			ordinary, quote := f.baseline(hdr, "")
			marker := ordinary.Header().Get("X-Provimux-Account")
			extra, heartbeat := "", "\n"
			if stream {
				extra, heartbeat = `,"stream":true`, ": keep-alive\n\n"
			}
			for _, cancel := range []bool{false, true} {
				resume := make(chan struct{})
				entered := make(chan struct{})
				f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
					close(entered)
					select {
					case <-resume:
					case <-req.Context().Done():
					}
					return nil
				})
				outer := f.request(http.MethodPost, keeperpin.MessagesPath, keeperClient, keeperBody(extra), keeperQuoteHeader(hdr, quote))
				ctx, stop := context.WithCancel(outer.Context())
				result := &keeperFlusher{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{}, 10)}
				done := make(chan struct{})
				go func() {
					defer close(done)
					f.handler.ServeHTTP(result, outer.WithContext(ctx))
				}()
				awaitKeeperSignal(t, entered)
				awaitKeeperSignal(t, result.flushed)
				if cancel {
					stop()
				} else {
					close(resume)
				}
				awaitKeeperSignal(t, done)
				stop()
				if !strings.HasPrefix(result.Body.String(), heartbeat) {
					t.Fatalf("no post-admission heartbeat in %q", result.Body)
				}
				receipt := strings.Contains(result.Body.String(), `"provimux_account":"`+marker+`"`)
				if receipt == cancel {
					t.Fatalf("cancel=%v unexpected result %d %q", cancel, result.Code, result.Body)
				}
			}
			f.refuse(hdr, strings.Replace(quote, `cache="5m"`, `cache="1h"`, 1), extra)
		})
	}
}

func TestKeeperPinGatewayAliasAndCacheChanges(t *testing.T) {
	f := newKeeperFixture(t, func(cfg *config.Config) {
		cfg.Payload.Override = []config.PayloadRule{
			{
				Models: []config.PayloadModelRule{{Name: keeperModel, Headers: map[string]string{"X-Fixture-Tier": "change"}}},
				Params: map[string]any{"service_tier": "standard_only"},
			},
			{
				Models: []config.PayloadModelRule{{Name: keeperModel, Headers: map[string]string{"X-Fixture-Cache": "change"}}},
				Params: map[string]any{"messages.0.content.0.cache_control.ttl": "1h"},
			},
			{
				Models: []config.PayloadModelRule{{Name: keeperModel, Headers: map[string]string{"X-Fixture-Model": "change"}}},
				Params: map[string]any{"model": "claude-haiku-4-5"},
			},
		}
	}, "b")
	hdr := keeperHeaders()
	ordinary, quote := f.baseline(hdr, "")
	marker := ordinary.Header().Get("X-Provimux-Account")
	f.refuse(hdr, strings.Replace(quote, `; cache="5m"`, "", 1), "")
	f.refuse(hdr, strings.Replace(quote, `cache="5m"`, `cache="1h"`, 1), "")
	f.refuse(hdr, strings.Replace(quote, ordinary.Header().Get("X-Provimux-Entry"), "claude-subscription/other", 1), "")
	for _, field := range []string{"X-Fixture-Tier", "X-Fixture-Cache", "X-Fixture-Model"} {
		override := hdr.Clone()
		override.Set(field, "change")
		f.refuse(override, quote, "")
	}
	override := hdr.Clone()
	override.Set("X-Fixture-Model", "change")
	newAnswer, newQuote := f.baseline(override, "")
	if newQuote == quote || newAnswer.Header().Get("X-Provimux-Model") == ordinary.Header().Get("X-Provimux-Model") {
		t.Fatalf("model fixture did not change outbound model: %q, %q", quote, newQuote)
	}
	keeperReceipt(t, f.guarded(override, newQuote, ""), marker)
}

type keeperForeignClaude struct {
	coreauth.ProviderExecutor
	calls int
}

func (*keeperForeignClaude) Identifier() string { return "claude" }

func (e *keeperForeignClaude) Execute(context.Context, *coreauth.Auth, coreexecutor.Request, coreexecutor.Options) (coreexecutor.Response, error) {
	e.calls++
	return coreexecutor.Response{Payload: []byte(keeperResponse)}, nil
}

func TestKeeperPinGatewayUnsupportedAuthority(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	hdr := keeperHeaders()
	_, quote := f.baseline(hdr, "")
	a, _ := f.manager.GetByID("keeper-k")
	a.Attributes["base_url"] = "https://delegate.invalid"
	if _, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), a); err != nil {
		t.Fatal(err)
	}
	f.refuse(hdr, quote, "")
	if ordinary := f.send("/v1/messages", keeperClient, "", hdr); ordinary.Code != 200 {
		t.Fatalf("ordinary delegated response %d %s", ordinary.Code, ordinary.Body)
	}
	delete(a.Attributes, "base_url")
	if _, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), a); err != nil {
		t.Fatal(err)
	}
	f.refuse(hdr, quote, "")
	f.baseline(hdr, "")
	foreign := &keeperForeignClaude{}
	f.manager.RegisterExecutor(foreign)
	f.refuse(hdr, quote, "")
	if foreign.calls != 0 {
		t.Fatal("guard executed foreign Claude authority")
	}
	f.manager.RegisterExecutor(native.NewClaudeExecutor(f.cfg))
	f.refuse(hdr, quote, "")
}

type keeperTail struct {
	data    *strings.Reader
	resume  chan struct{}
	reached chan struct{}
	once    sync.Once
}

func (r *keeperTail) Read(b []byte) (int, error) {
	n, err := r.data.Read(b)
	if err != io.EOF {
		return n, err
	}
	r.once.Do(func() { close(r.reached) })
	<-r.resume
	return 0, io.EOF
}

type keeperStopWriter struct {
	*httptest.ResponseRecorder
	stop, resume chan struct{}
}

func (w *keeperStopWriter) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(`"type":"message_stop"`)) {
		closeIfOpen(w.stop)
		<-w.resume
	}
	return w.ResponseRecorder.Write(b)
}

func TestKeeperPinGatewayOrdinaryPendingStop(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	hdr := keeperHeaders()
	baseline, quote := f.baseline(hdr, "")
	tail := &keeperTail{data: strings.NewReader(keeperSSE), reached: make(chan struct{}), resume: make(chan struct{})}
	defer closeIfOpen(tail.resume)
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		if !call.guarded {
			return keeperPeerReply(req, 200, "text/event-stream", tail)
		}
		return nil
	})
	out := &keeperStopWriter{ResponseRecorder: httptest.NewRecorder(), stop: make(chan struct{}), resume: make(chan struct{})}
	defer closeIfOpen(out.resume)
	req := f.request(http.MethodPost, "/v1/messages", keeperClient, keeperBody(`,"stream":true`), hdr)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.handler.ServeHTTP(out, req)
	}()
	awaitKeeperSignal(t, out.stop)
	f.refuse(hdr, quote, "")
	close(out.resume)
	select {
	case <-done:
	case <-tail.reached:
		t.Fatal("ordinary Messages read beyond message_stop and waited for upstream EOF")
	case <-time.After(10 * time.Second):
		t.Fatal("ordinary Messages did not complete after delivering message_stop")
	}
	if out.Body.String() != strings.ReplaceAll(keeperSSE, "\r\n", "\n") {
		t.Fatalf("ordinary frames modified: %s", out.Body)
	}
	keeperReceipt(t, f.guarded(hdr, quote, ""), baseline.Header().Get("X-Provimux-Account"))

	hdr.Set("X-Session-Affinity", "ordinary-stop-buffered-error")
	f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
		return keeperPeerReply(req, 200, "text/event-stream", strings.NewReader(keeperSSE+"event: error\ndata: {\"type\":\"error\"}\n\n"))
	})
	ordinaryWithError := f.send("/v1/messages", keeperClient, `,"stream":true`, hdr)
	if ordinaryWithError.Body.String() != strings.ReplaceAll(keeperSSE, "\r\n", "\n") {
		t.Fatalf("ordinary frames modified by buffered tail: %s", ordinaryWithError.Body)
	}
	f.refuse(hdr, quote, "")
}

// An ordinary answer whose upstream Message holds a receipt field, in its JSON
// body or on any event of its stream, reaches its caller as the upstream sent
// it but records no row: a pin on it refuses with zero sends. A clean ordinary
// answer after it can be kept again. Responses does the same.
func TestKeeperPinGatewayOrdinaryReceiptFieldsRecordNoRow(t *testing.T) {
	for _, position := range []string{"json", "message_start", "message_delta", "message_stop"} {
		for _, field := range []string{
			`"provimux_account":"foreign"`, `"provimux_billing_mode":"included"`,
			`"provimux_answered_attempt":{"type":"provimux.answered_attempt","account":"foreign"}`,
		} {
			name, _, _ := strings.Cut(field, ":")
			t.Run(position+"/"+strings.Trim(name, `"`), func(t *testing.T) {
				media, upstream, extra := "text/event-stream", "", `,"stream":true`
				switch position {
				case "json":
					media, extra = "application/json", ""
					upstream = strings.Replace(keeperResponse, `"type":"message"`, `"type":"message",`+field, 1)
				case "message_start":
					upstream = strings.Replace(keeperSSE, `"role":"assistant"`, `"role":"assistant",`+field, 1)
				default:
					upstream = strings.Replace(keeperSSE, `"type":"`+position+`"`, `"type":"`+position+`",`+field, 1)
				}
				f := newKeeperFixture(t, nil, "k")
				hdr := keeperHeaders()
				f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
					return keeperPeerReply(req, 200, media, &keeperSplitReader{data: upstream})
				})
				ordinary, quote := f.baseline(hdr, extra)
				if want := strings.ReplaceAll(upstream, "\r\n", "\n"); ordinary.Body.String() != want {
					t.Fatalf("ordinary answer modified:\n%s\nwant:\n%s", ordinary.Body, want)
				}
				f.refuse(hdr, quote, extra)
				f.peer.respond(nil)
				ordinary, quote = f.baseline(hdr, extra)
				keeperReceipt(t, f.guarded(hdr, quote, ""), ordinary.Header().Get("X-Provimux-Account"))
			})
		}
	}
}

type keeperInterruptedWriter struct {
	*httptest.ResponseRecorder
	stream, short, flush bool
	failed               bool
}

func (w *keeperInterruptedWriter) Write(b []byte) (int, error) {
	if w.stream && !bytes.Contains(b, []byte(`"type":"message_stop"`)) {
		return w.ResponseRecorder.Write(b)
	}
	w.failed = true
	if w.flush {
		return w.ResponseRecorder.Write(b)
	}
	if w.short {
		return w.ResponseRecorder.Write(b[:len(b)/2])
	}
	return 0, io.ErrClosedPipe
}

func (w *keeperInterruptedWriter) FlushError() error {
	if w.flush && w.failed {
		return io.ErrClosedPipe
	}
	w.ResponseRecorder.Flush()
	return nil
}

func TestKeeperPinGatewayUndeliveredAnswer(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	baseline, quote := f.baseline(keeperHeaders(), "")
	for _, tc := range []struct {
		name                 string
		stream, short, flush bool
	}{
		{name: "JSON closed pipe"},
		{name: "JSON short write", short: true},
		{name: "SSE stop closed pipe", stream: true},
		{name: "SSE stop flush failure", stream: true, flush: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hdr := keeperHeaders()
			hdr.Set("X-Session-Affinity", "delivery-"+strings.ReplaceAll(tc.name, " ", "-"))
			extra := ""
			if tc.stream {
				extra = `,"stream":true`
			}
			writer := &keeperInterruptedWriter{ResponseRecorder: httptest.NewRecorder(), stream: tc.stream, short: tc.short, flush: tc.flush}
			req := f.request(http.MethodPost, "/v1/messages", keeperClient, keeperBody(extra), hdr)
			f.handler.ServeHTTP(writer, req)
			if !writer.failed || (!tc.stream && !tc.short && writer.Body.Len() != 0) {
				t.Fatalf("downstream failure fixture did not run, wrote %d bytes", writer.Body.Len())
			}
			f.refuse(hdr, quote, "")
			f.baseline(hdr, extra)
			keeperReceipt(t, f.guarded(hdr, quote, ""), baseline.Header().Get("X-Provimux-Account"))
		})
	}
}

type keeperDeliveryWriter struct {
	*httptest.ResponseRecorder
	pipe                                *io.PipeWriter
	bufferFirst                         bool
	writes, written, flushes, failFlush int
}

func (w *keeperDeliveryWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.bufferFirst && w.writes == 1 {
		return len(p), nil
	}
	var n int
	var err error
	if w.pipe != nil {
		n, err = w.pipe.Write(p)
	} else {
		n, err = w.ResponseRecorder.Write(p)
	}
	w.written += n
	return n, err
}

func (w *keeperDeliveryWriter) FlushError() error {
	w.flushes++
	if w.flushes == w.failFlush {
		return io.ErrClosedPipe
	}
	w.ResponseRecorder.Flush()
	return nil
}

func keeperClosedPipe(t *testing.T) *io.PipeWriter {
	t.Helper()
	reader, writer := io.Pipe()
	_ = reader.Close()
	t.Cleanup(func() { _ = writer.Close() })
	return writer
}

func TestKeeperPinGatewayBufferedJSONDelivery(t *testing.T) {
	const minBytes = 1024
	for _, encoding := range []string{"gzip", "zstd", "identity"} {
		for _, size := range []string{"small", "large"} {
			t.Run(encoding+"/"+size, func(t *testing.T) {
				f := newKeeperFixture(t, func(cfg *config.Config) {
					cfg.ResponseCompression.MinBytes = minBytes
				}, "k")
				response := keeperResponse
				wantEncoding := ""
				if size == "large" {
					response = strings.Replace(response, `"text":"ok"`, `"text":"`+strings.Repeat("x", minBytes)+`"`, 1)
					if encoding != "identity" {
						wantEncoding = encoding
					}
				}
				f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
					if call.guarded {
						return nil
					}
					return keeperPeerReply(req, 200, "application/json", strings.NewReader(response))
				})

				hdr := keeperHeaders()
				hdr.Set("Accept-Encoding", encoding)
				writer := &keeperDeliveryWriter{ResponseRecorder: httptest.NewRecorder(), pipe: keeperClosedPipe(t)}
				// Accept gzip's initial header into a transport buffer so the
				// closed pipe surfaces when the compressor closes.
				writer.bufferFirst = wantEncoding == "gzip"
				f.handler.ServeHTTP(writer, f.request(http.MethodPost, "/v1/messages", keeperClient, keeperBody(""), hdr))
				marker, entry := writer.Header().Get("X-Provimux-Account"), writer.Header().Get("X-Provimux-Entry")
				if marker == "" || entry == "" || writer.writes == 0 || writer.written != 0 || writer.flushes != 0 ||
					(writer.bufferFirst && writer.writes < 2) ||
					writer.Header().Get("Content-Encoding") != wantEncoding || len(f.peer.calls()) != 1 {
					t.Fatalf("closed pipe fixture: writes=%d delivered=%d flushes=%d encoding=%q arrivals=%v",
						writer.writes, writer.written, writer.flushes, writer.Header().Get("Content-Encoding"), f.peer.calls())
				}
				quote := fmt.Sprintf(`%s; entry=%q; cache="5m"`, marker, entry)
				hdr.Del("Accept-Encoding") // The guarded probe inspects the plain 412 or receipt.
				f.refuse(hdr, quote, "")

				compressed := hdr.Clone()
				compressed.Set("Accept-Encoding", encoding)
				out, deliveredQuote := f.baseline(compressed, "")
				if got := out.Header().Get("Content-Encoding"); got != wantEncoding {
					t.Fatalf("Content-Encoding = %q, want %q", got, wantEncoding)
				}
				var reader io.Reader = out.Body
				switch wantEncoding {
				case "gzip":
					decoder, err := gzip.NewReader(reader)
					if err != nil {
						t.Fatal(err)
					}
					defer decoder.Close()
					reader = decoder
				case "zstd":
					decoder, err := zstd.NewReader(reader)
					if err != nil {
						t.Fatal(err)
					}
					defer decoder.Close()
					reader = decoder
				}
				if body, err := io.ReadAll(reader); err != nil || string(body) != response || out.Flushed {
					t.Fatalf("ordinary JSON response: bytes=%d readErr=%v flushed=%v", len(body), err, out.Flushed)
				}
				keeperReceipt(t, f.guarded(hdr, deliveredQuote, ""), marker)
			})
		}
	}
}

type keeperDrainWriter struct {
	*httptest.ResponseRecorder
	entered, resume chan struct{}
}

func (w *keeperDrainWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.resume
	return w.ResponseRecorder.Write(p)
}

func TestKeeperPinGatewayBufferedJSONStaysPending(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	hdr := keeperHeaders()
	baseline, quote := f.baseline(hdr, "")
	req := f.request(http.MethodPost, "/v1/messages", keeperClient, keeperBody(""), hdr)
	req.Header.Set("Accept-Encoding", "gzip") // A small body will first reach the writer during drain.
	w := &keeperDrainWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.handler.ServeHTTP(w, req)
	}()
	defer func() {
		closeIfOpen(w.resume)
		<-done
	}()
	awaitKeeperSignal(t, w.entered)
	f.refuse(hdr, quote, "")
	close(w.resume)
	awaitKeeperSignal(t, done)
	keeperReceipt(t, f.guarded(hdr, quote, ""), baseline.Header().Get("X-Provimux-Account"))
}

func TestKeeperPinGatewayCompressedSSEDelivery(t *testing.T) {
	for _, encoding := range []string{"gzip", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			f := newKeeperFixture(t, nil, "k")
			const stream = `,"stream":true`
			baseline, quote := f.baseline(keeperHeaders(), "")
			hdr := keeperHeaders()
			hdr.Set("Accept-Encoding", encoding)
			deliver := func(writer *keeperDeliveryWriter) {
				f.handler.ServeHTTP(writer, f.request(http.MethodPost, "/v1/messages", keeperClient, keeperBody(stream), hdr))
				if got := writer.Header().Get("Content-Encoding"); got != encoding {
					t.Fatalf("Content-Encoding = %q, want %q", got, encoding)
				}
			}
			success := &keeperDeliveryWriter{ResponseRecorder: httptest.NewRecorder()}
			deliver(success)
			if success.flushes == 0 || success.written == 0 {
				t.Fatal("compressed stream did not flush")
			}
			keeperReceipt(t, f.guarded(keeperHeaders(), quote, ""), baseline.Header().Get("X-Provimux-Account"))

			hdr.Set("X-Session-Affinity", "compressed-sse-closed")
			closed := &keeperDeliveryWriter{ResponseRecorder: httptest.NewRecorder(), pipe: keeperClosedPipe(t)}
			deliver(closed)
			if closed.writes == 0 || closed.written != 0 {
				t.Fatalf("closed pipe: writes=%d delivered=%d", closed.writes, closed.written)
			}
			f.refuse(hdr, quote, "")

			hdr.Set("X-Session-Affinity", "compressed-sse-flush")
			failed := &keeperDeliveryWriter{ResponseRecorder: httptest.NewRecorder(), failFlush: success.flushes}
			deliver(failed)
			if failed.flushes != failed.failFlush || failed.written == 0 {
				t.Fatalf("terminal flush failure: flushes=%d want=%d delivered=%d", failed.flushes, failed.failFlush, failed.written)
			}
			f.refuse(hdr, quote, "")
		})
	}
}

func TestKeeperPinGatewayMixedContinuationOwners(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	const owner = "keeper-antigravity-fixture"
	registry.GetGlobalRegistry().RegisterClient(owner, "antigravity", []*registry.ModelInfo{{ID: keeperModel, OwnedBy: "antigravity"}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(owner) })
	providers := registry.GetGlobalRegistry().GetModelProviders(keeperModel)
	if !slices.Contains(providers, "claude") || !slices.Contains(providers, "antigravity") {
		t.Fatalf("wanted mixed model route, got %v", providers)
	}
	hdr := keeperHeaders()
	ordinary, quote := f.baseline(hdr, "")
	session.RememberAntigravityContinuationAuth(session.CallerScope(keeperClient), "keeper-foreign-owner", owner)
	for _, stream := range []string{"", `,"stream":true`} {
		f.refuse(hdr, quote, `,"continuationToken":"keeper-foreign-owner"`+stream)
		f.refuse(hdr, quote, `,"continuation_token":"keeper-owner-missing"`+stream)
	}
	keeperReceipt(t, f.guarded(hdr, quote, ""), ordinary.Header().Get("X-Provimux-Account"))
}

type keeperUsageSink struct {
	since   time.Time
	records chan usage.Record
}

func (sink keeperUsageSink) HandleUsage(_ context.Context, record usage.Record) {
	if record.AuthID == "keeper-k" && !record.RequestedAt.Before(sink.since) {
		select {
		case sink.records <- record:
		default:
		}
	}
}

func TestKeeperPinGatewayLocalRefusalUsage(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	records := make(chan usage.Record, 16)
	usage.RegisterNamedPlugin(t.Name(), keeperUsageSink{since: time.Now(), records: records})
	t.Cleanup(func() { usage.RegisterNamedPlugin(t.Name(), keeperUsageSink{}) })
	nextRecord := func() usage.Record {
		select {
		case record := <-records:
			return record
		case <-time.After(10 * time.Second):
			t.Fatal("usage record did not arrive")
			return usage.Record{}
		}
	}
	hdr := keeperHeaders()
	ordinary, quote := f.baseline(hdr, "")
	if baseline := nextRecord(); baseline.Failed || baseline.Detail.InputTokens != 8 {
		t.Fatalf("unexpected baseline usage %+v", baseline.Detail)
	}
	marker := ordinary.Header().Get("X-Provimux-Account")
	mismatch := strings.Replace(quote, `cache="5m"`, `cache="1h"`, 1)
	for _, stream := range []string{"", `,"stream":true`} {
		before, _ := f.manager.GetByID("keeper-k")
		f.refuse(hdr, mismatch, stream)
		// The valid quote passes the early gate. Only the prepared body's
		// different retention causes the final-wire refusal.
		body := strings.Replace(keeperBody(stream), `"ttl":"5m"`, `"ttl":"1h"`, 1)
		req := f.request(http.MethodPost, keeperpin.MessagesPath, keeperClient, body, keeperQuoteHeader(hdr, quote))
		out := httptest.NewRecorder()
		arrivals := len(f.peer.calls())
		f.handler.ServeHTTP(out, req)
		if out.Code != 412 || out.Body.String() != keeperpin.RefusalBody || len(f.peer.calls()) != arrivals {
			t.Fatalf("final-wire refusal stream=%t: status=%d body=%s arrivals=%v", stream != "", out.Code, out.Body, f.peer.calls()[arrivals:])
		}
		after, _ := f.manager.GetByID("keeper-k")
		if after.Success != before.Success || after.Failed != before.Failed || after.Generation != before.Generation {
			t.Fatal("local refusal changed credential accounting")
		}
		// The usage dispatcher is FIFO. This successful request fences the local
		// refusal, so a failed usage record cannot arrive after the check.
		success := f.guarded(hdr, quote, stream)
		wantInput := int64(8)
		if stream == "" {
			keeperReceipt(t, success, marker)
		} else {
			if success.Code != 200 || !strings.Contains(success.Body.String(), `"provimux_account":"`+marker+`"`) {
				t.Fatalf("successful stream status=%d body=%s", success.Code, success.Body)
			}
			wantInput = 0 // The fixture stream reports only its output token.
		}
		if record := nextRecord(); record.Failed || record.Detail.InputTokens != wantInput || record.Detail.OutputTokens != 1 {
			t.Errorf("stream=%t: expected only the successful control usage, failed=%v detail=%+v", stream != "", record.Failed, record.Detail)
			if record.Failed {
				nextRecord() // Drain the successful fence before checking the other mode.
			}
		}
	}
	for _, stream := range []string{"", `,"stream":true`} {
		f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
			return keeperPeerReply(req, 503, "application/json", strings.NewReader(`{"type":"error","error":{"type":"overloaded_error","message":"fixture unavailable"}}`))
		})
		before := len(f.peer.calls())
		if out := f.guarded(hdr, quote, stream); out.Code != 503 || len(f.peer.calls()) != before+1 {
			t.Fatalf("stream=%t: upstream failure control %d, peer attempts %d", stream != "", out.Code, len(f.peer.calls())-before)
		}
		if record := nextRecord(); !record.Failed || record.Fail.StatusCode != 503 {
			t.Fatalf("stream=%t: want a failed 503 usage record, got failed=%v status=%d", stream != "", record.Failed, record.Fail.StatusCode)
		}
		f.peer.respond(nil)
		f.heal("keeper-k")
		_, quote = f.baseline(hdr, "")
		if record := nextRecord(); record.Failed || record.Detail.InputTokens != 8 || record.Detail.OutputTokens != 1 {
			t.Fatalf("stream=%t: expected one failure before the successful control, got failed=%v detail=%+v", stream != "", record.Failed, record.Detail)
		}
	}
}

type keeperPoolExecutor struct {
	*native.ClaudeExecutor
	provider string
}

func (e *keeperPoolExecutor) Identifier() string { return e.provider }

func TestKeeperPinGatewayPhysicalModelPool(t *testing.T) {
	const pool = "keeper-physical-pool"
	f := newKeeperFixture(t, func(cfg *config.Config) {
		cfg.OpenAICompatibility = []config.OpenAICompatibility{{
			Name: pool,
			Models: []config.OpenAICompatibilityModel{
				{Name: keeperModel, Alias: keeperModel},
				{Name: "claude-haiku-4-5", Alias: keeperModel},
			},
		}}
	}, "k")
	f.manager.SetConfig(f.cfg)
	hdr := keeperHeaders()
	_, quote := f.baseline(hdr, "")

	// Configured physical pools on this base are compatibility routes. Keep
	// the same slot and wire signer, and move its public name to such a pool.
	k, _ := f.manager.GetByID("keeper-k")
	k.Attributes["compat_name"] = pool
	provider := util.OpenAICompatibleProviderKey(pool)
	f.manager.RegisterExecutor(&keeperPoolExecutor{ClaudeExecutor: native.NewClaudeExecutor(f.cfg), provider: provider})
	registry.GetGlobalRegistry().RegisterClient(k.ID, provider, []*registry.ModelInfo{{ID: keeperModel, OwnedBy: "anthropic"}})
	if _, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), k); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out := f.send("/v1/messages", keeperClient, "", hdr)
		if out.Code != 200 {
			t.Fatalf("ordinary physical pool: %d %s", out.Code, out.Body)
		}
	}
	calls := f.peer.calls()
	if len(calls) != 3 || calls[1].model == calls[2].model || calls[1].token != calls[2].token {
		t.Fatalf("ordinary physical pool did not rotate within one account: %v", calls)
	}
	f.refuse(hdr, quote, "")
}

type keeperPlugin struct {
	active    bool
	synthetic bool
	calls     int
}

func (p *keeperPlugin) InterceptRequestBeforeAuth(context.Context, pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	if p.active {
		p.calls++
		if p.synthetic {
			return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: 200, ResponseBody: []byte(keeperResponse)}
		}
	}
	return pluginapi.RequestInterceptResponse{}
}

func (p *keeperPlugin) InterceptRequestAfterAuth(context.Context, pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	if p.active {
		p.calls++
	}
	return pluginapi.RequestInterceptResponse{}
}

func (p *keeperPlugin) InterceptResponse(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	if p.active {
		p.calls++
	}
	return pluginapi.ResponseInterceptResponse{}
}

func (p *keeperPlugin) InterceptStreamChunk(context.Context, pluginapi.StreamChunkInterceptRequest) pluginapi.StreamChunkInterceptResponse {
	if p.active {
		p.calls++
	}
	return pluginapi.StreamChunkInterceptResponse{}
}

func (p *keeperPlugin) HasStreamInterceptors() bool { return p.active }

func (p *keeperPlugin) PickAuth(context.Context, pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, error) {
	if p.active {
		p.calls++
	}
	return pluginapi.SchedulerPickResponse{}, false, nil
}

func TestKeeperPinGatewayPluginAndHomeGate(t *testing.T) {
	f := newKeeperFixture(t, nil, "k")
	host := &keeperPlugin{}
	server := api.NewServer(f.cfg, f.manager, sdkaccess.NewManager(), filepath.Join(t.TempDir(), "config.yaml"), api.WithPluginInterceptorHost(host))
	f.handler = server.Handler()
	f.manager.SetPluginScheduler(host)
	hdr := keeperHeaders()
	ordinary, quote := f.baseline(hdr, "")
	host.active = true
	keeperReceipt(t, f.guarded(hdr, quote, ""), ordinary.Header().Get("X-Provimux-Account"))
	stream := f.guarded(hdr, quote, `,"stream":true`)
	if !strings.Contains(stream.Body.String(), "provimux_account") || host.calls != 0 {
		t.Fatalf("guard reached plugin, calls=%d status=%d body=%s", host.calls, stream.Code, stream.Body)
	}
	host.synthetic = true
	ordinary = f.send("/v1/messages", keeperClient, "", hdr)
	if ordinary.Code != 200 || ordinary.Body.String() != keeperResponse || host.calls == 0 {
		t.Fatalf("plugin synthetic ordinary fixture: %d %s, calls=%d", ordinary.Code, ordinary.Body, host.calls)
	}
	f.refuse(hdr, quote, "")
	host.active = false
	f.baseline(hdr, "")
	f.cfg.Home.Enabled = true
	f.manager.SetConfig(f.cfg)
	homeServer := api.NewServer(f.cfg, f.manager, sdkaccess.NewManager(), filepath.Join(t.TempDir(), "config.yaml"))
	f.handler = homeServer.Handler()
	f.refuse(hdr, quote, "")
}
