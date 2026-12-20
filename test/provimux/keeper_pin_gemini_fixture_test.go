package provimux

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	native "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The Responses keeper pin on a Gemini API key: Pi's Responses turns on a
// google/* entry go through the Gemini executor to Google's Gemini API, beside
// an OpenAI API key on the same gateway.

const (
	geminiPinModel = "gemini-3.8-flash"
	geminiPinEntry = "google/" + geminiPinModel
	geminiPinAPI   = "https://generativelanguage.googleapis.com/v1beta/models/" + geminiPinModel
)

func geminiPinAnswer(finish string) string {
	return `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"index":0,"finishReason":"` + finish + `"}],` +
		`"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1,"totalTokenCount":9},"modelVersion":"` + geminiPinModel + `","responseId":"gemini-fixture"}`
}

func geminiPinSSE(finish string) string {
	return "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"o\"}]},\"index\":0}],\"modelVersion\":\"" + geminiPinModel + "\"}\r\n\r\n" +
		"data: " + geminiPinAnswer(finish) + "\r\n\r\n"
}

// geminiPinReply answers a Gemini API send as Google does, ending with finish:
// one object for generateContent, events for streamGenerateContent. An
// Antigravity send gets the same answer in its response envelope.
func geminiPinReply(req *http.Request, finish string) *http.Response {
	wrap := func(answer string) string { return answer }
	if req.URL.Host != "generativelanguage.googleapis.com" {
		wrap = func(answer string) string { return `{"response":` + answer + `}` }
	}
	if strings.Contains(req.URL.Path, ":streamGenerateContent") {
		events := "data: " + wrap(`{"candidates":[{"content":{"role":"model","parts":[{"text":"o"}]},"index":0}],"modelVersion":"`+geminiPinModel+`"}`) + "\r\n\r\n" +
			"data: " + wrap(geminiPinAnswer(finish)) + "\r\n\r\n"
		return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: events})
	}
	return keeperPeerReply(req, 200, "application/json", strings.NewReader(wrap(geminiPinAnswer(finish))))
}

type geminiPinFixture struct {
	*responsesKeeperFixture
}

// newGeminiPinFixture registers the Gemini executor and the Gemini API keys
// named (ga by default) beside the Responses fixture's OpenAI key ra. Each key
// is token-<name> to Google's API, serving gemini-3.8-flash at priority -16;
// edit adjusts it before registration.
func newGeminiPinFixture(t *testing.T, edit func(*coreauth.Auth), names ...string) *geminiPinFixture {
	t.Helper()
	f := &geminiPinFixture{newResponsesKeeperFixture(t, nil, nil, "ra")}
	f.manager.RegisterExecutor(native.NewGeminiExecutor(f.cfg))
	if len(names) == 0 {
		names = []string{"ga"}
	}
	for _, name := range names {
		auth := &coreauth.Auth{ID: "keeper-" + name, Provider: "gemini", Status: coreauth.StatusActive,
			Attributes: map[string]string{"priority": "-16", "auth_kind": "apikey", "api_key": "token-" + name}}
		if edit != nil {
			edit(auth)
		}
		f.register(auth)
	}
	f.answerWith("STOP")
	return f
}

func (f *geminiPinFixture) register(auth *coreauth.Auth) {
	f.t.Helper()
	if _, err := f.manager.Register(coreauth.WithSkipPersist(f.t.Context()), auth); err != nil {
		f.t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: geminiPinModel, OwnedBy: "google"}})
	f.t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
}

// answerWith has the peer answer Google's and Antigravity's sends ending with
// finish, and OpenAI's as the Responses fixture does.
func (f *geminiPinFixture) answerWith(finish string) {
	f.peer.respond(func(req *http.Request, call keeperArrival) *http.Response {
		f.wire.record(req)
		if req.URL.Host == "api.openai.com" {
			return responsesKeeperReply(req, call)
		}
		return geminiPinReply(req, finish)
	})
}

