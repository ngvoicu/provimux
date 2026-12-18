package provimux

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The Responses keeper pin on a Codex login: its sends go to the ChatGPT Codex
// backend, and Pi's ordinary turns reach the gateway over HTTP or a websocket.

const codexLoginBackend = "https://chatgpt.com/backend-api/codex/responses"

// codexLoginAccount makes a a ChatGPT login of workspace-<name>, signed by
// token-<name>, sent to the Codex backend over HTTP.
func codexLoginAccount(a *coreauth.Auth) {
	name := strings.TrimPrefix(a.ID, "keeper-")
	a.Attributes = map[string]string{"priority": "-13", "auth_kind": "oauth"}
	a.Metadata = map[string]any{"type": "codex", "access_token": "token-" + name, "account_id": "workspace-" + name,
		"expired": time.Now().Add(24 * time.Hour).Format(time.RFC3339)}
}

// newCodexLoginFixture registers logins (la by default) on the default
// config, where a login's request bodies go out uncompressed.
func newCodexLoginFixture(t *testing.T, setup func(*config.Config), edit func(*coreauth.Auth), only ...string) *responsesKeeperFixture {
	if len(only) == 0 {
		only = []string{"la"}
	}
	return newResponsesKeeperFixture(t, setup, func(a *coreauth.Auth) {
		codexLoginAccount(a)
		if edit != nil {
			edit(a)
		}
	}, only...)
}

// codexLoginBody is a Pi turn on a login: its session is the prompt cache key.
// A login's wire carries no prompt_cache_options, so its quotes name no cache.
func codexLoginBody(extra string) string {
	return `{"model":"` + responsesKeeperModel + `","input":[{"role":"user","content":[{"type":"input_text","text":"keep fixture"}]}],` +
		`"prompt_cache_key":"` + responsesKeeperSession + `","max_output_tokens":64` + extra + "}"
}

func codexLoginQuote(receipt ojson.Result) string {
	return fmt.Sprintf(`%s; entry="%s"`, receipt.Get("account").String(), receipt.Get("entry").String())
}

// ordinary answers one HTTP turn on path and returns its quote.
func (f *responsesKeeperFixture) ordinary(path, body string) string {
	f.t.Helper()
	out := f.post(path, body, responsesKeeperHeaders())
	receipt := responsesReceipt(out)
	if out.Code != 200 || !strings.HasPrefix(receipt.Get("entry").String(), "openai-codex/") {
		f.t.Fatalf("ordinary %s answer %d, receipt=%s body=%s", path, out.Code, receipt.Raw, out.Body)
	}
	return codexLoginQuote(receipt)
}

// acceptLogin checks one guarded answer sent once to the login's backend, as
// its ordinary sends go: its token, its workspace exactly once, identity bytes.
func (f *responsesKeeperFixture) acceptLogin(out *httptest.ResponseRecorder, before int, name, quote string) {
	f.t.Helper()
	calls := f.peer.calls()[before:]
	if len(calls) != 1 || !calls[0].guarded || calls[0].token != "token-"+name || calls[0].path != "/backend-api/codex/responses" {
		f.t.Fatalf("guarded arrivals %v", calls)
	}
	receipt := responsesReceipt(out)
	if out.Code != 200 || codexLoginQuote(receipt) != quote {
		f.t.Fatalf("guarded answer %d receipt=%s body=%s", out.Code, receipt.Raw, out.Body)
	}
	requireUnstatedBilling(f.t, out)
	sent := f.wire.last()
	if sent.URL.String() != codexLoginBackend || sent.Method != http.MethodPost ||
		len(sent.Header.Values("Authorization")) != 1 || sent.Header.Get("Authorization") != "Bearer token-"+name ||
		len(sent.Header.Values("Chatgpt-Account-Id")) != 1 || sent.Header.Get("Chatgpt-Account-Id") != "workspace-"+name ||
		sent.Header.Get("Content-Encoding") != "" || sent.Header.Get("OpenAI-Organization") != "" || sent.Header.Get("OpenAI-Project") != "" {
		f.t.Fatalf("guarded wire %s %s %v", sent.Method, sent.URL, sent.Header)
	}
}

// websocketTurn answers one Pi turn over a new websocket on the Codex route and
// returns the protocol-3 receipt frame's data.
func (f *responsesKeeperFixture) websocketTurn(headers http.Header, body string) ojson.Result {
	f.t.Helper()
	return f.websocketSession(headers, body)[0]
}

