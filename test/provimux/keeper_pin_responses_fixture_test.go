package provimux

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The Responses keeper pin: OpenAI API keys behind the Codex executor, answered
// by a receiving peer that counts every request it gets.

const responsesKeeperModel = "gpt-5.5"
const responsesKeeperSession = "responses-keeper-fixture-session"

func responsesKeeperObject(status, extra string) string {
	return `{"id":"resp_keeper_fixture","object":"response","created_at":1,"model":"` + responsesKeeperModel + `","status":"` + status + `"` + extra +
		`,"output":[{"type":"message","id":"msg_keeper_fixture","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
		`"usage":{"input_tokens":8,"output_tokens":1,"total_tokens":9}}`
}

func responsesKeeperSSE(terminal string) string {
	return "event: response.created\r\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_keeper_fixture\",\"object\":\"response\",\"model\":\"" + responsesKeeperModel + "\",\"status\":\"in_progress\",\"output\":[]}}\r\n\r\n" +
		"event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_keeper_fixture\",\"output_index\":0,\"content_index\":0,\"delta\":\"ok\"}\r\n\r\n" +
		terminal
}

func responsesKeeperCompleted() string {
	return "event: response.completed\r\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":" + responsesKeeperObject("completed", "") + "}\r\n\r\n"
}

// responsesKeeperReply answers every Responses request as OpenAI does: the
// Codex executor streams upstream for JSON and SSE callers alike.
func responsesKeeperReply(req *http.Request, _ keeperArrival) *http.Response {
	return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesKeeperSSE(responsesKeeperCompleted())})
}

type responsesKeeperWire struct {
	mu   sync.Mutex
	seen []*http.Request
}

func (w *responsesKeeperWire) record(req *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, req.Clone(req.Context()))
}

func (w *responsesKeeperWire) last() *http.Request {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen[len(w.seen)-1]
}

type responsesKeeperFixture struct {
	*keeperFixture
	wire *responsesKeeperWire
}

// newResponsesKeeperFixture registers OpenAI API keys ra and rb (or the named
// ones) at equal priority; setup adjusts the config and edit a key before
// either is in use.
func newResponsesKeeperFixture(t *testing.T, setup func(*config.Config), edit func(*coreauth.Auth), only ...string) *responsesKeeperFixture {
	t.Helper()
	sessionRouteStart(t)
	t.Cleanup(origin.ShippedGatewayForTests(true))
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
	wire := &responsesKeeperWire{}
	peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		wire.record(req)
		return responsesKeeperReply(req, call)
	})
	manager.SetRoundTripperProvider(peer)
	// The protocol-3 receipt settles through the usage hooks the service installs.
	manager.SetProvimuxUsageHooks(&coreauth.ProvimuxUsageHooks{})
	manager.RegisterExecutor(native.NewCodexAutoExecutor(cfg))
	if len(only) == 0 {
		only = []string{"ra", "rb"}
	}
	for _, name := range only {
		auth := &coreauth.Auth{ID: "keeper-" + name, Provider: "codex", Status: coreauth.StatusActive,
			Attributes: map[string]string{"priority": "-13", "auth_kind": "apikey", "api_key": "token-" + name, "base_url": "https://api.openai.com/v1"}}
		if edit != nil {
			edit(auth)
		}
		if _, err := manager.Register(coreauth.WithSkipPersist(t.Context()), auth); err != nil {
			t.Fatal(err)
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: responsesKeeperModel, OwnedBy: "openai"}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
	}
	server := api.NewServer(cfg, manager, sdkaccess.NewManager(), filepath.Join(tmp, "config.yaml"))
	prior := logging.SetProvimuxAnsweredBy(true)
	coreauth.SetProvimuxMarkerKey([]byte("keeper-fixture-test-marker-key"))
	t.Cleanup(func() {
		coreauth.SetProvimuxMarkerKey(nil)
		logging.SetProvimuxAnsweredBy(prior)
	})
	return &responsesKeeperFixture{keeperFixture: &keeperFixture{t: t, manager: manager, peer: peer, cfg: cfg, handler: server.Handler()}, wire: wire}
}

// responsesKeeperBody is a Pi Responses turn: its session is the prompt cache
// key, with a stated cache ttl.
func responsesKeeperBody(extra string) string {
	return `{"model":"` + responsesKeeperModel + `","input":[{"role":"user","content":[{"type":"input_text","text":"keep fixture"}]}],` +
		`"prompt_cache_key":"` + responsesKeeperSession + `","prompt_cache_options":{"ttl":"24h"},"max_output_tokens":64` + extra + "}"
}

func responsesKeeperHeaders() http.Header {
	return http.Header{"X-Client-Request-Id": {responsesKeeperSession}, handlers.ProvimuxProtocolHeader: {"3"}}
}

func (f *responsesKeeperFixture) post(path, body string, headers http.Header) *httptest.ResponseRecorder {
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodPost, path, keeperClient, body, headers))
	return out
}

// baseline answers one ordinary turn and returns the quote of its account and
// entry with the ttl the body states.
func (f *responsesKeeperFixture) baseline(headers http.Header, body string) (*httptest.ResponseRecorder, string) {
	f.t.Helper()
	out := f.post("/v1/responses", body, headers)
	receipt := responsesReceipt(out)
	marker, entry := receipt.Get("account").String(), receipt.Get("entry").String()
	if out.Code != 200 || marker == "" || entry == "" {
		f.t.Fatalf("ordinary answer %d, receipt=%s headers=%v body=%s", out.Code, receipt.Raw, out.Header(), out.Body)
	}
	return out, fmt.Sprintf(`%s; entry="%s"; cache="24h"`, marker, entry)
}

func (f *responsesKeeperFixture) guarded(headers http.Header, quote, body string) *httptest.ResponseRecorder {
	return f.post(keeperpin.ResponsesPath, body, keeperQuoteHeader(headers, quote))
}

func (f *responsesKeeperFixture) refuse(headers http.Header, quote, body string) {
	f.t.Helper()
	before := len(f.peer.calls())
	out := f.guarded(headers, quote, body)
	if out.Code != 412 || out.Body.String() != keeperpin.RefusalBody || len(f.peer.calls()) != before {
		f.t.Fatalf("refusal status=%d body=%s arrivals=%v", out.Code, out.Body, f.peer.calls()[before:])
	}
}

// accept checks one guarded answer: exactly one guarded arrival at the pinned
// key, and the receipt naming the pinned account.
func (f *responsesKeeperFixture) accept(out *httptest.ResponseRecorder, before int, token, marker string) {
	f.t.Helper()
	calls := f.peer.calls()[before:]
	if len(calls) != 1 || !calls[0].guarded || calls[0].token != token || calls[0].path != "/v1/responses" {
		f.t.Fatalf("guarded arrivals %v", calls)
	}
	if receipt := responsesReceipt(out); out.Code != 200 || receipt.Get("account").String() != marker {
		f.t.Fatalf("guarded answer %d receipt=%s body=%s", out.Code, receipt.Raw, out.Body)
	}
}

// responsesReceipt reads the protocol-3 receipt of a JSON or SSE answer.
func responsesReceipt(out *httptest.ResponseRecorder) ojson.Result {
	body := out.Body.Bytes()
	if !strings.HasPrefix(out.Header().Get("Content-Type"), "text/event-stream") {
		return ojson.GetBytes(body, handlers.ProvimuxAnsweredAttemptField)
	}
	marker := []byte("event: " + handlers.ProvimuxAnsweredAttemptEvent + "\ndata: ")
	start := bytes.Index(body, marker)
	if start < 0 {
		return ojson.Result{}
	}
	rest := body[start+len(marker):]
	return ojson.ParseBytes(rest[:bytes.IndexByte(rest, '\n')])
}

func requireKeeperResponsesTerminal(t *testing.T, text, event string) {
	t.Helper()
	receipt := "event: " + handlers.ProvimuxAnsweredAttemptEvent + "\ndata: "
	terminal := "event: " + event + "\ndata: "
	frames := strings.Split(text, "\n\n")
	n := len(frames)
	if n < 3 || frames[n-1] != "" || !strings.HasPrefix(frames[n-2], terminal) || !strings.HasPrefix(frames[n-3], receipt) ||
		strings.Count(text, receipt) != 1 || strings.Count(text, terminal) != 1 {
		t.Fatalf("want one receipt followed by a blank-line-terminated %s frame, got %q", event, text)
	}
}

func TestKeeperPinResponsesHappyPath(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil)
	headers := responsesKeeperHeaders()
	for _, stream := range []string{"", `,"stream":true`} {
		_, quote := f.baseline(headers, responsesKeeperBody(stream))
		marker := strings.SplitN(quote, ";", 2)[0]
		token := f.peer.calls()[len(f.peer.calls())-1].token
		before := len(f.peer.calls())
		out := f.guarded(headers, quote, responsesKeeperBody(stream))
		f.accept(out, before, token, marker)
		sent := f.wire.last()
		if sent.URL.String() != "https://api.openai.com/v1/responses" || sent.Method != http.MethodPost || sent.Proto != "HTTP/1.1" ||
			len(sent.Header.Values("Authorization")) != 1 || sent.Header.Get("Authorization") != "Bearer "+token ||
			sent.Header.Get("Content-Encoding") != "" || sent.Header.Get("OpenAI-Organization") != "" || sent.Header.Get("OpenAI-Project") != "" {
			t.Fatalf("guarded wire %s %s %s %v", sent.Method, sent.URL, sent.Proto, sent.Header)
		}
		if stream != "" {
			requireKeeperResponsesTerminal(t, out.Body.String(), "response.completed")
		}
	}
}

// A keeper refresh capped by max_output_tokens. Streamed, as Pi sends it, the
// response.incomplete terminal is a successful answer behind its receipt. As
// JSON the executor reports the answer incomplete, so it fails closed after its
// one send: a sanitized server error with no receipt.
func TestKeeperPinResponsesCappedRefresh(t *testing.T) {
	capped := "event: response.incomplete\r\ndata: {\"type\":\"response.incomplete\",\"sequence_number\":2,\"response\":" +
		responsesKeeperObject("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`) + "}\r\n\r\n"
	for _, stream := range []string{"", `,"stream":true`} {
		t.Run(fmt.Sprint("stream=", stream != ""), func(t *testing.T) {
			f := newResponsesKeeperFixture(t, nil, nil, "ra")
			headers, body := responsesKeeperHeaders(), responsesKeeperBody(stream)
			ordinary, quote := f.baseline(headers, body)
			f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesKeeperSSE(capped)})
			})
			before := len(f.peer.calls())
			out := f.guarded(headers, quote, body)
			text := out.Body.String()
			if stream == "" {
				if calls := f.peer.calls()[before:]; len(calls) != 1 || !calls[0].guarded || out.Code < 500 || responsesReceipt(out).Exists() || strings.Contains(text, "response.incomplete") {
					t.Fatalf("capped JSON refresh: arrivals %v status=%d reply=%s", calls, out.Code, text)
				}
				return
			}
			f.accept(out, before, "token-ra", responsesReceipt(ordinary).Get("account").String())
			requireKeeperResponsesTerminal(t, text, "response.incomplete")
		})
	}
}

