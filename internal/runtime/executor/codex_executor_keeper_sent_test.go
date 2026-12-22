package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"golang.org/x/net/http2"
)

// A Codex pin is proved from the body once, before the send. What is left to
// check after the answer is everything but the body: a streaming client has let
// go of it by then.

// codexKeeperCredentials are the two kinds of Codex credential a keeper pins,
// each with the host its proved wire names.
var codexKeeperCredentials = map[string]struct {
	auth func() *cliproxyauth.Auth
	host string
}{
	"API key": {codexKeeperKey, "api.openai.com"},
	"login":   {func() *cliproxyauth.Auth { return codexKeeperLogin("workspace-1") }, "chatgpt.com"},
}

// A streamed turn records its pin and lets go of its body once it is sent, as
// upstream's streams do (TestCodexResponsesStreamReleasesRequestBuffers). What
// the pin keeps must not hold the body either: its row outlives the turn.
func TestCodexKeeperStreamPinsAndReleasesBody(t *testing.T) {
	for name, credential := range codexKeeperCredentials {
		for _, useHTTP2 := range []bool{false, true} {
			protocol := "HTTP/1.1"
			if useHTTP2 {
				protocol = "HTTP/2"
			}
			t.Run(name+" over "+protocol, func(t *testing.T) {
				testCodexKeeperStreamLifetime(t, credential.auth(), credential.host, useHTTP2)
			})
		}
	}
}

func testCodexKeeperStreamLifetime(t *testing.T, auth *cliproxyauth.Auth, host string, useHTTP2 bool) {
	const imageBytes = 8 << 20
	const delta = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"
	const completed = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"output\":[]}}\n\n"
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, err := io.Copy(io.Discard, r.Body); err != nil || n < imageBytes || (r.ProtoMajor == 2) != useHTTP2 {
			t.Errorf("upstream read %d bytes over %s: %v", n, r.Proto, err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, delta)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, completed)
	}))
	var transport http.RoundTripper
	if useHTTP2 {
		server.EnableHTTP2 = true
		server.StartTLS()
		h2 := &http2.Transport{TLSClientConfig: server.Client().Transport.(*http.Transport).TLSClientConfig}
		defer h2.CloseIdleConnections()
		transport = h2
	} else {
		server.Start()
		transport = server.Client().Transport
	}
	defer server.Close()
	defer finish()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	var body wireBodyProbe
	peer := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		replay, errReplay := req.GetBody()
		if errReplay != nil {
			return nil, errReplay
		}
		if _, errCopy := io.Copy(&body, replay); errCopy != nil {
			return nil, errCopy
		}
		// The local server stands in for the provider the answer names.
		local := req.Clone(req.Context())
		local.URL.Scheme, local.URL.Host, local.Host = target.Scheme, target.Host, target.Host
		resp, errSend := transport.RoundTrip(local)
		if resp != nil {
			resp.Request = req
		}
		return resp, errSend
	})
	attempt := &keeperpin.Attempt{}
	ctx := keeperpin.WithAttempt(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), attempt)

	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	before := heap()
	result, err := func() (*cliproxyexecutor.StreamResult, error) {
		doc := ojson.NewDoc(makeCodexNormalizedLargeImagePayload(imageBytes))
		for _, field := range [][2]string{{"prompt_cache_key", "session-1"}, {"service_tier", "priority"}} {
			if errSet := doc.Set(field[0], field[1]); errSet != nil {
				t.Fatal(errSet)
			}
		}
		return NewCodexExecutor(&config.Config{}).ExecuteStream(ctx, auth, cliproxyexecutor.Request{Model: "gpt-5.4", Payload: doc.Bytes()},
			cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: true})
	}()
	if err != nil {
		t.Fatal(err)
	}
	if chunk := <-result.Chunks; chunk.Err != nil || !strings.Contains(string(chunk.Payload), "response.output_text.delta") {
		t.Fatalf("first chunk %q: %v", chunk.Payload, chunk.Err)
	}

	wire := attempt.Wire
	if wire == nil || wire.Model != "gpt-5.4" || wire.Host != host || wire.Terms != (keeperpin.Terms{Key: "session-1", Tier: "priority"}) {
		t.Fatalf("a streamed turn recorded %+v", wire)
	}
	if body.size < imageBytes || body.largest < imageBytes {
		t.Fatalf("the probe saw %d bytes, the largest write %d", body.size, body.largest)
	}
	if held := int64(heap()) - int64(before); held > imageBytes/2 {
		t.Errorf("an open turn holds %d bytes for a body of %d", held, body.size)
	}
	if body.Value() != nil {
		t.Error("the sent body is still reachable after the first event")
	}

	finish()
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
	}
	if attempt.Wire != wire || !wire.ValidTerminal.Load() {
		t.Errorf("the finished turn lost its pin: %+v", attempt.Wire)
	}
}