// websocketSession sends turns one after another on one websocket, as Pi does,
// and returns each turn's receipt. Every turn must complete.
func (f *responsesKeeperFixture) websocketSession(headers http.Header, bodies ...string) []ojson.Result {
	f.t.Helper()
	receipts, terminals := f.websocketFrames(headers, bodies...)
	for i, terminal := range terminals {
		if !strings.Contains(terminal, `"type":"response.completed"`) {
			f.t.Fatalf("websocket turn %d ended with %s", i+1, terminal)
		}
	}
	return receipts
}

// websocketFrames sends the turns on one websocket and reads each to its last
// frame, which it returns as that turn's terminal. The socket is closed and
// the gateway's handler has returned when it does, so every turn has ended.
func (f *responsesKeeperFixture) websocketFrames(headers http.Header, bodies ...string) (receipts []ojson.Result, terminals []string) {
	f.t.Helper()
	socket := f.openWebsocket(headers)
	defer socket.close()
	for _, body := range bodies {
		receipt, terminal := socket.turn(body)
		receipts, terminals = append(receipts, receipt), append(terminals, terminal)
	}
	return receipts, terminals
}

// keeperSocket is one client websocket on the Codex route, open until close.
type keeperSocket struct {
	f      *responsesKeeperFixture
	server *httptest.Server
	conn   *websocket.Conn
	ended  chan struct{}
	closed bool
}

func (f *responsesKeeperFixture) openWebsocket(headers http.Header) *keeperSocket {
	f.t.Helper()
	socket := &keeperSocket{f: f, ended: make(chan struct{})}
	socket.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(socket.ended)
		f.handler.ServeHTTP(w, r)
	}))
	header := http.Header{"Authorization": {"Bearer " + keeperClient}}
	for name, values := range headers {
		header[name] = values
	}
	conn, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(socket.server.URL, "http")+"/backend-api/codex/responses", header)
	if errDial != nil {
		socket.server.Close()
		f.t.Fatal(errDial)
	}
	socket.conn = conn
	return socket
}

// turn sends one response.create and reads it to its last frame, returning
// the protocol-3 receipt's data and that frame.
func (s *keeperSocket) turn(body string) (receipt ojson.Result, terminal string) {
	s.f.t.Helper()
	if errWrite := s.conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create",`+strings.TrimPrefix(body, "{"))); errWrite != nil {
		s.f.t.Fatal(errWrite)
	}
	_ = s.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		_, frame, errRead := s.conn.ReadMessage()
		if errRead != nil {
			s.f.t.Fatalf("websocket turn: %v (receipt %s)", errRead, receipt.Raw)
		}
		switch ojson.GetBytes(frame, "type").String() {
		case handlers.ProvimuxAnsweredAttemptEvent:
			receipt = ojson.GetBytes(frame, "data")
		case "response.completed", "response.incomplete", "error", "response.failed":
			return receipt, string(frame)
		}
	}
}

// close closes the client's socket and waits for the gateway's handler to
// return: a server's Close does not wait for a hijacked connection's handler.
func (s *keeperSocket) close() {
	s.f.t.Helper()
	if s.closed {
		return
	}
	s.closed = true
	_ = s.conn.Close()
	defer s.server.Close()
	select {
	case <-s.ended:
	case <-time.After(10 * time.Second):
		s.f.t.Fatal("the gateway's websocket handler did not return")
	}
}

// A login's ordinary answer on either HTTP route pins its guarded sends to the
// login: the receipt names its openai-codex entry, and the one guarded send
// goes to the Codex backend in identity bytes.
func TestKeeperPinCodexLoginHTTPTurns(t *testing.T) {
	for _, path := range []string{"/backend-api/codex/responses", "/v1/responses"} {
		for _, stream := range []string{"", `,"stream":true`} {
			t.Run(fmt.Sprintf("%s/stream=%v", path, stream != ""), func(t *testing.T) {
				f := newCodexLoginFixture(t, nil, nil)
				body := codexLoginBody(stream)
				quote := f.ordinary(path, body)
				if ordinary := f.wire.last(); ordinary.Header.Get("Content-Encoding") != "" || ordinary.Header.Get("Chatgpt-Account-Id") != "workspace-la" {
					t.Fatalf("the observed ordinary send %v", ordinary.Header)
				}
				before := len(f.peer.calls())
				f.acceptLogin(f.guarded(responsesKeeperHeaders(), quote, body), before, "la", quote)
			})
		}
	}
}