func (f *responsesKeeperFixture) cool(id string) {
	delay := 2 * time.Minute
	f.manager.MarkResult(f.t.Context(), coreauth.Result{
		AuthID: id, Provider: "codex", Model: responsesKeeperModel, RouteModel: responsesKeeperModel,
		Error: &coreauth.Error{HTTPStatus: 429, Message: "fixture cooldown"}, RetryAfter: &delay,
	})
}

func (f *responsesKeeperFixture) heal(id string) {
	f.manager.MarkResult(f.t.Context(), coreauth.Result{
		AuthID: id, Provider: "codex", Model: responsesKeeperModel, RouteModel: responsesKeeperModel, Success: true,
	})
}

func TestKeeperPinResponsesIngressAndIdentity(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil, "ra")
	headers := responsesKeeperHeaders()
	body := responsesKeeperBody("")
	_, quote := f.baseline(headers, body)

	// The pin belongs to its path; the path needs the pin.
	before := len(f.peer.calls())
	if out := f.post("/v1/responses", body, keeperQuoteHeader(headers, quote)); out.Code != 400 || len(f.peer.calls()) != before {
		t.Fatalf("pin on ordinary Responses %d %s", out.Code, out.Body)
	}
	if out := f.post(keeperpin.ResponsesPath, body, headers); out.Code != 400 || len(f.peer.calls()) != before {
		t.Fatalf("keeper path without pin %d %s", out.Code, out.Body)
	}
	// The receipt settles a guarded Responses answer, so protocol 3 is required.
	unnegotiated := headers.Clone()
	unnegotiated.Del(handlers.ProvimuxProtocolHeader)
	f.refuse(unnegotiated, quote, body)

	// The conversation is the one the ordinary turn named.
	other := headers.Clone()
	other.Set("X-Client-Request-Id", "another-session")
	f.refuse(other, quote, body)
	missing := headers.Clone()
	missing.Del("X-Client-Request-Id")
	f.refuse(missing, quote, body)
	conflicting := headers.Clone()
	conflicting.Set("X-Session-Affinity", "another-session")
	f.refuse(conflicting, quote, body)
	before = len(f.peer.calls())
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodPost, keeperpin.ResponsesPath, keeperOtherClient, body, keeperQuoteHeader(headers, quote)))
	if out.Code != 412 || len(f.peer.calls()) != before {
		t.Fatalf("another caller %d %s", out.Code, out.Body)
	}
	// A hosted video requires more than the single send the pin authorizes.
	f.refuse(headers, quote, responsesKeeperBody(`,"tools":[{"type":"video_read","execution":"server"}]`))
	// The executor drops previous_response_id, so a pin cannot follow it.
	f.refuse(headers, quote, responsesKeeperBody(`,"previous_response_id":"resp_earlier"`))

	// Another Pi carrier of the same session names the same conversation.
	affinity := http.Header{"X-Session-Affinity": {responsesKeeperSession}, handlers.ProvimuxProtocolHeader: {"3"}}
	before = len(f.peer.calls())
	f.accept(f.guarded(affinity, quote, body), before, "token-ra", strings.SplitN(quote, ";", 2)[0])

	// An ambiguous ordinary turn clears the conversation's row.
	if out := f.post("/v1/responses", body, conflicting); out.Code != 200 {
		t.Fatalf("ambiguous ordinary turn %d %s", out.Code, out.Body)
	}
	f.refuse(headers, quote, body)
}