// geminiPinBody is a Pi Responses turn on gemini-3.8-flash. Gemini caches by
// prefix alone, so its quotes name no cache.
func geminiPinBody(extra string) string {
	return `{"model":"` + geminiPinModel + `","input":[{"role":"user","content":[{"type":"input_text","text":"keep fixture"}]}],` +
		`"prompt_cache_key":"` + responsesKeeperSession + `","max_output_tokens":64` + extra + "}"
}

// ordinaryGemini answers one ordinary turn of session, which the Gemini key
// token must answer, and returns its quote.
func (f *geminiPinFixture) ordinaryGemini(session, body, token string) string {
	f.t.Helper()
	out := f.post("/v1/responses", body, conversationHeaders(session))
	receipt := responsesReceipt(out)
	calls := f.peer.calls()
	if out.Code != 200 || receipt.Get("entry").String() != geminiPinEntry || calls[len(calls)-1].token != token {
		f.t.Fatalf("ordinary Gemini answer %d, receipt=%s arrivals=%v body=%s", out.Code, receipt.Raw, calls, out.Body)
	}
	requireUnstatedBilling(f.t, out)
	return fmt.Sprintf(`%s; entry="%s"`, receipt.Get("account").String(), geminiPinEntry)
}

// acceptGemini checks one guarded answer of session: exactly one guarded send
// to Google's API on key token, as the ordinary sends go, behind a receipt
// naming the quoted account and entry.
func (f *geminiPinFixture) acceptGemini(session, quote, body, token string) *httptest.ResponseRecorder {
	f.t.Helper()
	before := len(f.peer.calls())
	out := f.guarded(conversationHeaders(session), quote, body)
	calls := f.peer.calls()[before:]
	stream := ojson.Get(body, "stream").Bool()
	method, query := ":generateContent", ""
	if stream {
		method, query = ":streamGenerateContent", "?alt=sse"
	}
	if len(calls) != 1 || !calls[0].guarded || calls[0].token != token || calls[0].path != "/v1beta/models/"+geminiPinModel+method {
		f.t.Fatalf("guarded arrivals %v, status=%d body=%s", calls, out.Code, out.Body)
	}
	receipt := responsesReceipt(out)
	if out.Code != 200 || fmt.Sprintf(`%s; entry="%s"`, receipt.Get("account").String(), receipt.Get("entry").String()) != quote {
		f.t.Fatalf("guarded answer %d receipt=%s body=%s", out.Code, receipt.Raw, out.Body)
	}
	requireUnstatedBilling(f.t, out)
	sent := f.wire.last()
	if sent.URL.String() != geminiPinAPI+method+query || sent.Method != http.MethodPost || sent.Proto != "HTTP/1.1" ||
		len(sent.Header.Values("X-Goog-Api-Key")) != 1 || sent.Header.Get("X-Goog-Api-Key") != token ||
		sent.Header.Get("Authorization") != "" || sent.Header.Get("X-Goog-User-Project") != "" || sent.Header.Get("Content-Encoding") != "" ||
		sent.Header.Get(keeperpin.Header) != "" {
		f.t.Fatalf("guarded wire %s %s %s %v", sent.Method, sent.URL, sent.Proto, sent.Header)
	}
	return out
}

func (f *geminiPinFixture) coolAuth(id, provider string) {
	delay := 2 * time.Minute
	f.manager.MarkResult(f.t.Context(), coreauth.Result{
		AuthID: id, Provider: provider, Model: geminiPinModel, RouteModel: geminiPinModel,
		Error: &coreauth.Error{HTTPStatus: 429, Message: "fixture cooldown"}, RetryAfter: &delay,
	})
}

func (f *geminiPinFixture) healAuth(id, provider string) {
	f.manager.MarkResult(f.t.Context(), coreauth.Result{AuthID: id, Provider: provider, Model: geminiPinModel, RouteModel: geminiPinModel, Success: true})
}