// Upstream's opt-in zstd of a login's request bodies
// (codex.upstream-request-compression) meets the keeper as Claude's gzip does.
// Off, upstream's default, an ordinary turn goes out as identity bytes and the
// login pins. On, it goes out compressed and records no wire, so a guarded pin
// that follows it is refused before any send. A guarded send is never
// compressed.
func TestKeeperPinCodexLoginOptInZstd(t *testing.T) {
	for _, compress := range []bool{false, true} {
		for _, ingress := range []string{"http", "websocket"} {
			t.Run(fmt.Sprintf("compression=%v/%s", compress, ingress), func(t *testing.T) {
				f := newCodexLoginFixture(t, func(cfg *config.Config) {
					cfg.Codex.UpstreamRequestCompression = compress
					cfg.Codex.UpstreamRequestCompressionMinBytes = 1
				}, nil)
				headers, body := responsesKeeperHeaders(), codexLoginBody("")
				var quote string
				if ingress == "http" {
					quote = f.ordinary("/v1/responses", body)
				} else {
					quote = codexLoginQuote(f.websocketTurn(headers, body))
				}
				want := ""
				if compress {
					want = "zstd"
				}
				if got := f.wire.last().Header.Get("Content-Encoding"); got != want {
					t.Fatalf("the ordinary send's Content-Encoding = %q, want %q", got, want)
				}
				if compress {
					f.refuse(headers, quote, body)
					return
				}
				before := len(f.peer.calls())
				f.acceptLogin(f.guarded(headers, quote, body), before, "la", quote)
			})
		}
	}
}

// Pi's ordinary turns reach the gateway over a websocket by default. With the
// login sending upstream over HTTP, such a turn records its answer like an HTTP
// turn does, and a guarded HTTP send pins to it.
func TestKeeperPinCodexLoginWebsocketTurn(t *testing.T) {
	f := newCodexLoginFixture(t, nil, nil)
	headers, body := responsesKeeperHeaders(), codexLoginBody("")
	receipt := f.websocketTurn(headers, body)
	quote := codexLoginQuote(receipt)
	if !strings.HasPrefix(receipt.Get("entry").String(), "openai-codex/") || f.wire.last().Header.Get("Content-Encoding") != "" {
		t.Fatalf("websocket turn receipt %s, sent %v", receipt.Raw, f.wire.last().Header)
	}
	before := len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, codexLoginBody(`,"stream":true`)), before, "la", quote)
	before = len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, body), before, "la", quote)

	// A websocket turn of another conversation leaves this row alone.
	other := http.Header{"X-Client-Request-Id": {"another-session"}, handlers.ProvimuxProtocolHeader: {"3"}}
	f.websocketTurn(other, strings.Replace(body, responsesKeeperSession, "another-session", 1))
	before = len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, body), before, "la", quote)

	// A turn that fails changes nothing: the row of the last answer stays.
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		return keeperPeerReply(req, 400, "application/json", strings.NewReader(`{"error":{"type":"invalid_request_error","message":"fixture refusal"}}`))
	})
	if _, terminals := f.websocketFrames(headers, body); !strings.Contains(terminals[0], "fixture refusal") {
		t.Fatalf("the failing turn ended with %s", terminals[0])
	}
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		return responsesKeeperReply(req, call)
	})
	before = len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, body), before, "la", quote)

	// A later websocket turn of this conversation supersedes the row: its
	// answer used another prompt cache key, so the earlier request is refused.
	f.websocketTurn(headers, strings.Replace(body, `"prompt_cache_key":"`+responsesKeeperSession, `"prompt_cache_key":"rotated-key`, 1))
	f.refuse(headers, quote, body)
}

