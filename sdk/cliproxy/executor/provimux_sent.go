package executor

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
)

// Provimux: what an attempt sent (.github/provimux/design/answered-by.md, "What was sent"). Every HTTP client a
// built-in executor sends a model request with is built by a helper that applies upstream's observation seam
// (sdk/httptransport) after the proxy, the pool and the TLS profile are chosen. Provimux puts one decorator on that
// seam, in one place: the context an attempt gets its tracker on (WithUpstreamAttemptTracker), together with a log of
// the attempt's own and a connection trace. The decorator notes each request a client built for the attempt hands its
// transport: the scheme, host and port of the URL, the names of its credential headers, whether it is sent with a Host
// other than the URL's or on another context than the attempt's, and, when the response's headers arrive, the status.
// For a 2xx it then reads the model from the request's body as GetBody gives it again, and keeps only the model: no
// copy of a body outlives its RoundTrip. The trace counts every connection the attempt's context asks for, so one the
// decorator did not see (an upstream WebSocket, a client no helper built) is known. It delegates and changes no byte.
// With models.answered-by off nothing is attached.

// provimuxSentKept is how many requests an attempt's log keeps. An attempt that makes more names no model.
const provimuxSentKept = 16

// provimuxSentLog is one attempt's observations.
type provimuxSentLog struct {
	parent *provimuxSentLog // the log of the attempt this one runs inside, if any

	mu       sync.Mutex
	requests []ProvimuxSentRequest
	overflow bool

	conns    atomic.Int64 // connections the attempt's context asked for (the trace)
	observed atomic.Int64 // of those, the ones asked for by a request the decorator saw
}

func (l *provimuxSentLog) add(request ProvimuxSentRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.requests) >= provimuxSentKept {
		l.overflow = true
		return
	}
	l.requests = append(l.requests, request)
}

type provimuxSentLogKey struct{}

func provimuxSentLogOf(ctx context.Context) *provimuxSentLog {
	if ctx == nil {
		return nil
	}
	log, _ := ctx.Value(provimuxSentLogKey{}).(*provimuxSentLog)
	return log
}

// ProvimuxSent returns what the attempt of ctx sent, when the answer's entry can be certain: among its requests
// answered with a 2xx, other than the closed housekeeping list of the executor that answered (executor, a kind of the
// closed executor list), there is exactly one; it was sent to its URL's own authority on the attempt's context; its
// model was read; and no connection was made in the attempt that the decorator did not see (an upstream WebSocket
// among them). ok is false in every other case.
func ProvimuxSent(ctx context.Context, executor string) (sent ProvimuxSentRequest, ok bool) {
	log := provimuxSentLogOf(ctx)
	if log == nil || executor == "" || log.conns.Load() > log.observed.Load() {
		return ProvimuxSentRequest{}, false
	}
	log.mu.Lock()
	requests := append([]ProvimuxSentRequest(nil), log.requests...)
	overflow := log.overflow
	log.mu.Unlock()
	if overflow {
		return ProvimuxSentRequest{}, false
	}
	candidates := 0
	for _, request := range requests {
		if request.Status < 200 || request.Status > 299 || provimuxHousekeeping(executor, request) {
			continue
		}
		candidates++
		sent = request
	}
	if candidates != 1 || sent.unread || sent.untrusted || sent.detached || sent.Model == "" {
		return ProvimuxSentRequest{}, false
	}
	return sent, true
}

// provimuxOpaqueWebsocketClean reports whether an attempt made no HTTP requests
// or untracked HTTP connections, as expected for an opaque upstream WebSocket.
func provimuxOpaqueWebsocketClean(ctx context.Context) bool {
	log := provimuxSentLogOf(ctx)
	if log == nil || log.conns.Load() != 0 {
		return false
	}
	log.mu.Lock()
	clean := !log.overflow && len(log.requests) == 0
	log.mu.Unlock()
	return clean
}

// provimuxObserveSent returns ctx with the attempt's log, its connection trace and Provimux's decorator on it. Only
// WithUpstreamAttemptTracker calls it. With models.answered-by off it adds nothing.
func provimuxObserveSent(ctx context.Context) context.Context {
	if ctx == nil || !logging.ProvimuxAnsweredBy() {
		return ctx
	}
	log := &provimuxSentLog{parent: provimuxSentLogOf(ctx)}
	ctx = context.WithValue(ctx, provimuxSentLogKey{}, log)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(string) { log.conns.Add(1) }})
	return httptransport.WithDecorator(ctx, func(next http.RoundTripper) http.RoundTripper {
		return &provimuxSentObserver{next: next, log: log}
	})
}

// provimuxSentObserver is the decorator's transport: it notes each request of the client built for log's attempt,
// and delegates.
type provimuxSentObserver struct {
	next http.RoundTripper
	log  *provimuxSentLog
}