// The protocol-3 model list states per account what a keeper can pin: a Gemini
// API key to Google's API, Responses; one to a relay, an Interactions key,
// Antigravity, Devin and a websocket Codex login, nothing.
func TestKeeperPinGeminiModelListPerAccount(t *testing.T) {
	f := newGeminiPinFixture(t, func(a *coreauth.Auth) {
		switch a.ID {
		case "keeper-gr":
			a.Attributes["base_url"] = "https://relay.example"
		case "keeper-gi":
			a.Provider = "gemini-interactions"
		}
	}, "ga", "gr", "gi")
	f.register(&coreauth.Auth{ID: "keeper-ag", Provider: "antigravity", Status: coreauth.StatusActive,
		Attributes: map[string]string{"priority": "-13", "auth_kind": "oauth"},
		Metadata:   map[string]any{"access_token": "token-ag", "project_id": "fixture", "expired": time.Now().Add(24 * time.Hour).Format(time.RFC3339)}})
	f.register(&coreauth.Auth{ID: "keeper-dv", Provider: "devin", Status: coreauth.StatusActive,
		Attributes: map[string]string{"priority": "-14", "auth_kind": "oauth"}, Metadata: map[string]any{"type": "devin", "access_token": "token-dv"}})
	lw := &coreauth.Auth{ID: "keeper-lw", Provider: "codex", Status: coreauth.StatusActive}
	codexLoginAccount(lw)
	lw.Attributes["websockets"] = "true"
	f.register(lw)

	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", http.Header{handlers.ProvimuxProtocolHeader: {"3"}}))
	want := map[string]int{`gemini["responses"]`: 1, "gemini[]": 1, "gemini-interactions[]": 1, "antigravity[]": 1, "devin[]": 1,
		"codex[]": 1, `codex["responses"]`: 1}
	rows := keeperPinRows(t, out.Body.Bytes())
	if out.Code != 200 || len(rows) != len(want) {
		t.Fatalf("account pins %v, want %v", rows, want)
	}
	for row, count := range want {
		if rows[row] != count {
			t.Fatalf("account pins %v, want %v", rows, want)
		}
	}
}

// Without protocol negotiation or a pin, the regular Responses endpoint
// sends once on the ordinary transport and returns no keeper receipt.
func TestGeminiResponsesWithoutKeeperHeaders(t *testing.T) {
	f := newGeminiPinFixture(t, nil)
	for _, stream := range []string{"", `,"stream":true`} {
		before := len(f.peer.calls())
		out := f.post("/v1/responses", geminiPinBody(stream), nil)
		calls := f.peer.calls()[before:]
		if out.Code != 200 || len(calls) != 1 || calls[0].guarded || calls[0].token != "token-ga" || responsesReceipt(out).Exists() {
			t.Fatalf("ordinary Gemini answer %d arrivals=%v body=%s", out.Code, calls, out.Body)
		}
		if stream == "" {
			if ojson.GetBytes(out.Body.Bytes(), "status").String() != "completed" {
				t.Fatalf("ordinary Gemini JSON: %s", out.Body)
			}
		} else if strings.Count(out.Body.String(), "event: response.completed") != 1 {
			t.Fatalf("ordinary Gemini stream: %s", out.Body)
		}
	}
}

// A bad stream cannot establish a pin or complete a guarded refresh, even
// when the translated Responses stream would otherwise end successfully.
func TestKeeperPinGeminiInvalidStream(t *testing.T) {
	stopped := geminiPinSSE("STOP")
	for name, stream := range map[string]string{
		"error before STOP": "event: error\r\ndata: {\"code\":503,\"message\":\"error\"}\r\n\r\n" + stopped,
		"STOP under error":  "event: error\r\ndata: " + geminiPinAnswer("STOP") + "\r\n\r\n",
		"candidate changed": strings.Replace(stopped, `"index":0`, `"index":1`, 1),
	} {
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/guarded=%t", name, guarded), func(t *testing.T) {
				f := newGeminiPinFixture(t, nil)
				body := geminiPinBody(`,"stream":true`)
				quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
				f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
					return keeperPeerReply(req, 200, "text/event-stream", &keeperSplitReader{data: stream})
				})
				headers := conversationHeaders(responsesKeeperSession)
				before := len(f.peer.calls())
				var out *httptest.ResponseRecorder
				if guarded {
					out = f.guarded(headers, quote, body)
				} else {
					out = f.post("/v1/responses", body, headers)
				}
				if calls := f.peer.calls()[before:]; len(calls) != 1 || calls[0].guarded != guarded {
					t.Fatalf("unexpected arrivals %v", calls)
				}
				if guarded {
					if responsesReceipt(out).Exists() || strings.Contains(out.Body.String(), "response.completed") {
						t.Fatalf("invalid stream completed: %s", out.Body)
					}
					return
				}
				if out.Code != 200 {
					t.Fatalf("ordinary stream status %d: %s", out.Code, out.Body)
				}
				f.answerWith("STOP")
				f.refuseOn(responsesKeeperSession, quote, body)
			})
		}
	}
}