// The Codex alias of the Responses route answers ordinary turns too, so its
// answers record and clear rows: a pin to the key that answered before it
// refuses, even once that key is healthy again, and a pin to the key that
// answered on it sends.
func TestKeeperPinResponsesCodexRouteAnswerCounts(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil)
	headers := responsesKeeperHeaders()
	body := responsesKeeperBody("")
	_, quoteA := f.baseline(headers, body)
	if f.peer.calls()[0].token != "token-ra" {
		t.Fatalf("expected ra first: %v", f.peer.calls())
	}
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		if call.token == "token-ra" {
			return keeperPeerReply(req, 503, "application/json", strings.NewReader(`{"error":{"type":"server_error","message":"fixture overload"}}`))
		}
		return responsesKeeperReply(req, call)
	})
	out := f.post("/backend-api/codex/responses", body, headers)
	receipt := responsesReceipt(out)
	if last := f.peer.calls()[len(f.peer.calls())-1]; out.Code != 200 || last.token != "token-rb" || receipt.Get("account").String() == "" {
		t.Fatalf("Codex route turn %d on %v, receipt=%s body=%s", out.Code, f.peer.calls(), receipt.Raw, out.Body)
	}
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		return responsesKeeperReply(req, call)
	})
	f.heal("keeper-ra")
	f.refuse(headers, quoteA, body)
	quoteB := fmt.Sprintf(`%s; entry="%s"; cache="24h"`, receipt.Get("account").String(), receipt.Get("entry").String())
	before := len(f.peer.calls())
	f.accept(f.guarded(headers, quoteB, body), before, "token-rb", receipt.Get("account").String())
}