// Pi keeps one websocket per conversation and sends each later turn as an
// increment on the previous response. With the login sending over HTTP, the
// gateway sends every turn as a full request, so each records its row: a pin
// works after any turn of the conversation, not only its first. The later
// turns use another prompt cache key, so only their row admits that key.
func TestKeeperPinCodexLoginWebsocketLaterTurns(t *testing.T) {
	f := newCodexLoginFixture(t, nil, nil)
	headers, first := responsesKeeperHeaders(), codexLoginBody("")
	later := func(text string) string {
		return `{"model":"` + responsesKeeperModel + `","previous_response_id":"resp_keeper_fixture",` +
			`"input":[{"role":"user","content":[{"type":"input_text","text":"` + text + `"}]}],` +
			`"prompt_cache_key":"later-key","max_output_tokens":64}`
	}
	before := len(f.peer.calls())
	receipts := f.websocketSession(headers, first, later("second"), later("third"))
	if sent := f.peer.calls()[before:]; len(sent) != 3 {
		t.Fatalf("upstream sends %v, want one per turn", sent)
	}
	last := f.wire.last()
	if last.Header.Get("Content-Encoding") != "" {
		t.Fatalf("the last turn's send %v", last.Header)
	}
	quote := codexLoginQuote(receipts[2])
	f.refuse(headers, quote, first)
	keyed := strings.Replace(first, `"prompt_cache_key":"`+responsesKeeperSession, `"prompt_cache_key":"later-key`, 1)
	before = len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, keyed), before, "la", quote)
}

// With response steering on, a websocket account's socket is duplex: it stays
// open after each answer and returns only when the client leaves. Its answer
// supersedes the conversation's rows as it is delivered, not when the socket
// closes: the login's earlier answer is refused at once and after the client
// leaves, and the turn holds no admission while its socket stays open, so a
// later login answer pins before the client leaves, and after.
func TestKeeperPinCodexLoginDuplexWebsocketClearsRowOnDelivery(t *testing.T) {
	upstream, upstreamTurns := codexWebsocketUpstream(t)
	f := newCodexLoginFixture(t, func(cfg *config.Config) {
		cfg.Codex.ResponseSteering = true
	}, func(a *coreauth.Auth) {
		if a.ID == "keeper-wb" {
			a.Attributes = map[string]string{"priority": "-20", "auth_kind": "apikey", "api_key": "token-wb", "base_url": upstream.URL, "websockets": "true"}
			a.Metadata = nil
		}
	}, "la", "wb")
	headers := responsesKeeperHeaders()
	body := codexLoginBody("")
	duplexTurn := func(socket *keeperSocket, want int) {
		t.Helper()
		if _, terminal := socket.turn(body); upstreamTurns() != want || ojson.Parse(terminal).Get("type").String() != "response.completed" {
			t.Fatalf("duplex turn: upstream turns %d (want %d), terminal %s", upstreamTurns(), want, terminal)
		}
	}
	quote := f.ordinary("/v1/responses", body)

	f.cool("keeper-la")
	socket := f.openWebsocket(headers)
	defer socket.close()
	duplexTurn(socket, 1)
	f.heal("keeper-la")
	f.refuse(headers, quote, body)
	socket.close()
	f.refuse(headers, quote, body)

	// The conversation is bound to the websocket account now: a second socket
	// answers there, and the login answers once that account cools down.
	second := f.openWebsocket(headers)
	defer second.close()
	duplexTurn(second, 2)
	f.cool("keeper-wb")
	quote = f.ordinary("/v1/responses", body)
	before := len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, body), before, "la", quote)
	second.close()
	before = len(f.peer.calls())
	f.acceptLogin(f.guarded(headers, quote, body), before, "la", quote)
}

// A client that has not negotiated protocol 3 gets each answer as it comes,
// and may leave before the turn's stream ends: after a capped answer, or after
// a completed one the stream cannot finish early. The answer reached it, so the
// turn ends as delivered: the conversation's earlier row is cleared, as for any
// answer the keeper cannot record. The vendor's reply here stays open until the
// gateway's handler has returned, so the client always leaves first.
func TestKeeperPinCodexLoginWebsocketClientLeavesAfterAnswer(t *testing.T) {
	for name, terminal := range map[string]string{
		"capped answer": "event: response.incomplete\r\ndata: {\"type\":\"response.incomplete\",\"sequence_number\":2,\"response\":" +
			responsesKeeperObject("incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`) + "}\r\n\r\n",
		"completed answer": responsesKeeperCompleted(),
	} {
		t.Run(name, func(t *testing.T) {
			f := newCodexLoginFixture(t, nil, nil)
			body := codexLoginBody("")
			quote := f.ordinary("/v1/responses", body)

			gate := make(chan struct{})
			var release sync.Once
			open := func() { release.Do(func() { close(gate) }) }
			t.Cleanup(open)
			var held atomic.Bool
			f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
				f.wire.record(req)
				if call.guarded || !held.CompareAndSwap(false, true) {
					return responsesKeeperReply(req, call)
				}
				reply := keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesKeeperSSE(terminal)})
				reply.Body = gatedBody{Reader: reply.Body, gate: gate}
				return reply
			})

			socket := f.openWebsocket(http.Header{"X-Client-Request-Id": {responsesKeeperSession}})
			defer socket.close()
			if _, got := socket.turn(body); !held.Load() || ojson.Parse(got).Get("type").String() != ojson.Parse(strings.SplitN(terminal, "data: ", 2)[1]).Get("type").String() {
				t.Fatalf("the turn's answer: held %v, terminal %s", held.Load(), got)
			}
			socket.close()
			open()
			f.refuse(responsesKeeperHeaders(), quote, body)
		})
	}
}

