package helps

import (
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/httpfetch"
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

// Do sends a Claude request at its keeper boundary. An ordinary attempt is
// marked as attempted by the caller before it comes here.
func (info KeeperClaudeRequest) Do(client *http.Client, req *http.Request, attempt *keeperpin.Attempt) (*http.Response, error) {
	return keeperWire{auth: info.Auth, cfg: info.Config, track: info.Track, prove: info.prove,
		fresh: func(proxyutil.Setting) http.RoundTripper { return newClaudeCodeRoundTripper("") },
	}.do(client, req, attempt)
}

// KeeperCodexRequest is the Codex HTTP executor's keeper boundary: an OpenAI
// API key's Responses POST to api.openai.com, or a Codex login's to the
// ChatGPT Codex backend.
type KeeperCodexRequest struct {
	Auth   *coreauth.Auth
	Config *config.Config
	Secret string
	// Login marks a login's send. AccountID is the workspace its
	// Chatgpt-Account-Id header names; a login without one proves nothing.
	Login     bool
	AccountID string
	// Doc is the final body. It is read once, before the send: nothing may read
	// it while it is uploaded, and a streamed upload is let go once sent.
	Doc   *ojson.Doc
	Track func(*http.Client) *http.Client
}

func (info KeeperCodexRequest) Do(client httpfetch.Doer, req *http.Request, attempt *keeperpin.Attempt) (*http.Response, error) {
	fresh := newKeeperOpenAITransport
	if info.Login {
		fresh = newKeeperChatGPTTransport
	}
	return keeperWire{auth: info.Auth, cfg: info.Config, track: info.Track, prove: info.prove, sent: info.sent, fresh: fresh}.do(client, req, attempt)
}

// KeeperCompatRequest proves the compat executor's final Chat Completions
// request to Moonshot or OpenRouter, after all configured payload rules and
// header overrides.
type KeeperCompatRequest struct {
	Auth   *coreauth.Auth
	Config *config.Config
	Body   []byte
	Track  func(*http.Client) *http.Client
}

func (info KeeperCompatRequest) Do(client *http.Client, req *http.Request) (*http.Response, error) {
	attempt := keeperpin.CurrentAttempt(req.Context())
	if attempt == nil {
		return client.Do(req)
	}
	return keeperWire{auth: info.Auth, cfg: info.Config, track: info.Track, prove: info.prove,
		allowProxy: func(proxy proxyutil.Setting) bool { return coreauth.KeeperCompatDirect(info.Auth, proxy) },
		fresh: func(proxyutil.Setting) http.RoundTripper {
			return newKeeperOpenAITransport(proxyutil.Setting{Mode: proxyutil.ModeDirect})
		},
	}.do(client, req, attempt)
}

func (info KeeperCompatRequest) prove(req *http.Request) *keeperpin.Wire {
	var host string
	var body ojson.Result
	var terms keeperpin.Terms
	valid := false
	switch {
	case coreauth.KeeperMoonshotAPIKey(info.Auth):
		host = keeperpin.MoonshotHost
		body, valid = keeperpin.MoonshotPayload(info.Body)
	case coreauth.KeeperOpenRouterAPIKey(info.Auth):
		host = keeperpin.OpenRouterHost
		body, terms, valid = keeperpin.OpenRouterWire(info.Body, keeperpin.Values(req.Header, openRouterSessionHeader))
	}
	if !valid || req.Method != http.MethodPost || req.URL == nil ||
		req.Host != req.URL.Host || len(keeperpin.Values(req.Header, "Host")) != 0 {
		return nil
	}
	base := strings.TrimSuffix(strings.TrimSpace(info.Auth.Attributes["base_url"]), "/")
	if req.URL.User != nil || req.URL.Opaque != "" || req.URL.String() != base+"/chat/completions" ||
		!keeperBearer(req.Header, strings.TrimSpace(info.Auth.Attributes[coreauth.AttributeAPIKey])) ||
		len(keeperpin.Values(req.Header, "Chatgpt-Account-Id")) != 0 {
		return nil
	}
	model, modelRead := coreexecutor.ProvimuxPreparedModel(req)
	if !modelRead || body.Get("model").Type != ojson.String || body.Get("model").String() != model {
		return nil
	}
	key := body.Get("prompt_cache_key")
	if key.Exists() && key.Type != ojson.String {
		return nil
	}
	terms.Key = strings.Clone(key.String())
	return &keeperpin.Wire{Model: model, Host: host, Signer: "authorization", Terms: terms}
}

// KeeperGeminiRequest is the Gemini executor's keeper boundary: a Gemini API
// key's generateContent POST to Google's Gemini API, streamed or not.
type KeeperGeminiRequest struct {
	Auth   *coreauth.Auth
	Config *config.Config
	Secret string
	Stream bool
	Body   []byte
	Track  func(*http.Client) *http.Client
}

func (info KeeperGeminiRequest) Do(client *http.Client, req *http.Request, attempt *keeperpin.Attempt) (*http.Response, error) {
	return keeperWire{auth: info.Auth, cfg: info.Config, track: info.Track, prove: info.prove, fresh: newKeeperOpenAITransport}.do(client, req, attempt)
}

// keeperWire is the send boundary every keeper protocol shares. An ordinary
// attempt records the proved wire of a direct 2xx answer. A guarded attempt
// sends once, after admission, on a fresh transport, or not at all.
type keeperWire struct {
	auth  *coreauth.Auth
	cfg   *config.Config
	track func(*http.Client) *http.Client
	prove func(*http.Request) *keeperpin.Wire
	// A provider may also disallow an inherited environment proxy.
	allowProxy func(proxyutil.Setting) bool
	// sent checks the request an answer reports against the proof. nil proves it
	// again, which needs a body that can still be read after the send.
	sent func(*http.Request) bool
	// fresh builds the single-use transport of a guarded send.
	fresh func(proxyutil.Setting) http.RoundTripper
}

func (w keeperWire) do(client httpfetch.Doer, req *http.Request, attempt *keeperpin.Attempt) (*http.Response, error) {
	ctx := req.Context()
	injected, _ := ctx.Value("cliproxy.roundtripper").(http.RoundTripper)
	// Fixture transports use the existing observation seam inside Go test binaries.
	proxy, proxyErr := proxyutil.Parse(effectiveProxyURL(ctx, w.cfg, w.auth))
	trusted := proxyErr == nil && proxy.Mode != proxyutil.ModeProxy && (injected == nil || proxy.Mode == proxyutil.ModeDirect || testing.Testing())
	var wire *keeperpin.Wire
	if trusted && (w.allowProxy == nil || w.allowProxy(proxy)) {
		wire = w.prove(req)
	}
	if attempt.Admit == nil {
		attempt.Wire = nil
		redirected := false
		passive := keeperWatchRedirects(client, func() { redirected = true })
		if wire == nil || passive == nil {
			return client.Do(req)
		}
		sent := w.sent
		if sent == nil {
			sent = func(req *http.Request) bool { return w.prove(req) != nil }
		}
		resp, err := passive.Do(req)
		if err == nil && !redirected && resp.StatusCode >= 200 && resp.StatusCode < 300 &&
			(resp.Request == nil || sent(resp.Request)) {
			attempt.Wire = wire
		}
		return resp, err
	}
	if wire == nil || req.Body == nil || req.Body == http.NoBody || req.ContentLength <= 0 {
		return nil, keeperpin.ErrRefused
	}

	// Own a fresh transport. In particular a configured per-key pool and an
	// idempotency key cannot combine into a replay on a reused connection.
	transport := w.fresh(proxy)
	if injected != nil && proxy.Mode == proxyutil.ModeInherit && testing.Testing() {
		transport = injected
	}
	// Usage timing starts after admission. The sent-model observer still wraps
	// admission so it can inspect the original replay reader.
	tracked := w.track(&http.Client{Transport: transport})
	single := &keeperSingleTransport{next: tracked.Transport, attempt: attempt, wire: wire}
	once := http.Client{Transport: single, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	observed := httptransport.Decorate(ctx, &once)
	if w.cfg != nil {
		if timeout := w.cfg.TLSHandshakeTimeout(); timeout > time.Duration(0) {
			observed.Transport = &tlsHandshakeTimeoutRoundTripper{base: observed.Transport, timeout: timeout}
		}
	}
	return observed.Do(req)
}

// keeperWatchRedirects returns client with every redirect it is offered reported
// to seen and its policy unchanged, or nil for a client of another kind. A
// streaming client stays one, so it still lets go of a consumed upload.
func keeperWatchRedirects(client httpfetch.Doer, seen func()) httpfetch.Doer {
	watch := func(client *http.Client) *http.Client {
		passive := *client
		passive.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			seen()
			if client.CheckRedirect != nil {
				return client.CheckRedirect(next, via)
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		}
		return &passive
	}
	switch client := client.(type) {
	case *http.Client:
		return watch(client)
	case StreamRequestClient:
		return StreamRequestClient{Client: watch(client.Client)}
	}
	return nil
}

type keeperSingleTransport struct {
	next    http.RoundTripper
	attempt *keeperpin.Attempt
	wire    *keeperpin.Wire
	used    atomic.Bool
}

func (t *keeperSingleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
	if !keeperPlainJSON(req.Header) {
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
	return &keeperpin.Wire{Model: model, Host: "api.anthropic.com", Signer: signer, Terms: terms, Previous: strings.Clone(previous.String())}
}

func keeperAnthropicHost(host string) bool {
	return strings.EqualFold(host, "api.anthropic.com") || strings.EqualFold(host, "api.anthropic.com:443")
}

// keeperPlainJSON accepts one JSON body sent as identity bytes, the only form
// the wire proof and the private replay read.
func keeperPlainJSON(headers http.Header) bool {
	if encodings := keeperpin.Values(headers, "Content-Encoding"); len(encodings) != 0 && (len(encodings) != 1 || !strings.EqualFold(encodings[0], "identity")) {
		return false
	}
	contentTypes := keeperpin.Values(headers, "Content-Type")
	if len(contentTypes) != 1 {
		return false
	}
	media, _, err := mime.ParseMediaType(contentTypes[0])
	return err == nil && media == "application/json"
}

func keeperBearer(header http.Header, secret string) bool {
	for _, name := range []string{"Proxy-Authorization", "Cookie", "X-Api-Key", "Api-Key", "OpenAI-Organization", "OpenAI-Project", keeperpin.Header} {
		if len(keeperpin.Values(header, name)) != 0 {
			return false
		}
	}
	bearers := keeperpin.Values(header, "Authorization")
	return len(bearers) == 1 && subtle.ConstantTimeCompare([]byte(bearers[0]), []byte("Bearer "+secret)) == 1 && keeperPlainJSON(header)
}

// prove accepts one Responses POST to the credential's own endpoint, signed by
// exactly its token and with no organization, project or session override: an
// API key's to OpenAI's API with no ChatGPT account, a login's to the ChatGPT
// Codex backend naming exactly its own workspace.
func (info KeeperCodexRequest) prove(req *http.Request) *keeperpin.Wire {
	host, workspace, ok := info.head(req)
	if !ok || info.Doc == nil {
		return nil
	}
	body, valid := keeperpin.Object(info.Doc.Bytes())
	model, modelRead := coreexecutor.ProvimuxPreparedModel(req)
	if !valid || !modelRead {
		return nil
	}
	terms, ok := keeperResponsesTerms(body)
	if !ok {
		return nil
	}
	return &keeperpin.Wire{Model: model, Host: host, Signer: "authorization", Workspace: workspace, Terms: terms}
}

// sent reports whether the request an answer names still has the address,
// credential and plain encoding of the proof. The body was proved before the
// send and cannot be read again: a streaming client has let go of it.
func (info KeeperCodexRequest) sent(req *http.Request) bool {
	_, _, ok := info.head(req)
	return ok
}

// head checks everything of the request but its body.
func (info KeeperCodexRequest) head(req *http.Request) (host, workspace string, ok bool) {
	host, path := "api.openai.com", "/v1/responses"
	if info.Login {
		host, path = "chatgpt.com", "/backend-api/codex/responses"
	}
	if req.Method != http.MethodPost || req.URL == nil || req.URL.Scheme != "https" || !keeperHost(req.URL.Host, host) ||
		req.URL.User != nil || req.URL.EscapedPath() != path || req.URL.RawQuery != "" ||
		(req.Host != "" && !keeperHost(req.Host, host)) || info.Secret == "" || (info.Login && info.AccountID == "") {
		return "", "", false
	}
	if hosts := keeperpin.Values(req.Header, "Host"); len(hosts) > 1 || (len(hosts) == 1 && !keeperHost(hosts[0], host)) {
		return "", "", false
	}
	if !keeperBearer(req.Header, info.Secret) {
		return "", "", false
	}
	// A login's token works in each of its workspaces, which can bill apart:
	// the wire names the one this send went to.
	accounts := keeperpin.Values(req.Header, "Chatgpt-Account-Id")
	if info.Login {
		if len(accounts) != 1 || subtle.ConstantTimeCompare([]byte(accounts[0]), []byte(info.AccountID)) != 1 {
			return "", "", false
		}
		workspace = info.AccountID
	} else if len(accounts) != 0 {
		return "", "", false
	}
	return host, workspace, true
}

// keeperGeminiHost is the one host a Gemini API key's keeper wire goes to.
const keeperGeminiHost = "generativelanguage.googleapis.com"

// prove accepts one generateContent POST of a Gemini API key to Google's own
// API: no query but alt=sse on a stream, exactly one x-goog-api-key equal to
// the key, no other credential, billing project or cookie, and a body naming
// the path's model, no explicit context cache and one text candidate.
// Gemini caches implicitly, by prefix: the wire states no cache terms.
func (info KeeperGeminiRequest) prove(req *http.Request) *keeperpin.Wire {
	method, query := "generateContent", ""
	if info.Stream {
		method, query = "streamGenerateContent", "alt=sse"
	}
	if req.Method != http.MethodPost || req.URL == nil || req.URL.Scheme != "https" || !keeperHost(req.URL.Host, keeperGeminiHost) ||
		req.URL.User != nil || req.URL.RawQuery != query || (req.Host != "" && !keeperHost(req.Host, keeperGeminiHost)) || info.Secret == "" {
		return nil
	}
	if hosts := keeperpin.Values(req.Header, "Host"); len(hosts) > 1 || (len(hosts) == 1 && !keeperHost(hosts[0], keeperGeminiHost)) {
		return nil
	}
	for _, name := range []string{"Proxy-Authorization", "Cookie", "Authorization", "X-Api-Key", "Api-Key", "X-Goog-User-Project", keeperpin.Header} {
		if len(keeperpin.Values(req.Header, name)) != 0 {
			return nil
		}
	}
	keys := keeperpin.Values(req.Header, "X-Goog-Api-Key")
	if len(keys) != 1 || subtle.ConstantTimeCompare([]byte(keys[0]), []byte(info.Secret)) != 1 || !keeperPlainJSON(req.Header) {
		return nil
	}
	body, valid := keeperpin.Object(info.Body)
	model, modelRead := coreexecutor.ProvimuxPreparedModel(req)
	if !valid || !modelRead || req.URL.EscapedPath() != "/v1beta/models/"+model+":"+method {
		return nil
	}
	if named := body.Get("model"); named.Exists() && (named.Type != ojson.String || named.String() != model) {
		return nil
	}
	if body.Get("cachedContent").Exists() || body.Get("cached_content").Exists() || !keeperGeminiTextOnly(body) {
		return nil
	}
	return &keeperpin.Wire{Model: model, Host: keeperGeminiHost}
}

// Payload rules can use either spelling independently at each level. Two
// spellings of the same field leave the final request ambiguous.
func keeperGeminiField(object ojson.Result, camel, snake string) (ojson.Result, bool) {
	first, second := object.Get(camel), object.Get(snake)
	if first.Exists() {
		return first, !second.Exists()
	}
	return second, true
}

func keeperGeminiTextOnly(body ojson.Result) bool {
	cfg, ok := keeperGeminiField(body, "generationConfig", "generation_config")
	if !ok || (cfg.Exists() && !cfg.IsObject()) {
		return false
	}
	count, ok := keeperGeminiField(cfg, "candidateCount", "candidate_count")
	if !ok || (count.Exists() && (count.Type != ojson.Number || count.Float() != 1)) {
		return false
	}
	modes, ok := keeperGeminiField(cfg, "responseModalities", "response_modalities")
	if !ok || (modes.Exists() && !modes.IsArray()) {
		return false
	}
	for _, mode := range modes.Array() {
		if mode.Type != ojson.String || mode.String() != "TEXT" {
			return false
		}
	}
	return true
}

// keeperHost reports whether host is want, or want on the https default port.
func keeperHost(host, want string) bool {
	return strings.EqualFold(host, want) || strings.EqualFold(host, want+":443")
}

// keeperResponsesTerms reads the cache terms of a final Responses body: the
// prompt_cache_options ttl an API key carries, the prompt cache key and the
// service tier. prompt_cache_retention, any other cache option or a previous
// response make terms no quote can name.
func keeperResponsesTerms(body ojson.Result) (terms keeperpin.Terms, ok bool) {
	if body.Get("prompt_cache_retention").Exists() || body.Get("previous_response_id").Exists() {
		return terms, false
	}
	if options := body.Get("prompt_cache_options"); options.Exists() {
		ttl, members := options.Get("ttl"), 0
		options.ForEach(func(_, _ ojson.Result) bool {
			members++
			return true
		})
		if !options.IsObject() || members != 1 || ttl.Type != ojson.String || ttl.String() == "" {
			return terms, false
		}
		terms.Retention, terms.Explicit = strings.Clone(ttl.String()), true
	}
	key, tier := body.Get("prompt_cache_key"), body.Get("service_tier")
	if (key.Exists() && key.Type != ojson.String) || (tier.Exists() && tier.Type != ojson.String) {
		return terms, false
	}
	terms.Key, terms.Tier = strings.Clone(key.String()), strings.Clone(tier.String())
	return terms, true
}

// newKeeperOpenAITransport gives a guarded send its own HTTP/1.1 connection,
// used once, with the proxy rule of the ordinary API-key send: from the
// environment, unless the credential asks for a direct connection.
func newKeeperOpenAITransport(proxy proxyutil.Setting) http.RoundTripper {
	transport := &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		DisableKeepAlives: true,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	if proxy.Mode == proxyutil.ModeDirect {
		transport.Proxy = nil
	}
	return transport
}

// newKeeperChatGPTTransport gives a login's guarded send the Chrome TLS profile
// of its ordinary sends to chatgpt.com, which dial directly unless a proxy is
// configured (a proxied credential has no proved wire). That transport opens a
// new connection for every request.
func newKeeperChatGPTTransport(proxyutil.Setting) http.RoundTripper {
	return newUtlsRoundTripper("")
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
			retention = strings.Clone(ttl.String()) // a row keeps it: never a slice of the whole body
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

// KeeperGeminiJSON records whether a proved generateContent answer read as JSON
// is a finished one.
func KeeperGeminiJSON(req *http.Request, data []byte) {
	if attempt := keeperpin.CurrentAttempt(req.Context()); attempt != nil && attempt.Wire != nil {
		attempt.Wire.ValidTerminal.Store(keeperpin.GeminiObject(data))
	}
}