// The pin names the entry that answered; any other entry refuses before a
// send, and the answered one still sends.
func TestKeeperPinResponsesEntryMismatch(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil, "ra")
	headers := responsesKeeperHeaders()
	body := responsesKeeperBody("")
	_, quote := f.baseline(headers, body)
	marker := strings.SplitN(quote, ";", 2)[0]
	for _, entry := range []string{"openai/gpt-5.4", "codex/gpt-5.5", "openai/gpt-5.5-mini"} {
		f.refuse(headers, fmt.Sprintf(`%s; entry="%s"; cache="24h"`, marker, entry), body)
	}
	before := len(f.peer.calls())
	f.accept(f.guarded(headers, quote, body), before, "token-ra", marker)
}

func TestKeeperPinResponsesModelListAdvertises(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil, "ra")
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", http.Header{handlers.ProvimuxProtocolHeader: {"3"}}))
	if list := ojson.GetBytes(out.Body.Bytes(), "keeper_pin"); out.Code != 200 || list.Raw != `["messages","responses"]` {
		t.Fatalf("protocol-3 list %d keeper_pin=%s", out.Code, list.Raw)
	}
	out = httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", nil))
	if ojson.GetBytes(out.Body.Bytes(), "keeper_pin").Exists() {
		t.Fatalf("an unnegotiated list carries keeper_pin: %s", out.Body)
	}
}