// gatedBody is a vendor reply whose Close waits for its gate: the Codex
// executor ends a turn's stream only after closing the reply.
type gatedBody struct {
	io.Reader
	gate <-chan struct{}
}

func (b gatedBody) Close() error {
	<-b.gate
	return nil
}

// codexWebsocketUpstream is a vendor that answers every response.create on its
// websocket, and counts them.
func codexWebsocketUpstream(t *testing.T) (*httptest.Server, func() int) {
	var mu sync.Mutex
	turns := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			_, frame, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			if ojson.GetBytes(frame, "type").String() != "response.create" {
				continue
			}
			mu.Lock()
			turns++
			mu.Unlock()
			created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_keeper_ws","object":"response","model":"` + responsesKeeperModel + `","status":"in_progress","output":[]}}`
			completed := `{"type":"response.completed","sequence_number":1,"response":` + strings.Replace(responsesKeeperObject("completed", ""), "resp_keeper_fixture", "resp_keeper_ws", 1) + `}`
			if conn.WriteMessage(websocket.TextMessage, []byte(created)) != nil || conn.WriteMessage(websocket.TextMessage, []byte(completed)) != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server, func() int {
		mu.Lock()
		defer mu.Unlock()
		return turns
	}
}

// An answer from an upstream websocket supersedes the conversation's row even
// though no pin can prove its wire: after it, a pin on the login that answered
// before refuses with zero sends, even once that login is healthy again.
func TestKeeperPinCodexLoginWebsocketUpstreamClearsRow(t *testing.T) {
	upstream, upstreamTurns := codexWebsocketUpstream(t)
	f := newCodexLoginFixture(t, nil, func(a *coreauth.Auth) {
		if a.ID == "keeper-wb" {
			a.Attributes = map[string]string{"priority": "-20", "auth_kind": "apikey", "api_key": "token-wb", "base_url": upstream.URL, "websockets": "true"}
			a.Metadata = nil
		}
	}, "la", "wb")
	body := codexLoginBody("")
	quote := codexLoginQuote(f.websocketTurn(responsesKeeperHeaders(), body))
	before := len(f.peer.calls())
	f.acceptLogin(f.guarded(responsesKeeperHeaders(), quote, body), before, "la", quote)

	f.cool("keeper-la")
	f.websocketTurn(responsesKeeperHeaders(), body)
	if upstreamTurns() != 1 {
		t.Fatalf("the websocket upstream answered %d turns, want 1", upstreamTurns())
	}
	f.heal("keeper-la")
	f.refuse(responsesKeeperHeaders(), quote, body)

	// A later answer on the login is kept again. The conversation is bound to
	// the websocket account now, so that one cools down first.
	f.cool("keeper-wb")
	quote = codexLoginQuote(f.websocketTurn(responsesKeeperHeaders(), body))
	before = len(f.peer.calls())
	f.acceptLogin(f.guarded(responsesKeeperHeaders(), quote, body), before, "la", quote)
}

// An ordinary websocket turn whose upstream stream holds a receipt field still
// reaches Pi but records no row: a pin on it refuses with zero sends.
func TestKeeperPinCodexLoginWebsocketTurnSpoofedReceipt(t *testing.T) {
	f := newCodexLoginFixture(t, nil, nil)
	body := codexLoginBody("")
	quote := codexLoginQuote(f.websocketTurn(responsesKeeperHeaders(), body))
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: responsesSpoofedSSE("completed", responsesSpoofFields[0].field)})
	})
	f.websocketTurn(responsesKeeperHeaders(), body)
	f.refuse(responsesKeeperHeaders(), quote, body)
}