func (o *provimuxSentObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	own := provimuxSentLogOf(req.Context())
	observed := provimuxObserveRequest(req)
	if req.URL != nil && req.URL.User != nil {
		// Hostname alone would discard userinfo from the sent authority.
		observed.untrusted = true
	}
	if own != o.log {
		// A request on another context than the attempt's (a detached one): it is not known to be the attempt's
		// own, and no entry is named for it.
		observed.detached = true
	}
	sent := req
	if own != nil {
		// The connection this request asks for is a seen one, for its attempt and every attempt it runs inside.
		sent = sent.WithContext(httptrace.WithClientTrace(sent.Context(), &httptrace.ClientTrace{GetConn: func(string) {
			for log := own; log != nil; log = log.parent {
				log.observed.Add(1)
			}
		}}))
	}
	resp, err := o.next.RoundTrip(sent)
	if err == nil && resp != nil {
		observed.Status = resp.StatusCode
		if observed.Status >= 200 && observed.Status <= 299 && !observed.unread {
			var body string
			observed.Model, body, observed.unread = provimuxModelAndBodyOf(req, observed.mediaType)
			if dispatch := provimuxDispatchOf(req.Context()); dispatch != nil {
				dispatch.observe(&observed, req.Header, body)
				observed.unifiedStatus = provimuxStatus(resp.Header.Get("Anthropic-Ratelimit-Unified-Status"))
				observed.overageStatus = provimuxStatus(resp.Header.Get("Anthropic-Ratelimit-Unified-Overage-Status"))
			}
		}
	}
	o.log.add(observed)
	if own != nil && own != o.log {
		own.add(observed)
	}
	return resp, err
}

// CloseIdleConnections passes the client's call on, as the transport below would receive it without the decorator.
func (o *provimuxSentObserver) CloseIdleConnections() {
	if closer, ok := o.next.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// provimuxHousekeeping reports whether request is on the closed list of requests of executor (a kind of the closed
// executor list) that cannot produce an answer: a token exchange or refresh, a
// model catalog, a project discovery. A request is housekeeping only when the executor that answered is the one that
// sends it, and its method, exact authority (https on the default port, the Host its URL's), exact path and shape are
// those of the list; it carries no model and nothing else makes it doubtful. Every other request counts as one that
// could have produced the answer. The list is closed: a request upstream adds is a candidate until it is named here.
func provimuxHousekeeping(executor string, request ProvimuxSentRequest) bool {
	if request.Model != "" || request.unread || request.untrusted || request.Scheme != "https" || request.Port != "" {
		return false
	}
	for _, known := range provimuxHousekeepingList {
		if known.executor != executor || known.method != request.method || known.host != request.Host || known.path != request.path {
			continue
		}
		switch known.shape {
		case provimuxShapeForm:
			if request.mediaType == "application/x-www-form-urlencoded" {
				return true
			}
		case provimuxShapeJSON:
			if request.mediaType == "application/json" {
				return true
			}
		case provimuxShapeEmpty:
			if request.empty {
				return true
			}
		}
	}
	return false
}

// The shapes of a housekeeping request's body.
const (
	provimuxShapeEmpty = iota // no body (a GET)
	provimuxShapeForm         // a form (a token endpoint)
	provimuxShapeJSON         // JSON without a model
)

// provimuxHousekeepingRequest is one entry of the closed list: the executor that sends it, a method, an exact host, an
// exact path, and the shape of its body.
type provimuxHousekeepingRequest struct {
	executor   string
	method     string
	host, path string
	shape      int
}

// provimuxHousekeepingList is the closed list. Claude, Codex, xAI, Meta, Devin, Kimi and OpenAI-compatible keys make
// no such request on an attempt's clients: their token refreshes and profile reads run on clients of their own (a
// connection one of them makes on the attempt's context is unseen, and cancels), or in an attempt of their own.
var provimuxHousekeepingList = provimuxHousekeepingEntries()

func provimuxHousekeepingEntries() []provimuxHousekeepingRequest {
	var list []provimuxHousekeepingRequest
	// Google's OAuth token endpoint: a Vertex service account's token exchange, an Antigravity or Gemini login's
	// refresh. A form POST.
	for _, executor := range []string{"vertex", "antigravity", "gemini"} {
		list = append(list,
			provimuxHousekeepingRequest{executor: executor, method: http.MethodPost, host: "oauth2.googleapis.com", path: "/token", shape: provimuxShapeForm},
			provimuxHousekeepingRequest{executor: executor, method: http.MethodPost, host: "www.googleapis.com", path: "/oauth2/v4/token", shape: provimuxShapeForm})
	}
	// Antigravity: project discovery, onboarding and the user's information, before a first answer of a login. JSON
	// without a model, to its three hosts.
	for _, host := range []string{"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com", "daily-cloudcode-pa.sandbox.googleapis.com"} {
		for _, path := range []string{"/v1internal:loadCodeAssist", "/v1internal:onboardUser", "/v1internal:fetchUserInfo"} {
			list = append(list, provimuxHousekeepingRequest{executor: "antigravity", method: http.MethodPost, host: host, path: path, shape: provimuxShapeJSON})
		}
	}
	// Copilot: the exchange of the GitHub token for Copilot's, and Copilot's model catalog on its four API hosts.
	list = append(list, provimuxHousekeepingRequest{executor: "copilot", method: http.MethodGet, host: "api.github.com", path: "/copilot_internal/v2/token", shape: provimuxShapeEmpty})
	for _, host := range []string{"api.githubcopilot.com", "api.individual.githubcopilot.com", "api.business.githubcopilot.com", "api.enterprise.githubcopilot.com"} {
		list = append(list, provimuxHousekeepingRequest{executor: "copilot", method: http.MethodGet, host: host, path: "/models", shape: provimuxShapeEmpty})
	}
	return list
}