// Two keys at equal priority: the pin follows the key that gave the last
// ordinary answer, and any later change of authority refuses it.
func TestKeeperPinResponsesAccountsAndAuthority(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil)
	headers := responsesKeeperHeaders()
	body := responsesKeeperBody("")
	_, quoteA := f.baseline(headers, body)
	if f.peer.calls()[0].token != "token-ra" {
		t.Fatalf("expected ra first: %v", f.peer.calls())
	}
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		if call.token == "token-ra" {
			return keeperPeerReply(req, 503, "application/json", strings.NewReader(`{"error":{"type":"server_error","message":"fixture overload"}}`))
		}
		return responsesKeeperReply(req, call)
	})
	_, quoteB := f.baseline(headers, body)
	if last := f.peer.calls()[len(f.peer.calls())-1]; last.token != "token-rb" || quoteB == quoteA {
		t.Fatalf("failover did not answer on rb: %v", f.peer.calls())
	}
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		return responsesKeeperReply(req, call)
	})
	f.refuse(headers, quoteA, body)
	before := len(f.peer.calls())
	f.accept(f.guarded(headers, quoteB, body), before, "token-rb", strings.SplitN(quoteB, ";", 2)[0])

	// A config commit after the answer retires its authority.
	f.manager.SetConfig(f.cfg)
	f.refuse(headers, quoteB, body)
	_, quoteB = f.baseline(headers, body)
	f.manager.RegisterExecutor(native.NewCodexAutoExecutor(f.cfg))
	f.refuse(headers, quoteB, body)
}

// Home mode refuses the pin at the route, before the answer table is read:
// the same quote passes once the gateway is local again.
func TestKeeperPinResponsesHomeGate(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil)
	headers := responsesKeeperHeaders()
	body := responsesKeeperBody("")
	_, quote := f.baseline(headers, body)
	local := f.handler
	home := *f.cfg
	home.Home.Enabled = true
	f.handler = api.NewServer(&home, f.manager, sdkaccess.NewManager(), filepath.Join(t.TempDir(), "config.yaml")).Handler()
	f.refuse(headers, quote, body)
	f.handler = local
	before := len(f.peer.calls())
	f.accept(f.guarded(headers, quote, body), before, "token-ra", strings.SplitN(quote, ";", 2)[0])
}

func TestKeeperPinResponsesCredentialChanges(t *testing.T) {
	for name, change := range map[string]func(*responsesKeeperFixture, *coreauth.Auth){
		"disabled": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Disabled, a.Status = true, coreauth.StatusDisabled
			f.update(a)
		},
		"re-keyed":     func(f *responsesKeeperFixture, a *coreauth.Auth) { a.Attributes["api_key"] = "token-ra-2"; f.update(a) },
		"cooling down": func(f *responsesKeeperFixture, a *coreauth.Auth) { f.cool(a.ID) },
		"custom base URL": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Attributes["base_url"] = "https://relay.example/v1"
			f.update(a)
		},
		"websockets": func(f *responsesKeeperFixture, a *coreauth.Auth) { a.Attributes["websockets"] = "true"; f.update(a) },
		"http to websockets": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Attributes[coreauth.AttributeHTTPToWebsockets] = "true"
			f.update(a)
		},
		// The billing flip the other way: the same account ID now holds a login.
		"replaced by a Codex login": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			codexLoginAccount(a)
			f.update(a)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResponsesKeeperFixture(t, nil, nil, "ra")
			headers := responsesKeeperHeaders()
			body := responsesKeeperBody(`,"stream":true`)
			_, quote := f.baseline(headers, body)
			a, _ := f.manager.GetByID("keeper-ra")
			change(f, a)
			f.refuse(headers, quote, body)
		})
	}
}

func (f *responsesKeeperFixture) update(a *coreauth.Auth) {
	f.t.Helper()
	if _, err := f.manager.Update(coreauth.WithSkipPersist(f.t.Context()), a); err != nil {
		f.t.Fatal(err)
	}
}

