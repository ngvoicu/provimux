package helps

import (
	"crypto/subtle"
	"errors"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

type KeeperClaudeRequest struct {
	Auth   *coreauth.Auth
	Config *config.Config
	Secret string
	Bearer bool
	Fast   bool
	Body   []byte
	Track  func(*http.Client) *http.Client
}

func (info KeeperClaudeRequest) Do(client *http.Client, req *http.Request, attempt *keeperpin.Attempt) (*http.Response, error) {
	ctx := req.Context()
	injected, _ := ctx.Value("cliproxy.roundtripper").(http.RoundTripper)
	// Fixture transports use the existing observation seam inside Go test binaries.
	proxy, proxyErr := proxyutil.Parse(effectiveProxyURL(ctx, info.Config, info.Auth))
	trusted := proxyErr == nil && proxy.Mode != proxyutil.ModeProxy && (injected == nil || proxy.Mode == proxyutil.ModeDirect || testing.Testing())
	var wire *keeperpin.Wire
	if trusted {
		wire = info.prove(req)
	}
	if attempt.Admit == nil {
		attempt.Wire = nil
		if wire == nil {
			coreexecutor.MarkUpstreamAttempt(ctx)
			return client.Do(req)
		}
		// Record redirect participation without changing the existing policy.
		passive := *client
		redirected := false
		passive.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			redirected = true
			if client.CheckRedirect != nil {
				return client.CheckRedirect(next, via)
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		}
		coreexecutor.MarkUpstreamAttempt(ctx)
		resp, err := passive.Do(req)
		if err == nil && !redirected && resp.StatusCode >= 200 && resp.StatusCode < 300 &&
			(resp.Request == nil || info.prove(resp.Request) != nil) {
			attempt.Wire = wire
		}
		return resp, err
	}
	if wire == nil || req.Body == nil || req.Body == http.NoBody || req.ContentLength <= 0 {
		return nil, keeperpin.ErrRefused
	}

	// Own a fresh HTTP/1.1 transport. In particular a configured per-key pool and
	// an idempotency key cannot combine into a replay on a reused connection.
	var transport http.RoundTripper = newClaudeCodeRoundTripper("")
	if injected != nil && proxy.Mode == proxyutil.ModeInherit && testing.Testing() {
		transport = injected
	}
	// Usage timing starts after admission. The sent-model observer still wraps
	// admission so it can inspect the original replay reader.
	tracked := info.Track(&http.Client{Transport: transport})
	single := &keeperClaudeTransport{next: tracked.Transport, attempt: attempt, wire: wire}
	once := http.Client{Transport: single, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	observed := httptransport.Decorate(ctx, &once)
	if info.Config != nil {
		if timeout := info.Config.TLSHandshakeTimeout(); timeout > time.Duration(0) {
			observed.Transport = &tlsHandshakeTimeoutRoundTripper{base: observed.Transport, timeout: timeout}
		}
	}
	return observed.Do(req)
}

type keeperClaudeTransport struct {
	next    http.RoundTripper
	attempt *keeperpin.Attempt
	wire    *keeperpin.Wire
	used    atomic.Bool
}

func (t *keeperClaudeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.used.CompareAndSwap(false, true) || req.Context().Err() != nil || !t.attempt.Admit(t.wire) {
		_ = req.Body.Close()
		return nil, keeperpin.ErrRefused
	}
	t.attempt.Wire = t.wire
	// The sent-model observer above sees the original replay reader. Only the
	// actual transport sees the private non-rewindable POST.
	send := req.Clone(req.Context())
	send.GetBody = nil
	coreexecutor.MarkUpstreamAttempt(req.Context())
	t.attempt.Released()
	return t.next.RoundTrip(send)
}

func (info KeeperClaudeRequest) prove(req *http.Request) *keeperpin.Wire {
	if req.Method != http.MethodPost || !IsAnthropicUpstreamURL(req.URL) || req.URL.EscapedPath() != "/v1/messages" ||
		!keeperAnthropicHost(req.Host) || info.Secret == "" {
		return nil
	}
	if hosts := keeperpin.Values(req.Header, "Host"); len(hosts) > 1 || (len(hosts) == 1 && !keeperAnthropicHost(hosts[0])) {
		return nil
	}
	for _, name := range []string{"Proxy-Authorization", "Cookie", "Anthropic-Organization-Id", "X-Anthropic-Organization-Id", "Anthropic-Workspace-Id", keeperpin.Header} {
		if len(keeperpin.Values(req.Header, name)) != 0 {
			return nil
		}
	}
	keys, bearers := keeperpin.Values(req.Header, "X-Api-Key"), keeperpin.Values(req.Header, "Authorization")
	signer := "x-api-key"
	if info.Bearer {
		signer = "authorization"
		if len(keys) != 0 || len(bearers) != 1 || subtle.ConstantTimeCompare([]byte(bearers[0]), []byte("Bearer "+info.Secret)) != 1 {
			return nil
		}
	} else if len(bearers) != 0 || len(keys) != 1 || subtle.ConstantTimeCompare([]byte(keys[0]), []byte(info.Secret)) != 1 {
		return nil
	}
	if encodings := keeperpin.Values(req.Header, "Content-Encoding"); len(encodings) != 0 && (len(encodings) != 1 || !strings.EqualFold(encodings[0], "identity")) {
		return nil
	}
	contentTypes := keeperpin.Values(req.Header, "Content-Type")
	if len(contentTypes) != 1 {
		return nil
	}
	if media, _, err := mime.ParseMediaType(contentTypes[0]); err != nil || media != "application/json" {
		return nil
	}
	body, valid := keeperpin.Object(info.Body)
	model, modelRead := coreexecutor.ProvimuxPreparedModel(req)
	if !valid || !modelRead {
		return nil
	}
	terms, ok := keeperCacheTerms(body, req.Header, info.Fast)
	if !ok {
		return nil
	}
	previous := body.Get("thread.previous_message_id")
	if previous.Exists() && (previous.Type != ojson.String || previous.String() == "") {
		return nil
	}
	return &keeperpin.Wire{Model: model, Signer: signer, Terms: terms, Previous: strings.Clone(previous.String())}
}

func keeperAnthropicHost(host string) bool {
	return strings.EqualFold(host, "api.anthropic.com") || strings.EqualFold(host, "api.anthropic.com:443")
}

func keeperCacheTerms(body ojson.Result, headers http.Header, fast bool) (terms keeperpin.Terms, ok bool) {
	terms.Tier = "standard"
	if fast {
		terms.Tier = "fast"
	}
	if service := body.Get("service_tier"); service.Exists() {
		if service.Type != ojson.String || (service.String() != "auto" && service.String() != "standard_only" && service.String() != "fast") {
			return terms, false
		}
		terms.Tier += "/" + service.String()
	}
	// The priced cache policy is the retention at the cache breakpoints.
	// An absent cache marker cannot prove that a paid refresh uses a cache.
	// Mixed lifetimes require more quote evidence than this header carries.
	ok = true
	var defaultScope, globalScope bool
	observe := func(marker ojson.Result) {
		if !marker.Exists() || !ok {
			return
		}
		ttl := marker.Get("ttl")
		retention := "5m"
		if ttl.Exists() {
			retention = ttl.String()
			if ttl.Type != ojson.String || (retention != "5m" && retention != "1h") {
				ok = false
				return
			}
			terms.Explicit = true
		}
		if !marker.IsObject() || marker.Get("type").String() != "ephemeral" ||
			(terms.Retention != "" && terms.Retention != retention) {
			ok = false
			return
		}
		scope := marker.Get("scope")
		switch {
		case !scope.Exists():
			defaultScope = true
		case scope.Type == ojson.String && scope.String() == "global":
			globalScope = true
		default:
			ok = false
		}
		terms.Retention = retention
	}
	observe(body.Get("cache_control"))
	for _, item := range body.Get("tools").Array() {
		observe(item.Get("cache_control"))
	}
	for _, item := range body.Get("system").Array() {
		observe(item.Get("cache_control"))
	}
	for _, message := range body.Get("messages").Array() {
		for _, item := range message.Get("content").Array() {
			observe(item.Get("cache_control"))
		}
	}
	for _, tier := range keeperpin.Values(headers, "Anthropic-Service-Tier") {
		if tier != "" {
			return terms, false
		}
	}
	// Placement and count can differ between a turn and its summary. The
	// effective scopes still have to be the same.
	switch {
	case defaultScope && globalScope:
		terms.Scope = "default/global"
	case defaultScope:
		terms.Scope = "default"
	case globalScope:
		terms.Scope = "global"
	}
	return terms, ok && terms.Retention != ""
}

func KeeperClaudeJSON(req *http.Request, data []byte) {
	if attempt := keeperpin.CurrentAttempt(req.Context()); attempt != nil && attempt.Wire != nil {
		attempt.Wire.ValidTerminal.Store(keeperpin.Message(data))
	}
}