// The pin refuses with zero sends whenever the login it names can no longer
// send what the ordinary answer proved, or the request cannot be judged.
func TestKeeperPinCodexLoginRefusals(t *testing.T) {
	for name, change := range map[string]func(*responsesKeeperFixture, *coreauth.Auth){
		"disabled": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Disabled, a.Status = true, coreauth.StatusDisabled
			f.update(a)
		},
		"rotated token": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Metadata["access_token"] = "token-la-2"
			f.update(a)
		},
		"another workspace": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Metadata["account_id"] = "workspace-other"
			f.update(a)
		},
		"no workspace": func(f *responsesKeeperFixture, a *coreauth.Auth) { delete(a.Metadata, "account_id"); f.update(a) },
		"replaced by an OpenAI API key": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Attributes = map[string]string{"priority": "-13", "auth_kind": "apikey", "api_key": "token-la", "base_url": "https://api.openai.com/v1"}
			a.Metadata = nil
			f.update(a)
		},
		"SIWC":       func(f *responsesKeeperFixture, a *coreauth.Auth) { a.Attributes["use_siwc"] = "true"; f.update(a) },
		"websockets": func(f *responsesKeeperFixture, a *coreauth.Auth) { a.Attributes["websockets"] = "true"; f.update(a) },
		"http to websockets": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Attributes[coreauth.AttributeHTTPToWebsockets] = "true"
			f.update(a)
		},
		"a relay": func(f *responsesKeeperFixture, a *coreauth.Auth) {
			a.Attributes["base_url"] = "https://relay.example/backend-api/codex"
			f.update(a)
		},
		"cooling down": func(f *responsesKeeperFixture, a *coreauth.Auth) { f.cool(a.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCodexLoginFixture(t, nil, nil)
			body := codexLoginBody(`,"stream":true`)
			quote := f.ordinary("/backend-api/codex/responses", body)
			a, _ := f.manager.GetByID("keeper-la")
			change(f, a)
			f.refuse(responsesKeeperHeaders(), quote, body)
		})
	}

	f := newCodexLoginFixture(t, nil, nil)
	body := codexLoginBody("")
	quote := f.ordinary("/backend-api/codex/responses", body)
	unnegotiated := responsesKeeperHeaders()
	unnegotiated.Del(handlers.ProvimuxProtocolHeader)
	f.refuse(unnegotiated, quote, body)
	// The login's wire carries no prompt_cache_options, whatever Pi sent, so a
	// quote naming a cache asserts terms the wire never had.
	f.refuse(responsesKeeperHeaders(), quote+`; cache="24h"`, body)
	f.refuse(responsesKeeperHeaders(), quote, codexLoginBody(`,"previous_response_id":"resp_earlier"`))
	f.refuse(responsesKeeperHeaders(), strings.Replace(quote, "openai-codex/", "openai/", 1), body)
	ttl := strings.Replace(body, `"max_output_tokens":64`, `"max_output_tokens":64,"prompt_cache_options":{"ttl":"24h"}`, 1)
	before := len(f.peer.calls())
	f.acceptLogin(f.guarded(responsesKeeperHeaders(), quote, ttl), before, "la", quote)
}

// A model only accounts no keeper can pin serve has no keeper path: the pin
// refuses with zero sends. No ordinary answer of theirs can record a row, so
// the refusal has more than one cause here.
func TestKeeperPinCodexLoginUnpinnedProviders(t *testing.T) {
	f := newCodexLoginFixture(t, nil, nil)
	for _, provider := range []string{"devin", "antigravity"} {
		model := "keeper-fixture-" + provider
		registerKeeperFixtureAccount(t, f, provider, model)
		a, _ := f.manager.GetByID("keeper-" + provider)
		for _, protocol := range keeperpin.Protocols() {
			if f.manager.AuthSupportsKeeperPin(a, protocol) {
				t.Fatalf("%s is pinnable on %s", provider, protocol)
			}
		}
		before := len(f.peer.calls())
		out := f.guarded(responsesKeeperHeaders(), `a.aaaaaaaaaaaaaaaaaaaa; entry="google/`+model+`"`,
			strings.Replace(codexLoginBody(""), responsesKeeperModel, model, 1))
		if out.Code != 412 || out.Body.String() != keeperpin.RefusalBody || len(f.peer.calls()) != before {
			t.Fatalf("%s: status=%d body=%s arrivals=%v", provider, out.Code, out.Body, f.peer.calls()[before:])
		}
	}
}