// The quote's cache, the prompt cache key, the tier and payload rules must all
// leave the final request as the ordinary answer sent it.
func TestKeeperPinResponsesTermsAndPayloadRules(t *testing.T) {
	rule := func(header string, params map[string]any) config.PayloadRule {
		return config.PayloadRule{Models: []config.PayloadModelRule{{Name: responsesKeeperModel, Headers: map[string]string{header: "change"}}}, Params: params}
	}
	f := newResponsesKeeperFixture(t, func(cfg *config.Config) {
		cfg.Payload.Override = []config.PayloadRule{
			rule("X-Fixture-Tier", map[string]any{"service_tier": "flex"}),
			rule("X-Fixture-Ttl", map[string]any{"prompt_cache_options.ttl": "1h"}),
			rule("X-Fixture-Key", map[string]any{"prompt_cache_key": "another-key"}),
			rule("X-Fixture-Retention", map[string]any{"prompt_cache_retention": "24h"}),
			rule("X-Fixture-Option", map[string]any{"prompt_cache_options.scope": "org"}),
		}
	}, nil, "ra")
	headers := responsesKeeperHeaders()
	body := responsesKeeperBody("")
	_, quote := f.baseline(headers, body)
	f.refuse(headers, strings.Replace(quote, `; cache="24h"`, "", 1), body)
	f.refuse(headers, strings.Replace(quote, `cache="24h"`, `cache="1h"`, 1), body)
	f.refuse(headers, quote, strings.Replace(body, `"ttl":"24h"`, `"ttl":"1h"`, 1))
	f.refuse(headers, quote, strings.Replace(body, `"prompt_cache_key":"`+responsesKeeperSession+`"`, `"prompt_cache_key":"another-key"`, 1))
	f.refuse(headers, quote, responsesKeeperBody(`,"service_tier":"priority"`))
	for _, field := range []string{"X-Fixture-Tier", "X-Fixture-Ttl", "X-Fixture-Key", "X-Fixture-Retention", "X-Fixture-Option"} {
		changed := headers.Clone()
		changed.Set(field, "change")
		f.refuse(changed, quote, body)
	}
	before := len(f.peer.calls())
	f.accept(f.guarded(headers, quote, body), before, "token-ra", strings.SplitN(quote, ";", 2)[0])

	// An omitted cache asserts that the request carries none.
	plain := strings.Replace(body, `"prompt_cache_options":{"ttl":"24h"},`, "", 1)
	_, quote = f.baseline(headers, plain)
	uncached := strings.Replace(quote, `; cache="24h"`, "", 1)
	f.refuse(headers, quote, plain)
	before = len(f.peer.calls())
	f.accept(f.guarded(headers, uncached, plain), before, "token-ra", strings.SplitN(quote, ";", 2)[0])
}

// After admission the gateway sends once: an upstream failure is the answer,
// never a retry, and a failed or unfinished stream earns no receipt.
func TestKeeperPinResponsesSendsOnce(t *testing.T) {
	f := newResponsesKeeperFixture(t, nil, nil)
	headers := responsesKeeperHeaders()
	for _, stream := range []string{"", `,"stream":true`} {
		body := responsesKeeperBody(stream)
		_, quote := f.baseline(headers, body)
		token := f.peer.calls()[len(f.peer.calls())-1].token
		for name, reply := range map[string]func(*http.Request) *http.Response{
			"503": func(req *http.Request) *http.Response {
				return keeperPeerReply(req, 503, "application/json", strings.NewReader(`{"error":{"type":"server_error","message":"fixture overload"}}`))
			},
			"failed": func(req *http.Request) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesKeeperSSE(
					"event: response.failed\r\ndata: {\"type\":\"response.failed\",\"sequence_number\":2,\"response\":" + responsesKeeperObject("failed", `,"error":{"code":"server_error","message":"fixture"}`) + "}\r\n\r\n")})
			},
			"event name and type disagree": func(req *http.Request) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesKeeperSSE(
					strings.Replace(responsesKeeperCompleted(), "event: response.completed", "event: response.in_progress", 1))})
			},
			"truncated": func(req *http.Request) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesKeeperSSE("")})
			},
		} {
			f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
				f.wire.record(req)
				if call.guarded {
					return reply(req)
				}
				return responsesKeeperReply(req, call)
			})
			before := len(f.peer.calls())
			out := f.guarded(headers, quote, body)
			calls := f.peer.calls()[before:]
			if len(calls) != 1 || !calls[0].guarded || calls[0].token != token || responsesReceipt(out).Exists() ||
				(out.Code == 200 && !strings.Contains(out.Body.String(), "event: error")) || out.Code == 412 {
				t.Fatalf("%s stream=%q: status=%d calls=%v body=%s", name, stream, out.Code, calls, out.Body)
			}
			f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
				f.wire.record(req)
				return responsesKeeperReply(req, call)
			})
			f.manager.MarkResult(t.Context(), coreauth.Result{AuthID: "keeper-" + strings.TrimPrefix(token, "token-"), Provider: "codex",
				Model: responsesKeeperModel, RouteModel: responsesKeeperModel, Success: true})
			_, quote = f.baseline(headers, body)
			token = f.peer.calls()[len(f.peer.calls())-1].token
		}
	}
}