func TestKeeperPinGeminiFinalRequest(t *testing.T) {
	for _, stream := range []string{"", `,"stream":true`} {
		body := geminiPinBody(stream)
		prefix := fmt.Sprintf("stream=%t/", stream != "")
		t.Run(prefix+"Responses image output", func(t *testing.T) {
			f := newGeminiPinFixture(t, nil)
			quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
			f.refuseOn(responsesKeeperSession, quote, geminiPinBody(stream+`,"modalities":["text","image"]`))
			f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")
		})
		for _, cfg := range []string{"generationConfig", "generation_config"} {
			for field, value := range map[string]any{
				"candidateCount": 2, "candidate_count": 2,
				"responseModalities": []any{"TEXT", "IMAGE"}, "response_modalities": []any{"IMAGE"},
			} {
				path := cfg + "." + field
				t.Run(prefix+path, func(t *testing.T) {
					f := newGeminiPinFixture(t, nil)
					const header = "X-Fixture-Override"
					f.cfg.Payload.Override = []config.PayloadRule{{
						Models: []config.PayloadModelRule{{Name: geminiPinModel, Headers: map[string]string{header: "change"}}},
						Params: map[string]any{path: value},
					}}
					quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
					headers := conversationHeaders(responsesKeeperSession)
					headers.Set(header, "change")
					f.refuse(headers, quote, body)
					f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")
				})
			}
		}
	}
}

func TestKeeperPinGeminiConfiguredHeaders(t *testing.T) {
	for _, name := range []string{"X-Example", "Authorization", "X-Goog-Api-Key", "X-Goog-User-Project"} {
		t.Run(name, func(t *testing.T) {
			f := newGeminiPinFixture(t, nil)
			body := geminiPinBody("")
			quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
			a, _ := f.manager.GetByID("keeper-ga")
			a.Attributes["header:"+name] = "fixture"
			f.update(a)
			f.refuseOn(responsesKeeperSession, quote, body)
			out := httptest.NewRecorder()
			f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", http.Header{handlers.ProvimuxProtocolHeader: {"3"}}))
			rows := keeperPinRows(t, out.Body.Bytes())
			if out.Code != 200 || rows["gemini[]"] != 1 || rows[`gemini["responses"]`] != 0 {
				t.Fatalf("unexpected account pins %v", rows)
			}
		})
	}
}

// An ordinary Gemini turn, streamed or not, can be pinned: the guarded send
// goes once to Google's API on the key that answered and carries the receipt
// before its one terminal. A refresh capped by maxOutputTokens streams to a
// successful answer too.
func TestKeeperPinGeminiHappyPath(t *testing.T) {
	f := newGeminiPinFixture(t, nil)
	for _, stream := range []string{"", `,"stream":true`} {
		body := geminiPinBody(stream)
		quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
		out := f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")
		if stream != "" {
			text := out.Body.String()
			receiptAt, terminalAt := strings.Index(text, handlers.ProvimuxAnsweredAttemptEvent), strings.Index(text, "event: response.completed")
			if receiptAt < 0 || terminalAt < receiptAt || strings.Count(text, "event: response.completed") != 1 {
				t.Fatalf("receipt must precede the one terminal:\n%s", text)
			}
		}
		// Each pin restarts the record's idle time: the same quote sends again.
		f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")
	}

	body := geminiPinBody(`,"stream":true`)
	quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
	f.answerWith("MAX_TOKENS")
	text := f.acceptGemini(responsesKeeperSession, quote, body, "token-ga").Body.String()
	if receiptAt, terminalAt := strings.Index(text, handlers.ProvimuxAnsweredAttemptEvent), strings.Index(text, "event: response.incomplete"); receiptAt < 0 || terminalAt < receiptAt {
		t.Fatalf("capped stream: the receipt must precede the terminal:\n%s", text)
	}
}

