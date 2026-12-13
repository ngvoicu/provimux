package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const answeredSkipPluginID = "own-plugin"

// answeredSkipHost is a plugin host whose stream-chunk interceptor is the plugin answeredSkipPluginID and, with
// second, one more plugin. It skips as the production host does since upstream's #8981 (v8.1.21): the *Except calls
// leave the named plugin out. chain counts every call into the stream-chunk chain (header init included); own and
// other count the calls in which each plugin's interceptor ran. own edits a payload to "own-edited-…", the second
// plugin to "second-edited-…".
type answeredSkipHost struct {
	second            bool
	chain, own, other atomic.Int32
}

func (h *answeredSkipHost) InterceptRequestBeforeAuth(context.Context, pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return pluginapi.RequestInterceptResponse{}
}

func (h *answeredSkipHost) InterceptRequestAfterAuth(context.Context, pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return pluginapi.RequestInterceptResponse{}
}

func (h *answeredSkipHost) InterceptResponse(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	return pluginapi.ResponseInterceptResponse{}
}

// The production host implements every *Except call; before #8981 the handler asked for all four together.
func (h *answeredSkipHost) InterceptRequestBeforeAuthExcept(ctx context.Context, req pluginapi.RequestInterceptRequest, _ string) pluginapi.RequestInterceptResponse {
	return h.InterceptRequestBeforeAuth(ctx, req)
}

func (h *answeredSkipHost) InterceptRequestAfterAuthExcept(ctx context.Context, req pluginapi.RequestInterceptRequest, _ string) pluginapi.RequestInterceptResponse {
	return h.InterceptRequestAfterAuth(ctx, req)
}

func (h *answeredSkipHost) InterceptResponseExcept(ctx context.Context, req pluginapi.ResponseInterceptRequest, _ string) pluginapi.ResponseInterceptResponse {
	return h.InterceptResponse(ctx, req)
}

func (h *answeredSkipHost) HasStreamInterceptors() bool { return true }

func (h *answeredSkipHost) HasStreamInterceptorsExcept(skip string) bool {
	return skip != answeredSkipPluginID || h.second
}

func (h *answeredSkipHost) InterceptStreamChunk(ctx context.Context, req pluginapi.StreamChunkInterceptRequest) pluginapi.StreamChunkInterceptResponse {
	return h.InterceptStreamChunkExcept(ctx, req, "")
}

func (h *answeredSkipHost) InterceptStreamChunkExcept(_ context.Context, req pluginapi.StreamChunkInterceptRequest, skip string) pluginapi.StreamChunkInterceptResponse {
	h.chain.Add(1)
	body := string(req.Body)
	if skip != answeredSkipPluginID {
		h.own.Add(1)
		body = strings.ReplaceAll(body, "served-by-", "own-edited-served-by-")
	}
	if h.second {
		h.other.Add(1)
		body = strings.ReplaceAll(body, "served-by-", "second-edited-served-by-")
	}
	if req.ChunkIndex < 0 {
		return pluginapi.StreamChunkInterceptResponse{}
	}
	return pluginapi.StreamChunkInterceptResponse{Body: []byte(body)}
}