// No byte leaves before the one send is released, so a refusal stays a 412 even
// with keep-alives on; once released, keep-alives cover a slow answer.
func TestKeeperPinResponsesHeartbeatsAfterRelease(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint("stream=", stream), func(t *testing.T) {
			f := newResponsesKeeperFixture(t, func(cfg *config.Config) {
				cfg.NonStreamKeepAliveInterval = 1
				cfg.Streaming.KeepAliveSeconds = 1
				cfg.Streaming.SendKeepAliveBeforeFT = true
			}, nil, "ra")
			headers := responsesKeeperHeaders()
			extra, heartbeat := "", "\n"
			if stream {
				extra, heartbeat = `,"stream":true`, ": keep-alive\n\n"
			}
			body := responsesKeeperBody(extra)
			_, quote := f.baseline(headers, body)
			f.refuse(headers, strings.Replace(quote, `cache="24h"`, `cache="1h"`, 1), body)

			resume, entered := make(chan struct{}), make(chan struct{})
			f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
				f.wire.record(req)
				close(entered)
				<-resume
				return responsesKeeperReply(req, call)
			})
			result := &keeperFlusher{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{}, 10)}
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.handler.ServeHTTP(result, f.request(http.MethodPost, keeperpin.ResponsesPath, keeperClient, body, keeperQuoteHeader(headers, quote)))
			}()
			awaitKeeperSignal(t, entered)
			awaitKeeperSignal(t, result.flushed)
			close(resume)
			awaitKeeperSignal(t, done)
			if !strings.HasPrefix(result.Body.String(), heartbeat) || !responsesReceipt(result.ResponseRecorder).Exists() {
				t.Fatalf("released answer %d %q", result.Code, result.Body)
			}
		})
	}
}

// An account whose limit ends a refresh inside the stream states its wait in
// that event. Before the first byte the client gets it as Retry-After: the wait
// of the pinned account, although another account recovers sooner or can answer.
func TestKeeperPinResponsesStreamLimitStatesItsOwnWait(t *testing.T) {
	limited := "event: response.failed\r\ndata: {\"type\":\"response.failed\",\"sequence_number\":0,\"response\":" +
		responsesKeeperObject("failed", `,"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"fixture limit","resets_in_seconds":3600}`) + "}\r\n\r\n"
	for _, otherCools := range []bool{false, true} {
		t.Run(fmt.Sprint("other account cools=", otherCools), func(t *testing.T) {
			f := newResponsesKeeperFixture(t, nil, nil)
			headers, body := responsesKeeperHeaders(), responsesKeeperBody(`,"stream":true`)
			_, quote := f.baseline(headers, body)
			token := f.peer.calls()[len(f.peer.calls())-1].token
			if otherCools {
				for _, name := range []string{"ra", "rb"} {
					if token != "token-"+name {
						f.cool("keeper-" + name)
					}
				}
			}
			f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
				return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: limited})
			})
			before := len(f.peer.calls())
			out := f.guarded(headers, quote, body)
			if calls := f.peer.calls()[before:]; len(calls) != 1 || !calls[0].guarded || calls[0].token != token {
				t.Fatalf("guarded arrivals %v", calls)
			}
			// The wait counts down from 3600 while the test runs; the other account's is 120.
			wait, err := strconv.Atoi(out.Header().Get("Retry-After"))
			if out.Code != http.StatusTooManyRequests || err != nil || wait > 3600 || wait < 3590 {
				t.Fatalf("limited refresh: status=%d Retry-After=%q body=%s, want 429 and the pinned account's 3600", out.Code, out.Header().Get("Retry-After"), out.Body)
			}
		})
	}
}
