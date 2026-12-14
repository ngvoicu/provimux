package executor

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// Upstream's opt-in gzip of Claude request bodies (claude.upstream-request-compression) meets the keeper, which
// observes every /v1/messages turn while models.answered-by is on (the default outside tests):
//   - compression off (upstream's default): an observed turn goes out as identity bytes and records its wire;
//   - compression on: an observed turn that the compression compresses goes out gzip and records no wire;
//   - compression on: a guarded (admitted) keeper turn still goes out as identity bytes;
//   - compression on: an observed turn too small to compress keeps identity bytes and records its wire.
//
// Every case sends a request the keeper's wire proof accepts (cases off and guarded show it), so "no wire" in the
// compressed case is the compression's doing, not the fixture's.
func TestProvimuxKeeperClaudeTurnsWithOptInGzip(t *testing.T) {
	const secret = "sk-ant-provimux-keeper-gzip"
	large := provimuxKeeperGzipBody(strings.Repeat("compressible system prompt ", 300))
	small := provimuxKeeperGzipBody("short system prompt")
	if len(large) < 4096 || len(small) >= 4096 {
		t.Fatalf("fixture sizes: large %d bytes (want >= 4096), small %d bytes (want < 4096)", len(large), len(small))
	}
	off, errParse := config.ParseConfigBytes([]byte("config-version: 8\nupstream:\n  claude:\n    upstream-request-compression: false\n"))
	if errParse != nil {
		t.Fatalf("ParseConfigBytes() error = %v", errParse)
	}
	on := claudeCompressionConfig(t)

	type sent struct {
		calls    int
		encoding []string
		body     []byte
	}
	send := func(t *testing.T, cfg *config.Config, body []byte, attempt *keeperpin.Attempt) sent {
		t.Helper()
		var got sent
		transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			got.calls++
			got.encoding = keeperpin.Values(req.Header, "Content-Encoding")
			raw, errRead := io.ReadAll(req.Body)
			_ = req.Body.Close()
			if errRead != nil {
				t.Errorf("read upstream body: %v", errRead)
			}
			if len(got.encoding) == 1 && got.encoding[0] == "gzip" {
				raw = gunzipClaudeTestBody(t, raw)
			}
			got.body = raw
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{}`)),
				Request:    req,
			}, nil
		})
		// The guarded keeper owns its transport; inside tests it takes the injected one, as fixtures do.
		ctx := context.WithValue(keeperpin.WithAttempt(t.Context(), attempt), "cliproxy.roundtripper", http.RoundTripper(transport))
		req, errNew := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages?beta=true", bytes.NewReader(body))
		if errNew != nil {
			t.Fatal(errNew)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", secret)
		resp, errDo := doClaudeUpstreamRequest(&http.Client{Transport: transport}, req, body, cfg, helps.KeeperClaudeRequest{
			Config: cfg,
			Secret: secret,
			Body:   body,
			Track:  func(c *http.Client) *http.Client { return c },
		})
		if errDo != nil {
			t.Fatalf("doClaudeUpstreamRequest() error = %v", errDo)
		}
		_ = resp.Body.Close()
		if got.calls != 1 {
			t.Fatalf("upstream saw %d requests, want 1", got.calls)
		}
		return got
	}
	identity := func(t *testing.T, got sent, want []byte) {
		t.Helper()
		if len(got.encoding) != 0 {
			t.Fatalf("Content-Encoding = %q, want none (identity bytes)", got.encoding)
		}
		if !bytes.Equal(got.body, want) {
			t.Fatalf("upstream body differs from the request body (%d vs %d bytes)", len(got.body), len(want))
		}
	}

	t.Run("compression off, observed turn: identity, wire recorded", func(t *testing.T) {
		attempt := &keeperpin.Attempt{}
		identity(t, send(t, off, large, attempt), large)
		if attempt.Wire == nil {
			t.Fatal("observed turn recorded no wire; the keeper must still record it with compression off")
		}
	})
	t.Run("compression on, observed turn: gzip, no wire", func(t *testing.T) {
		attempt := &keeperpin.Attempt{Wire: &keeperpin.Wire{Model: "stale-from-an-earlier-attempt"}}
		got := send(t, on, large, attempt)
		if len(got.encoding) != 1 || got.encoding[0] != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip: opt-in compression must compress an observed turn", got.encoding)
		}
		if !bytes.Equal(got.body, large) {
			t.Fatalf("gunzipped upstream body differs from the request body (%d vs %d bytes)", len(got.body), len(large))
		}
		if attempt.Wire != nil {
			t.Fatalf("compressed observed turn left wire %+v; a compressed turn must record none", attempt.Wire)
		}
	})
	t.Run("compression on, guarded turn: identity", func(t *testing.T) {
		admitted := 0
		attempt := &keeperpin.Attempt{
			Admit: func(wire *keeperpin.Wire) bool {
				admitted++
				return wire != nil
			},
			Released: func() {},
		}
		identity(t, send(t, on, large, attempt), large)
		if admitted != 1 || attempt.Wire == nil {
			t.Fatalf("guarded turn: admitted %d times, wire %v; want one admission of a proven wire", admitted, attempt.Wire)
		}
	})
	t.Run("compression on, observed turn below the threshold: identity, wire recorded", func(t *testing.T) {
		attempt := &keeperpin.Attempt{}
		identity(t, send(t, on, small, attempt), small)
		if attempt.Wire == nil {
			t.Fatal("uncompressed observed turn recorded no wire")
		}
	})
}

// provimuxKeeperGzipBody is a Claude Messages body the keeper's wire proof accepts: a model and a cache marker.
func provimuxKeeperGzipBody(system string) []byte {
	return []byte(`{"model":"claude-opus-5","max_tokens":16,"system":[{"type":"text","text":"` + system +
		`","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"hi"}]}`)
}