// A refresh capped by maxOutputTokens asked for as JSON. Unlike the Codex
// executor, the Gemini executor reports a capped answer complete, so the
// incomplete Responses object it translates to is the answer, after one send
// and behind its receipt, as a capped stream is.
func TestKeeperPinGeminiCappedJSONRefresh(t *testing.T) {
	f := newGeminiPinFixture(t, nil)
	body := geminiPinBody("")
	quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
	f.answerWith("MAX_TOKENS")
	before := len(f.peer.calls())
	out := f.guarded(conversationHeaders(responsesKeeperSession), quote, body)
	calls := f.peer.calls()[before:]
	receipt := responsesReceipt(out)
	if len(calls) != 1 || !calls[0].guarded || out.Code != 200 || ojson.GetBytes(out.Body.Bytes(), "status").String() != "incomplete" ||
		ojson.GetBytes(out.Body.Bytes(), "incomplete_details.reason").String() != "max_output_tokens" ||
		fmt.Sprintf(`%s; entry="%s"`, receipt.Get("account").String(), receipt.Get("entry").String()) != quote {
		t.Fatalf("capped JSON refresh: arrivals %v status=%d body=%s", calls, out.Code, out.Body)
	}
}

// A Gemini pin holds only on its own account, entry, model and conversation,
// with no cache named and no continuation: anything else refuses with zero
// sends, and the record is still there for the right quote.
func TestKeeperPinGeminiQuoteMismatch(t *testing.T) {
	f := newGeminiPinFixture(t, nil, "ga", "gb")
	body := geminiPinBody("")
	f.coolAuth("keeper-gb", "gemini")
	quoteA := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
	markerA := strings.SplitN(quoteA, ";", 2)[0]
	f.healAuth("keeper-gb", "gemini")
	f.coolAuth("keeper-ga", "gemini")
	quoteB := f.ordinaryGemini("gemini-other-session", body, "token-gb")
	markerB := strings.SplitN(quoteB, ";", 2)[0]
	f.healAuth("keeper-ga", "gemini")
	if markerA == markerB {
		t.Fatalf("one marker for two keys: %s", markerA)
	}

	for name, tc := range map[string]struct{ session, quote, body string }{
		"another key's marker":   {responsesKeeperSession, markerB + strings.TrimPrefix(quoteA, markerA), body},
		"another conversation":   {"gemini-other-session", quoteA, body},
		"another Google entry":   {responsesKeeperSession, strings.Replace(quoteA, geminiPinEntry, "google/gemini-3.6-flash", 1), body},
		"the OpenAI entry":       {responsesKeeperSession, strings.Replace(quoteA, `entry="google/`, `entry="openai/`, 1), body},
		"the Antigravity entry":  {responsesKeeperSession, strings.Replace(quoteA, `entry="google/`, `entry="antigravity/`, 1), body},
		"a cache":                {responsesKeeperSession, quoteA + `; cache="1h"`, body},
		"another model":          {responsesKeeperSession, quoteA, strings.Replace(body, geminiPinModel, "gemini-3.6-flash", 1)},
		"a previous response":    {responsesKeeperSession, quoteA, geminiPinBody(`,"previous_response_id":"resp_earlier"`)},
		"an unregistered marker": {responsesKeeperSession, `a.aaaaaaaaaaaaaaaaaaaa; entry="` + geminiPinEntry + `"`, body},
	} {
		if why := f.refusal(tc.session, tc.quote, tc.body); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
	f.acceptGemini(responsesKeeperSession, quoteA, body, "token-ga")
	f.acceptGemini("gemini-other-session", quoteB, body, "token-gb")
}

// refusal reports how a guarded send of session failed to refuse with zero
// sends, or "" when it did.
func (f *geminiPinFixture) refusal(session, quote, body string) string {
	before := len(f.peer.calls())
	out := f.guarded(conversationHeaders(session), quote, body)
	if calls := f.peer.calls()[before:]; out.Code != 412 || out.Body.String() != keeperpin.RefusalBody || len(calls) != 0 {
		return fmt.Sprintf("refusal status=%d body=%s arrivals=%v", out.Code, out.Body, calls)
	}
	return ""
}

func (f *geminiPinFixture) refuseOn(session, quote, body string) {
	f.t.Helper()
	if why := f.refusal(session, quote, body); why != "" {
		f.t.Fatal(why)
	}
}

// Once another key answers the same conversation, restoring the old key
// cannot revive its quote. Only the new account can be pinned.
func TestKeeperPinGeminiAccountChanged(t *testing.T) {
	f := newGeminiPinFixture(t, nil, "ga", "gb")
	body := geminiPinBody("")
	f.coolAuth("keeper-gb", "gemini")
	quoteA := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
	f.healAuth("keeper-gb", "gemini")
	f.coolAuth("keeper-ga", "gemini")
	f.refuseOn(responsesKeeperSession, quoteA, body)
	quoteB := f.ordinaryGemini(responsesKeeperSession, body, "token-gb")
	f.healAuth("keeper-ga", "gemini")
	f.refuseOn(responsesKeeperSession, quoteA, body)
	f.acceptGemini(responsesKeeperSession, quoteB, body, "token-gb")
}

// Any change to the pinned key or to the gateway's authority after the answer
// refuses the pin with zero sends: rotation, a relay, a disabled or cooling
// key, a key that turned into another provider's credential, a reloaded
// Gemini executor and a configuration commit.
func TestKeeperPinGeminiCredentialAndAuthorityChanges(t *testing.T) {
	for name, change := range map[string]func(*geminiPinFixture, *coreauth.Auth){
		"rotated": func(f *geminiPinFixture, a *coreauth.Auth) { a.Attributes["api_key"] = "token-ga-2"; f.update(a) },
		"to a relay": func(f *geminiPinFixture, a *coreauth.Auth) {
			a.Attributes["base_url"] = "https://relay.example"
			f.update(a)
		},
		"cooling down": func(f *geminiPinFixture, a *coreauth.Auth) { f.coolAuth(a.ID, "gemini") },
		"disabled": func(f *geminiPinFixture, a *coreauth.Auth) {
			a.Disabled, a.Status = true, coreauth.StatusDisabled
			f.update(a)
		},
		"an Interactions key now": func(f *geminiPinFixture, a *coreauth.Auth) { a.Provider = "gemini-interactions"; f.update(a) },
		"an OpenAI key now": func(f *geminiPinFixture, a *coreauth.Auth) {
			a.Provider = "codex"
			a.Attributes = map[string]string{"priority": "-16", "auth_kind": "apikey", "api_key": "token-ga", "base_url": "https://api.openai.com/v1"}
			f.update(a)
		},
		"the Gemini executor reloaded": func(f *geminiPinFixture, _ *coreauth.Auth) {
			f.manager.RegisterExecutor(native.NewGeminiExecutor(f.cfg))
		},
		"a configuration commit": func(f *geminiPinFixture, _ *coreauth.Auth) { f.manager.SetConfig(f.cfg) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newGeminiPinFixture(t, nil)
			body := geminiPinBody(`,"stream":true`)
			quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
			a, _ := f.manager.GetByID("keeper-ga")
			change(f, a)
			f.refuseOn(responsesKeeperSession, quote, body)
		})
	}
}

