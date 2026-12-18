package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const geminiKeeperModel = "gemini-3.8-flash"

const geminiKeeperUsage = `"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1,"totalTokenCount":9}`

func geminiKeeperAnswer(finish string) string {
	return `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"index":0,"finishReason":"` + finish + `"}],` +
		geminiKeeperUsage + `,"modelVersion":"` + geminiKeeperModel + `"}`
}

func geminiKeeperKey() *cliproxyauth.Auth {
	return &cliproxyauth.Auth{ID: "keeper-gemini", Provider: "gemini",
		Attributes: map[string]string{"auth_kind": "apikey", "api_key": "AIza-fixture"}}
}

// geminiKeeperPeer counts every request and answers a generateContent send
// with object, a streamGenerateContent send with stream.
type geminiKeeperPeer struct {
	mu             sync.Mutex
	object, stream string
	redirect       bool
	sent           []*http.Request
	guarded        []bool
}

func (p *geminiKeeperPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	_, _ = io.ReadAll(req.Body)
	_ = req.Body.Close()
	p.mu.Lock()
	p.sent = append(p.sent, req.Clone(context.Background()))
	p.guarded = append(p.guarded, req.GetBody == nil)
	redirect := p.redirect && len(p.sent) == 1
	p.mu.Unlock()
	if redirect {
		return &http.Response{Request: req, StatusCode: http.StatusTemporaryRedirect,
			Header: http.Header{"Location": {req.URL.String()}}, Body: http.NoBody}, nil
	}
	if strings.HasSuffix(req.URL.Path, ":streamGenerateContent") {
		return &http.Response{Request: req, StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(p.stream))}, nil
	}
	return &http.Response{Request: req, StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(p.object))}, nil
}

func (p *geminiKeeperPeer) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sent)
}

func newGeminiKeeperPeer(finish string) *geminiKeeperPeer {
	return &geminiKeeperPeer{object: geminiKeeperAnswer(finish),
		stream: "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"o\"}]},\"index\":0}]}\r\n\r\n" +
			"data: " + geminiKeeperAnswer(finish) + "\r\n\r\n"}
}

func geminiKeeperResponses(stream bool) cliproxyexecutor.Options {
	return cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream}
}

func geminiKeeperRun(ctx context.Context, executor cliproxyauth.ProviderExecutor, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) error {
	if req.Model == "" {
		req.Model = geminiKeeperModel
	}
	if req.Payload == nil {
		req.Payload = []byte(`{"model":"` + geminiKeeperModel + `","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}],"max_output_tokens":16}`)
	}
	if !opts.Stream {
		_, err := executor.Execute(ctx, auth, req, opts)
		return err
	}
	result, err := executor.ExecuteStream(ctx, auth, req, opts)
	if err != nil {
		return err
	}
	var errChunk error
	for chunk := range result.Chunks {
		if chunk.Err != nil && errChunk == nil {
			errChunk = chunk.Err
		}
	}
	return errChunk
}

func geminiKeeperPayloadRule(path string, value any) *config.Config {
	cfg := &config.Config{}
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: geminiKeeperModel}}, Params: map[string]any{path: value}}}
	return cfg
}

