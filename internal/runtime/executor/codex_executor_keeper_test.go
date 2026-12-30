package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/codexvideo"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func codexKeeperKey() *cliproxyauth.Auth {
	return &cliproxyauth.Auth{ID: "keeper-key", Provider: "codex",
		Attributes: map[string]string{"auth_kind": "apikey", "api_key": "sk-fixture", "base_url": "https://api.openai.com/v1"}}
}

// codexKeeperPeer counts every request and answers with status, or a finished
// Responses stream for 200.
type codexKeeperPeer struct {
	mu        sync.Mutex
	status    int
	encodings []string
	guarded   []bool
}

func (p *codexKeeperPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	_, _ = io.ReadAll(req.Body)
	_ = req.Body.Close()
	p.mu.Lock()
	p.encodings = append(p.encodings, req.Header.Get("Content-Encoding"))
	p.guarded = append(p.guarded, req.GetBody == nil)
	status := p.status
	p.mu.Unlock()
	if status != http.StatusOK {
		return &http.Response{Request: req, StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture rejects the body"}}`))}, nil
	}
	return &http.Response{Request: req, StatusCode: status, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader("event: response.completed\ndata: " + codexCompletedEventBody + "\n\n"))}, nil
}

func (p *codexKeeperPeer) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.encodings)
}

func codexKeeperRun(ctx context.Context, executor cliproxyauth.ProviderExecutor, auth *cliproxyauth.Auth, stream bool, opts cliproxyexecutor.Options) error {
	req := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: codexCompressionPayload()}
	if !stream {
		_, err := executor.Execute(ctx, auth, req, opts)
		return err
	}
	result, err := executor.ExecuteStream(ctx, auth, req, opts)
	if err != nil {
		return err
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			return chunk.Err
		}
	}
	return nil
}

// An API key never compresses, so a rejected body is never resent as plain
// bytes: one request, ordinary or observed by a keeper turn.
func TestCodexKeeperAPIKeyNeverTakesTheZstdRetry(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, observed := range []bool{false, true} {
			peer := &codexKeeperPeer{status: http.StatusBadRequest}
			ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer))
			if observed {
				ctx = keeperpin.WithAttempt(ctx, &keeperpin.Attempt{})
			}
			cfg := codexCompressionConfig()
			cfg.Codex.UpstreamRequestCompressionMinBytes = 1
			err := codexKeeperRun(ctx, NewCodexExecutor(cfg), codexKeeperKey(), stream, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream})
			if err == nil || len(peer.encodings) != 1 || peer.encodings[0] != "" {
				t.Fatalf("stream=%v observed=%v: err=%v encodings=%q", stream, observed, err, peer.encodings)
			}
		}
	}
}

func codexKeeperGuarded(ctx context.Context, admitted *int) context.Context {
	return keeperpin.WithAttempt(ctx, &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { *admitted++; return true }, Released: func() {}})
}

func TestCodexKeeperRefusesVideoBeforeUpload(t *testing.T) {
	for _, stream := range []bool{false, true} {
		peer := &codexKeeperPeer{status: http.StatusOK}
		admitted := 0
		ctx := codexKeeperGuarded(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), &admitted)
		ctx = codexvideo.WithFile(ctx, "file-test", []byte("video"))
		opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream}
		err := codexKeeperRun(ctx, NewCodexAutoExecutor(codexCompressionConfig()), codexKeeperKey(), stream, opts)
		if !errors.Is(err, keeperpin.ErrRefused) || peer.calls() != 0 || admitted != 0 {
			t.Errorf("stream=%v: err=%v calls=%d admitted=%d", stream, err, peer.calls(), admitted)
		}
	}
}

// A guarded send takes only the plain Responses path that its proof covers.
// A websockets key sends HTTP for an HTTP caller; the pin refuses it earlier,
// with the credential.
func TestCodexKeeperGuardedRefusesOtherPaths(t *testing.T) {
	responses := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
	// A compat model compacts locally, so its Responses request is rebuilt
	// before the send.
	localCompaction := codexCompressionConfig()
	localCompaction.CodexKey = []config.CodexKey{{APIKey: "sk-fixture", BaseURL: "https://api.openai.com/v1",
		Models: []config.CodexModel{{Name: "gpt-5.4", IsCompat: true}}}}
	for name, tc := range map[string]struct {
		auth func() *cliproxyauth.Auth
		opts cliproxyexecutor.Options
		cfg  *config.Config
	}{
		"compact":     {codexKeeperKey, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Alt: "responses/compact"}, nil},
		"chat format": {codexKeeperKey, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI}, nil},
		"images":      {codexKeeperKey, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString(codexOpenAIImageSourceFormat)}, nil},
		"http-to-ws": {func() *cliproxyauth.Auth {
			a := codexKeeperKey()
			a.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "true"
			return a
		}, responses, nil},
		"local compaction": {codexKeeperKey, responses, localCompaction},
	} {
		cfg := tc.cfg
		if cfg == nil {
			cfg = codexCompressionConfig()
		}
		for _, stream := range []bool{false, true} {
			peer := &codexKeeperPeer{status: http.StatusOK}
			admitted := 0
			ctx := codexKeeperGuarded(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), &admitted)
			tc.opts.Stream = stream
			err := codexKeeperRun(ctx, NewCodexAutoExecutor(cfg), tc.auth(), stream, tc.opts)
			if !errors.Is(err, keeperpin.ErrRefused) || peer.calls() != 0 || admitted != 0 {
				t.Errorf("%s stream=%v: err=%v calls=%d admitted=%d", name, stream, err, peer.calls(), admitted)
			}
		}
	}

	// The plain path sends once, guarded, after admission.
	for _, stream := range []bool{false, true} {
		peer := &codexKeeperPeer{status: http.StatusOK}
		admitted := 0
		ctx := codexKeeperGuarded(context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer)), &admitted)
		responses.Stream = stream
		err := codexKeeperRun(ctx, NewCodexAutoExecutor(codexCompressionConfig()), codexKeeperKey(), stream, responses)
		if err != nil || admitted != 1 || len(peer.guarded) != 1 || !peer.guarded[0] || peer.encodings[0] != "" {
			t.Fatalf("plain guarded stream=%v: err=%v admitted=%d guarded=%v encodings=%q", stream, err, admitted, peer.guarded, peer.encodings)
		}
	}
}