// An OpenAI key and a Gemini key on one gateway: each pin holds only on its
// own provider. A quote crossed between the two conversations, or naming one
// provider's account with the other's entry, refuses with zero sends; the
// OpenAI key's pin still goes to OpenAI and the Gemini key's to Google.
func TestKeeperPinGeminiBesideAnOpenAIKey(t *testing.T) {
	f := newGeminiPinFixture(t, nil)
	geminiBody := geminiPinBody("")
	geminiQuote := f.ordinaryGemini(geminiConversation, geminiBody, "token-ga")
	openAIBody := twelveHourBody(openAIConversation)
	out := f.post("/v1/responses", openAIBody, conversationHeaders(openAIConversation))
	openAIQuote := codexLoginQuote(responsesReceipt(out)) + pinnedKey.cache
	if out.Code != 200 || !strings.Contains(openAIQuote, `entry="openai/`) {
		t.Fatalf("ordinary OpenAI answer %d %s", out.Code, out.Body)
	}
	geminiMarker, openAIMarker := strings.SplitN(geminiQuote, ";", 2)[0], strings.SplitN(openAIQuote, ";", 2)[0]
	for _, crossed := range []struct{ session, quote, body string }{
		{geminiConversation, openAIQuote, geminiBody},
		{openAIConversation, geminiQuote, openAIBody},
		{geminiConversation, openAIMarker + strings.TrimPrefix(geminiQuote, geminiMarker), geminiBody},
		{openAIConversation, geminiMarker + strings.TrimPrefix(openAIQuote, openAIMarker), openAIBody},
	} {
		f.refuseOn(crossed.session, crossed.quote, crossed.body)
	}
	f.acceptGemini(geminiConversation, geminiQuote, geminiBody, "token-ga")
	before := len(f.peer.calls())
	f.accept(f.guarded(conversationHeaders(openAIConversation), openAIQuote, openAIBody), before, "token-ra", openAIMarker)
}