// A plugin's own model call (host.model: SkipInterceptorPluginID is the calling plugin) that streams, when the only
// stream-chunk interceptor is that plugin: since upstream's #8981 the stream-chunk chain is not entered at all (no
// call, header init included), the chunks are the upstream's as produced, and, as before, the call names nobody to
// anyone: the request's offer stays as it was, a websocket turn's sinks are not called, and the stream headers handed
// to the plugin carry no X-CPA-AUTH-*. The execution does work out the key's statement for such a stream (the chain
// does not apply to it); only InternalSource keeps it from being offered. With another plugin's stream-chunk
// interceptor in the chain, the plugin's own call passes through that one only. A client's stream through the same
// plugin names nobody.
func TestPluginOwnStreamPastItsOwnChunkInterceptorNamesNobody(t *testing.T) {
	payload := []byte(fmt.Sprintf(`{"model":%q,"stream":true}`, answeredOfferModel))
	own := func(t *testing.T, h *BaseAPIHandler, ctx context.Context) (string, http.Header) {
		t.Helper()
		res, errMsg := h.ExecuteModelStream(ctx, ModelExecutionRequest{
			EntryProtocol: "openai-response", Model: answeredOfferModel, Stream: true, Body: payload,
			AuthID: "key", SkipInterceptorPluginID: answeredSkipPluginID,
		})
		if errMsg != nil {
			t.Fatalf("plugin's own stream call: %+v", errMsg)
		}
		var body []byte
		for piece := range res.Chunks {
			if piece.Err != nil {
				t.Fatalf("plugin's own stream call: chunk error %+v", piece.Err)
			}
			body = append(body, piece.Payload...)
		}
		return string(body), res.Headers
	}
	noStatement := func(t *testing.T, headers http.Header) {
		t.Helper()
		for _, name := range []string{logging.CPAAuthKindHeader, logging.CPAAuthProviderHeader, logging.CPAAuthHostHeader} {
			if v := headers.Values(name); len(v) != 0 {
				t.Fatalf("the plugin's own stream hands the plugin %s=%q", name, v)
			}
		}
	}

	t.Run("its only stream-chunk interceptor is the calling plugin", func(t *testing.T) {
		h := newAnsweredOfferHandler(t, &sdkconfig.SDKConfig{}, nil, nil)
		host := &answeredSkipHost{}
		h.SetPluginHost(host)
		c, ctx := answeredOfferRequest(t)
		body, headers := own(t, h, ctx)
		if !strings.Contains(body, "served-by-key") || strings.Contains(body, "edited-") {
			t.Fatalf("chunks = %q, want the key's, unedited", body)
		}
		if n := host.chain.Load(); n != 0 {
			t.Fatalf("the stream-chunk chain was entered %d times for the plugin's own call (own plugin ran %d)", n, host.own.Load())
		}
		noStatement(t, headers)
		if got := offered(c); got != answeredOfferStale {
			t.Fatalf("offered %+v after the plugin's own stream, want the earlier %+v", got, answeredOfferStale)
		}
	})

	t.Run("on a websocket turn", func(t *testing.T) {
		h := newAnsweredOfferHandler(t, &sdkconfig.SDKConfig{}, nil, nil)
		h.SetPluginHost(&answeredSkipHost{})
		var called []string
		ctx := WithAnsweredAuthCallback(context.Background(), func(kind, provider, host string) {
			called = append(called, "auth "+kind+"/"+provider+"/"+host)
		})
		ctx = WithAnsweredStatementCallback(ctx, func(s logging.AuthStatement) {
			called = append(called, fmt.Sprintf("statement %+v", s))
		})
		body, headers := own(t, h, ctx)
		if !strings.Contains(body, "served-by-key") || strings.Contains(body, "edited-") {
			t.Fatalf("chunks = %q, want the key's, unedited", body)
		}
		noStatement(t, headers)
		if len(called) != 0 {
			t.Fatalf("the turn's sinks received %q from the plugin's own stream, want nothing", called)
		}
	})

	t.Run("another plugin's stream-chunk interceptor still runs", func(t *testing.T) {
		h := newAnsweredOfferHandler(t, &sdkconfig.SDKConfig{}, nil, nil)
		host := &answeredSkipHost{second: true}
		h.SetPluginHost(host)
		c, ctx := answeredOfferRequest(t)
		body, headers := own(t, h, ctx)
		if !strings.Contains(body, "second-edited-served-by-key") || strings.Contains(body, "own-edited-") {
			t.Fatalf("chunks = %q, want the second plugin's edit only", body)
		}
		if host.own.Load() != 0 || host.other.Load() == 0 {
			t.Fatalf("own plugin ran %d times, second %d, want 0 and some", host.own.Load(), host.other.Load())
		}
		noStatement(t, headers)
		if got := offered(c); got != answeredOfferStale {
			t.Fatalf("offered %+v after the plugin's own stream, want the earlier %+v", got, answeredOfferStale)
		}
	})

	t.Run("a client's stream through the same plugin names nobody", func(t *testing.T) {
		h := newAnsweredOfferHandler(t, &sdkconfig.SDKConfig{}, nil, nil)
		host := &answeredSkipHost{}
		h.SetPluginHost(host)
		c, ctx := answeredOfferRequest(t)
		data, _, errs := h.ExecuteStreamWithAuthManager(WithPinnedAuthID(ctx, "key"), "openai-response", answeredOfferModel, payload, "")
		var body []byte
		for chunk := range data {
			body = append(body, chunk...)
		}
		for errMsg := range errs {
			if errMsg != nil {
				t.Fatalf("client stream: %+v", errMsg)
			}
		}
		if !strings.Contains(string(body), "own-edited-served-by-key") || host.own.Load() == 0 {
			t.Fatalf("chunks = %q (own plugin ran %d), want the plugin's edit", body, host.own.Load())
		}
		if got := offered(c); got != (logging.AuthStatement{}) {
			t.Fatalf("offered %+v for a client's stream through a chunk interceptor, want none", got)
		}
	})
}