// Any send without its keeper proof refuses a guarded attempt before the
// transport sees it.
func TestCodexKeeperUnprovedSendRefused(t *testing.T) {
	peer := &codexKeeperPeer{status: http.StatusOK}
	admitted := 0
	ctx := codexKeeperGuarded(t.Context(), &admitted)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.openai.com/v1/responses", strings.NewReader(`{"model":"gpt-5.4"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = doCodexRequest(&http.Client{Transport: peer}, req, []byte(`{"model":"gpt-5.4"}`), nil, nil); !errors.Is(err, keeperpin.ErrRefused) || peer.calls() != 0 || admitted != 0 {
		t.Fatalf("unproved guarded send: err=%v calls=%d admitted=%d", err, peer.calls(), admitted)
	}
}

func codexKeeperLogin(account string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{ID: "keeper-login", Provider: "codex",
		Metadata: map[string]any{"type": "codex", "access_token": "token-login", "account_id": account}}
}

// Upstream's opt-in zstd of a login's request bodies
// (codex.upstream-request-compression) meets the keeper, which observes every
// Responses turn while models.answered-by is on, as Claude's gzip does:
//   - compression off (upstream's default): an observed turn goes out as
//     identity bytes and records its wire, which names chatgpt.com;
//   - compression on: an observed turn that the compression compresses goes out
//     zstd and records no wire;
//   - compression on: a guarded (admitted) keeper turn still goes out as
//     identity bytes;
//   - compression on: an observed turn too small to compress keeps identity
//     bytes and records its wire.
//
// A login without its workspace proves nothing, and its guarded send never
// reaches the transport.
func TestCodexKeeperLoginWithOptInZstd(t *testing.T) {
	responses := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
	off := codexCompressionConfig()
	off.Codex.UpstreamRequestCompression = false
	on := codexCompressionConfig()
	on.Codex.UpstreamRequestCompressionMinBytes = 1
	above := codexCompressionConfig()
	above.Codex.UpstreamRequestCompressionMinBytes = 1 << 20
	for _, stream := range []bool{false, true} {
		responses.Stream = stream
		peer := &codexKeeperPeer{status: http.StatusOK}
		ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(peer))
		run := func(ctx context.Context, cfg *config.Config, account string) (string, error) {
			before := peer.calls()
			err := codexKeeperRun(ctx, NewCodexAutoExecutor(cfg), codexKeeperLogin(account), stream, responses)
			if peer.calls() != before+1 {
				return "", err
			}
			return peer.encodings[before], err
		}

		observed := &keeperpin.Attempt{}
		encoding, err := run(keeperpin.WithAttempt(ctx, observed), off, "workspace-1")
		if err != nil || encoding != "" || observed.Wire == nil || observed.Wire.Host != "chatgpt.com" {
			t.Fatalf("compression off, observed stream=%v: err=%v encoding=%q wire=%+v", stream, err, encoding, observed.Wire)
		}

		observed = &keeperpin.Attempt{Wire: &keeperpin.Wire{Model: "stale-from-an-earlier-attempt"}}
		encoding, err = run(keeperpin.WithAttempt(ctx, observed), on, "workspace-1")
		if err != nil || encoding != "zstd" || observed.Wire != nil {
			t.Fatalf("compression on, observed stream=%v: err=%v encoding=%q wire=%+v", stream, err, encoding, observed.Wire)
		}

		admitted := 0
		guarded := codexKeeperGuarded(ctx, &admitted)
		encoding, err = run(guarded, on, "workspace-1")
		wire := keeperpin.CurrentAttempt(guarded).Wire
		if err != nil || admitted != 1 || !peer.guarded[peer.calls()-1] || encoding != "" || wire == nil || wire.Host != "chatgpt.com" {
			t.Fatalf("compression on, guarded stream=%v: err=%v admitted=%d encoding=%q wire=%+v", stream, err, admitted, encoding, wire)
		}

		observed = &keeperpin.Attempt{}
		encoding, err = run(keeperpin.WithAttempt(ctx, observed), above, "workspace-1")
		if err != nil || encoding != "" || observed.Wire == nil {
			t.Fatalf("compression on, observed below the threshold stream=%v: err=%v encoding=%q wire=%+v", stream, err, encoding, observed.Wire)
		}

		unnamed := &keeperpin.Attempt{}
		if _, err = run(keeperpin.WithAttempt(ctx, unnamed), off, ""); err != nil || unnamed.Wire != nil {
			t.Fatalf("login without a workspace stream=%v: err=%v wire=%+v", stream, err, unnamed.Wire)
		}
		before := peer.calls()
		admitted = 0
		err = codexKeeperRun(codexKeeperGuarded(ctx, &admitted), NewCodexAutoExecutor(off), codexKeeperLogin(""), stream, responses)
		if !errors.Is(err, keeperpin.ErrRefused) || peer.calls() != before || admitted != 0 {
			t.Fatalf("guarded login without a workspace stream=%v: err=%v calls=%d admitted=%d", stream, err, peer.calls()-before, admitted)
		}
	}
}