// A guarded send takes only the plain generateContent path of a Gemini API key
// to Google's API, the one send its proof covers. Every other path, credential
// or final request refuses with no upstream request and no admission.
func TestGeminiKeeperGuardedRefusesOtherPaths(t *testing.T) {
	key := func(change func(*cliproxyauth.Auth)) func() *cliproxyauth.Auth {
		return func() *cliproxyauth.Auth {
			a := geminiKeeperKey()
			change(a)
			return a
		}
	}
	countTokens := cliproxyexecutor.Request{Metadata: map[string]any{"action": "countTokens"}}
	for name, tc := range map[string]struct {
		executor func(*config.Config) *GeminiExecutor
		auth     func() *cliproxyauth.Auth
		req      cliproxyexecutor.Request
		opts     func(stream bool) cliproxyexecutor.Options
		cfg      *config.Config
	}{
		"the Interactions executor": {executor: NewGeminiInteractionsExecutor},
		"an Interactions credential": {auth: key(func(a *cliproxyauth.Auth) {
			a.Provider = "gemini-interactions"
		})},
		"a login":        {auth: key(func(a *cliproxyauth.Auth) { a.Attributes["auth_kind"] = "oauth" })},
		"token counting": {req: countTokens},
		"an alt form": {opts: func(stream bool) cliproxyexecutor.Options {
			o := geminiKeeperResponses(stream)
			o.Alt = "json"
			return o
		}},
		"compact": {opts: func(stream bool) cliproxyexecutor.Options {
			o := geminiKeeperResponses(stream)
			o.Alt = "responses/compact"
			return o
		}},
		"chat format": {opts: func(stream bool) cliproxyexecutor.Options {
			o := geminiKeeperResponses(stream)
			o.SourceFormat = sdktranslator.FormatOpenAI
			return o
		}},
		"Gemini format": {opts: func(stream bool) cliproxyexecutor.Options {
			o := geminiKeeperResponses(stream)
			o.SourceFormat = sdktranslator.FormatGemini
			return o
		}},
		"a relay":         {auth: key(func(a *cliproxyauth.Auth) { a.Attributes["base_url"] = "https://relay.example" })},
		"a proxy":         {auth: key(func(a *cliproxyauth.Auth) { a.ProxyURL = "http://proxy.example:3128" })},
		"an added bearer": {auth: key(func(a *cliproxyauth.Auth) { a.Attributes["header:Authorization"] = "Bearer ya29.fixture" })},
		"an added billing project": {auth: key(func(a *cliproxyauth.Auth) {
			a.Attributes["header:X-Goog-User-Project"] = "project-1"
		})},
		"an explicit cache by payload rule":  {cfg: geminiKeeperPayloadRule("cachedContent", "cachedContents/c1")},
		"two candidates by payload rule":     {cfg: geminiKeeperPayloadRule("generationConfig.candidateCount", 2)},
		"a snake-case cache by payload rule": {cfg: geminiKeeperPayloadRule("cached_content", "cachedContents/c1")},
	} {
		for _, stream := range []bool{false, true} {
			cfg := tc.cfg
			if cfg == nil {
				cfg = &config.Config{}
			}
			build, auth, opts := NewGeminiExecutor, geminiKeeperKey, geminiKeeperResponses
			if tc.executor != nil {
				build = tc.executor
			}
			if tc.auth != nil {
				auth = tc.auth
			}
			if tc.opts != nil {
				opts = tc.opts
			}
			peer := newGeminiKeeperPeer("STOP")
			admitted := 0
			ctx := codexKeeperGuarded(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), &admitted)
			err := geminiKeeperRun(ctx, build(cfg), auth(), tc.req, opts(stream))
			if !errors.Is(err, keeperpin.ErrRefused) || peer.calls() != 0 || admitted != 0 {
				t.Errorf("%s stream=%v: err=%v calls=%d admitted=%d", name, stream, err, peer.calls(), admitted)
			}
		}
	}
}

// The plain path sends once, guarded, after admission: to Google's API, with
// the one key and its proved wire. A refused admission sends nothing.
func TestGeminiKeeperGuardedSendsOnce(t *testing.T) {
	for _, stream := range []bool{false, true} {
		peer := newGeminiKeeperPeer("STOP")
		admitted := 0
		attempt := &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { admitted++; return true }, Released: func() {}}
		ctx := keeperpin.WithAttempt(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), attempt)
		if err := geminiKeeperRun(ctx, NewGeminiExecutor(&config.Config{}), geminiKeeperKey(), cliproxyexecutor.Request{}, geminiKeeperResponses(stream)); err != nil {
			t.Fatalf("stream=%v: %v", stream, err)
		}
		want := "https://generativelanguage.googleapis.com/v1beta/models/" + geminiKeeperModel + ":generateContent"
		if stream {
			want = "https://generativelanguage.googleapis.com/v1beta/models/" + geminiKeeperModel + ":streamGenerateContent?alt=sse"
		}
		if peer.calls() != 1 || !peer.guarded[0] || admitted != 1 || peer.sent[0].URL.String() != want ||
			len(peer.sent[0].Header.Values("X-Goog-Api-Key")) != 1 || peer.sent[0].Header.Get("X-Goog-Api-Key") != "AIza-fixture" {
			t.Fatalf("stream=%v: calls=%d guarded=%v admitted=%d sent=%v", stream, peer.calls(), peer.guarded, admitted, peer.sent)
		}
		if wire := attempt.Wire; wire == nil || wire.Model != geminiKeeperModel || wire.Host != "generativelanguage.googleapis.com" || !wire.ValidTerminal.Load() {
			t.Fatalf("stream=%v: wire %+v", stream, wire)
		}

		refused := newGeminiKeeperPeer("STOP")
		ctx = keeperpin.WithAttempt(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(refused)),
			&keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { return false }, Released: func() {}})
		if err := geminiKeeperRun(ctx, NewGeminiExecutor(&config.Config{}), geminiKeeperKey(), cliproxyexecutor.Request{}, geminiKeeperResponses(stream)); !errors.Is(err, keeperpin.ErrRefused) || refused.calls() != 0 {
			t.Fatalf("stream=%v refused admission: err=%v calls=%d", stream, err, refused.calls())
		}
	}
}