const (
	geminiConversation = "gemini-conversation"
	openAIConversation = "openai-conversation"
)

// A route Antigravity and a Gemini key both serve, Antigravity first, as on a
// Pi user's list. Antigravity's answers carry no receipt and record nothing a
// keeper can pin. When Antigravity cools down and the Gemini key answers, that
// answer can be pinned, whichever account the route would pick next. Once
// Antigravity answers the conversation, the Gemini key's quote refuses with
// zero sends until the key answers it again.
func TestKeeperPinGeminiBehindAntigravity(t *testing.T) {
	f := newGeminiPinFixture(t, nil)
	f.manager.RegisterExecutor(native.NewAntigravityExecutor(f.cfg))
	f.register(&coreauth.Auth{ID: "keeper-ag", Provider: "antigravity", Status: coreauth.StatusActive,
		Attributes: map[string]string{"priority": "-13", "auth_kind": "oauth"},
		Metadata:   map[string]any{"access_token": "token-ag", "project_id": "fixture", "expired": time.Now().Add(24 * time.Hour).Format(time.RFC3339)}})
	body := geminiPinBody(`,"stream":true`)
	antigravity := func() {
		t.Helper()
		out := f.post("/v1/responses", body, conversationHeaders(responsesKeeperSession))
		calls := f.peer.calls()
		if out.Code != 200 || calls[len(calls)-1].token != "token-ag" || responsesReceipt(out).Exists() {
			t.Fatalf("ordinary Antigravity answer %d arrivals=%v body=%s", out.Code, calls, out.Body)
		}
	}
	antigravity()

	f.coolAuth("keeper-ag", "antigravity")
	quote := f.ordinaryGemini(responsesKeeperSession, body, "token-ga")
	f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")
	f.healAuth("keeper-ag", "antigravity")
	f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")

	f.coolAuth("keeper-ga", "gemini")
	// A guarded turn cannot fall back to the available provider.
	f.refuseOn(responsesKeeperSession, quote, body)
	antigravity()
	f.healAuth("keeper-ga", "gemini")
	f.refuseOn(responsesKeeperSession, quote, body)
	f.coolAuth("keeper-ag", "antigravity")
	f.refuseOn(responsesKeeperSession, quote, body)

	if again := f.ordinaryGemini(responsesKeeperSession, body, "token-ga"); again != quote {
		t.Fatalf("the key's quote changed: %s, then %s", quote, again)
	}
	f.acceptGemini(responsesKeeperSession, quote, body, "token-ga")
}