func registerKeeperFixtureAccount(t *testing.T, f *responsesKeeperFixture, provider, model string) {
	t.Helper()
	auth := &coreauth.Auth{ID: "keeper-" + provider, Provider: provider, Status: coreauth.StatusActive,
		Attributes: map[string]string{"priority": "-14", "auth_kind": "oauth"},
		Metadata:   map[string]any{"type": provider, "access_token": "token-" + provider}}
	if provider == "gemini" {
		auth.Attributes = map[string]string{"priority": "-16", "auth_kind": "apikey", "api_key": "token-gemini"}
		auth.Metadata = nil
	}
	if _, err := f.manager.Register(coreauth.WithSkipPersist(t.Context()), auth); err != nil {
		t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, provider, []*registry.ModelInfo{{ID: model, OwnedBy: provider}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
}

// The protocol-3 model list states per account what a keeper can pin: a login
// or an OpenAI key sending over HTTP and a Gemini key to Google's API,
// Responses; a websocket login and Devin, nothing.
func TestKeeperPinCodexLoginModelListPerAccount(t *testing.T) {
	f := newCodexLoginFixture(t, nil, func(a *coreauth.Auth) {
		switch a.ID {
		case "keeper-lw":
			a.Attributes["websockets"] = "true"
		case "keeper-rk":
			a.Attributes = map[string]string{"priority": "-13", "auth_kind": "apikey", "api_key": "token-rk", "base_url": "https://api.openai.com/v1"}
			a.Metadata = nil
		}
	}, "la", "lw", "rk")
	registerKeeperFixtureAccount(t, f, "gemini", "keeper-fixture-gemini")
	registerKeeperFixtureAccount(t, f, "devin", "keeper-fixture-devin")
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", http.Header{handlers.ProvimuxProtocolHeader: {"3"}}))
	if list := ojson.GetBytes(out.Body.Bytes(), "keeper_pin"); out.Code != 200 || list.Raw != `["messages","responses"]` {
		t.Fatalf("protocol-3 list %d keeper_pin=%s", out.Code, list.Raw)
	}
	// Two Codex accounts send over HTTP and the Gemini key to Google's API; the
	// websocket login and Devin cannot be pinned.
	want := map[string]int{`codex["responses"]`: 2, "codex[]": 1, `gemini["responses"]`: 1, "devin[]": 1}
	rows := keeperPinRows(t, out.Body.Bytes())
	if len(rows) != len(want) {
		t.Fatalf("account pins %v, want %v", rows, want)
	}
	for row, count := range want {
		if rows[row] != count {
			t.Fatalf("account pins %v, want %v", rows, want)
		}
	}
	lw, _ := f.manager.GetByID("keeper-lw")
	if f.manager.AuthSupportsKeeperPin(lw, keeperpin.Responses) {
		t.Fatal("the websocket login is pinnable")
	}
}

// keeperPinRows counts the protocol-3 model list's account rows by provider and
// keeper_pin, as "provider[...]".
func keeperPinRows(t *testing.T, list []byte) map[string]int {
	t.Helper()
	rows := map[string]int{}
	for _, model := range ojson.GetBytes(list, "data").Array() {
		for _, account := range model.Get("accounts").Array() {
			pin := account.Get("keeper_pin")
			if !pin.IsArray() {
				t.Fatalf("an account row without a keeper_pin list: %s", account.Raw)
			}
			rows[account.Get("provider").String()+pin.Raw]++
		}
	}
	return rows
}

// Every Claude account a Messages keeper can pin says so on its row: the two
// logins and the API key.
func TestKeeperPinModelListClaudeAccounts(t *testing.T) {
	f := newKeeperFixture(t, nil)
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", http.Header{handlers.ProvimuxProtocolHeader: {"3"}}))
	if rows := keeperPinRows(t, out.Body.Bytes()); out.Code != 200 || len(rows) != 1 || rows[`claude["messages"]`] != 3 {
		t.Fatalf("protocol-3 list %d account pins %v", out.Code, rows)
	}
}