// An ordinary turn a keeper observes records its proved wire on a direct 2xx
// answer, valid only when the answer finished: a stop or the output limit,
// with usage and nothing failed. A redirected answer records no wire.
func TestGeminiKeeperOrdinaryWireAndTerminal(t *testing.T) {
	blocked := `{"promptFeedback":{"blockReason":"SAFETY"},` + geminiKeeperUsage + `}`
	failure := `{"error":{"code":500,"status":"INTERNAL"}}`
	unfinished := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"o\"}]},\"index\":0}]}\r\n\r\n"
	answer := func(finish string) func() *geminiKeeperPeer {
		return func() *geminiKeeperPeer { return newGeminiKeeperPeer(finish) }
	}
	for name, tc := range map[string]struct {
		peer       func() *geminiKeeperPeer
		wire, ok   bool
		streamOnly bool
	}{
		"stopped":           {peer: answer("STOP"), wire: true, ok: true},
		"capped":            {peer: answer("MAX_TOKENS"), wire: true, ok: true},
		"stopped by safety": {peer: answer("SAFETY"), wire: true},
		"recitation":        {peer: answer("RECITATION"), wire: true},
		"a blocked prompt": {peer: func() *geminiKeeperPeer {
			return &geminiKeeperPeer{object: blocked, stream: "data: " + blocked + "\r\n\r\n"}
		}, wire: true},
		"an error in the body": {peer: func() *geminiKeeperPeer {
			return &geminiKeeperPeer{object: failure, stream: "data: " + failure + "\r\n\r\n"}
		}, wire: true},
		"a truncated stream": {peer: func() *geminiKeeperPeer { return &geminiKeeperPeer{stream: unfinished} }, wire: true, streamOnly: true},
		"a redirect": {peer: func() *geminiKeeperPeer {
			p := newGeminiKeeperPeer("STOP")
			p.redirect = true
			return p
		}},
	} {
		for _, stream := range []bool{false, true} {
			if tc.streamOnly && !stream {
				continue
			}
			peer := tc.peer()
			attempt := &keeperpin.Attempt{}
			ctx := keeperpin.WithAttempt(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), attempt)
			_ = geminiKeeperRun(ctx, NewGeminiExecutor(&config.Config{}), geminiKeeperKey(), cliproxyexecutor.Request{}, geminiKeeperResponses(stream))
			if got := attempt.Wire != nil; got != tc.wire {
				t.Errorf("%s stream=%v: wire recorded %v, want %v", name, stream, got, tc.wire)
				continue
			}
			if attempt.Wire != nil && attempt.Wire.ValidTerminal.Load() != tc.ok {
				t.Errorf("%s stream=%v: ValidTerminal %v, want %v", name, stream, attempt.Wire.ValidTerminal.Load(), tc.ok)
			}
			if guarded := peer.guarded; len(guarded) == 0 || guarded[0] {
				t.Errorf("%s stream=%v: an ordinary send went guarded: %v", name, stream, guarded)
			}
		}
	}
}