// codexKeeperPinned runs one observed turn against peer and returns the wire it
// recorded. The attempt starts with another turn's wire, which must never stay.
func codexKeeperPinned(t *testing.T, auth *cliproxyauth.Auth, stream bool, peer http.RoundTripper) (*keeperpin.Wire, error) {
	t.Helper()
	attempt := &keeperpin.Attempt{Wire: &keeperpin.Wire{Model: "stale-from-an-earlier-attempt"}}
	ctx := keeperpin.WithAttempt(context.WithValue(t.Context(), "cliproxy.roundtripper", peer), attempt)
	err := codexKeeperRun(ctx, NewCodexExecutor(&config.Config{}), auth, stream,
		cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream})
	return attempt.Wire, err
}

// eachCodexKeeperTurn runs test for both credentials, streamed and not.
func eachCodexKeeperTurn(t *testing.T, test func(t *testing.T, auth *cliproxyauth.Auth, stream bool)) {
	for name, credential := range codexKeeperCredentials {
		for _, stream := range []bool{false, true} {
			mode := "JSON"
			if stream {
				mode = "stream"
			}
			t.Run(name+" "+mode, func(t *testing.T) { test(t, credential.auth(), stream) })
		}
	}
}

// A redirect back to the same address ends in an answer that names a perfect
// request, so only the redirect itself can refuse the pin. An answer outside
// 2xx pins nothing.
func TestCodexKeeperNoPinAfterRedirectOrFailure(t *testing.T) {
	eachCodexKeeperTurn(t, func(t *testing.T, auth *cliproxyauth.Auth, stream bool) {
		peer := &codexKeeperPeer{status: http.StatusOK}
		if wire, err := codexKeeperPinned(t, auth, stream, peer); err != nil || wire == nil || wire.Model != "gpt-5.4" {
			t.Fatalf("a direct 200 recorded %+v: %v", wire, err)
		}

		for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			peer = &codexKeeperPeer{status: http.StatusOK}
			redirects := 0
			wire, err := codexKeeperPinned(t, auth, stream, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if redirects > 0 {
					return peer.RoundTrip(req)
				}
				redirects++
				_, _ = io.Copy(io.Discard, req.Body)
				_ = req.Body.Close()
				return &http.Response{Request: req, StatusCode: status, Header: http.Header{"Location": {req.URL.String()}}, Body: http.NoBody}, nil
			}))
			if err != nil || redirects != 1 || peer.calls() != 1 || wire != nil {
				t.Errorf("a %d and then 200: wire=%+v redirects=%d sends after=%d err=%v", status, wire, redirects, peer.calls(), err)
			}
		}

		for _, status := range []int{http.StatusNotModified, http.StatusBadRequest, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			peer = &codexKeeperPeer{status: status}
			if wire, err := codexKeeperPinned(t, auth, stream, peer); err == nil || peer.calls() == 0 || wire != nil {
				t.Errorf("a %d: wire=%+v sends=%d err=%v", status, wire, peer.calls(), err)
			}
		}
	})
}

// The request an answer names can differ from the one that was proved, when a
// transport below the client rewrote it. Another address, credential, workspace
// or encoding then pins nothing.
func TestCodexKeeperNoPinWhenAnswerNamesAnotherRequest(t *testing.T) {
	eachCodexKeeperTurn(t, func(t *testing.T, auth *cliproxyauth.Auth, stream bool) {
		answerNames := func(change func(*http.Request)) (*keeperpin.Wire, error) {
			peer := &codexKeeperPeer{status: http.StatusOK}
			return codexKeeperPinned(t, auth, stream, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := peer.RoundTrip(req)
				resp.Request = req.Clone(req.Context())
				change(resp.Request)
				return resp, err
			}))
		}
		if wire, err := answerNames(func(*http.Request) {}); err != nil || wire == nil {
			t.Fatalf("an equal request recorded %+v: %v", wire, err)
		}
		changes := map[string]func(*http.Request){
			"another host":       func(r *http.Request) { r.URL.Host = "relay.example" },
			"another path":       func(r *http.Request) { r.URL.Path += "/compact" },
			"a Host override":    func(r *http.Request) { r.Host = "relay.example" },
			"another credential": func(r *http.Request) { r.Header.Set("Authorization", "Bearer other") },
			"no credential":      func(r *http.Request) { r.Header.Del("Authorization") },
			"another workspace":  func(r *http.Request) { r.Header.Set("Chatgpt-Account-Id", "workspace-2") },
			"a zstd body":        func(r *http.Request) { r.Header.Set("Content-Encoding", "zstd") },
		}
		if auth.AuthKind() == cliproxyauth.AuthKindOAuth {
			changes["no workspace"] = func(r *http.Request) { r.Header.Del("Chatgpt-Account-Id") }
		}
		for name, change := range changes {
			if wire, err := answerNames(change); err != nil || wire != nil {
				t.Errorf("%s: wire=%+v err=%v", name, wire, err)
			}
		}
	})
}
