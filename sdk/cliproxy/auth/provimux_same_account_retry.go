package auth

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MoeForge/moego/ojson"
	internallogging "github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Provimux: one second try on the same account when the vendor refused the request as overloaded
// (routing.retry.same-account-retry, on by default).
//
// A second try is sent only when the vendor itself answered, completely, with an error that says in its own structured
// fields that it is overloaded: then it refused the request without starting it, and sending it again cannot start
// anything twice. All of this is required:
//
//   - the try's HTTP exchanges were observed (the request-scoped transport seam, sdk/httptransport) and every one of them
//     got a complete response: status line, headers and the whole body, read to its end; none had a 2xx (or any
//     non-error) status, none failed without a response (refused, reset, closed, timed out, cut short: the vendor may
//     have accepted the request);
//   - the last of them went to the vendor's own API host and has a status its documentation names for the refusal
//     (provimuxOverloadAllowList), and no x-should-retry: false;
//   - its body, parsed as the account's vendor's error format, carries no spend, quota, billing or rate-limit code
//     (provimuxLimitCodes, checked first), and carries the vendor's documented overload value;
//   - the client call has not had its second try yet (one per client call, whatever the rounds, accounts, model pools,
//     fallbacks and refreshes around it), the request is not one that creates something when sent nor offers the image
//     tool, it is not a
//     WebSocket turn, the gateway is not in Home mode, and no request-scoped-errors rule of the owner matches.
//
// Upstream calls the executor in two places, each through provimuxSameAccountOnce (one changed line each):
// executeMixedOnce (conductor_execution.go) and executeStreamWithModelPool (conductor_stream.go). Upstream's code sees
// only the second try's result: the refused first try records no cooldown and moves no binding.

const (
	// provimuxRetryWait is the middle of the wait before the second try; provimuxRetryJitter the most it moves either
	// way: 500 to 1000 ms.
	provimuxRetryWait   = 750 * time.Millisecond
	provimuxRetryJitter = 250 * time.Millisecond
	// ProvimuxRetryAfterMax is the longest Retry-After of the vendor that still allows a second try. A Retry-After of 1
	// or 2 seconds is waited exactly; 0 (or none) means the jittered wait; more than 2 seconds means no second try.
	ProvimuxRetryAfterMax = 2 * time.Second
	// provimuxObservedBodyMax is the largest error body the rule reads; a larger one is never an overload refusal here.
	provimuxObservedBodyMax = 64 << 10
)

// ProvimuxRetryWaitBounds returns the shortest and the longest wait without a Retry-After, for the state path.
func ProvimuxRetryWaitBounds() (time.Duration, time.Duration) {
	return provimuxRetryWait - provimuxRetryJitter, provimuxRetryWait + provimuxRetryJitter
}

// The seams the tests set: the jitter and the wait (a clock the test controls; nothing waits on the machine's speed).
var (
	provimuxRetryJitterOf = func() time.Duration {
		return time.Duration(rand.Int64N(int64(2*provimuxRetryJitter)+1)) - provimuxRetryJitter
	}
	provimuxRetrySleep = func(ctx context.Context, wait time.Duration) error {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
)

// ProvimuxSetRetryClockForTest replaces the wait and the jitter (nil keeps each) and returns the function that puts
// them back. For tests only: a test controls the wait and never waits on the machine's speed.
func ProvimuxSetRetryClockForTest(sleep func(context.Context, time.Duration) error, jitter func() time.Duration) (restore func()) {
	prevSleep, prevJitter := provimuxRetrySleep, provimuxRetryJitterOf
	if sleep != nil {
		provimuxRetrySleep = sleep
	}
	if jitter != nil {
		provimuxRetryJitterOf = jitter
	}
	return func() { provimuxRetrySleep, provimuxRetryJitterOf = prevSleep, prevJitter }
}

// The counts since the process started, for the state path. They count what the gateway itself does: whether a request
// reached the vendor's connection or an answer's first byte arrived is not what they say.
var (
	provimuxRetrySince        = time.Now()
	provimuxSecondCalls       atomic.Uint64
	provimuxSecondCallsOK     atomic.Uint64
	provimuxSecondCallsFailed atomic.Uint64
	provimuxLeftDuringWait    atomic.Uint64
)

// ProvimuxSameAccountRetryCounts is what the rule did since the process started.
type ProvimuxSameAccountRetryCounts struct {
	Since time.Time
	// SecondCalls: the executor was called a second time on the same account (after the wait).
	SecondCalls uint64
	// SecondCallsWithoutError: of those, the call returned without an error (for a stream: the stream was handed on).
	SecondCallsWithoutError uint64
	// SecondCallsWithError: of those, the call returned an error; the gateway went on as without the rule.
	SecondCallsWithError uint64
	// LeftDuringWait: refusals after which the client went away during the wait; the executor was not called again.
	LeftDuringWait uint64
}

// ProvimuxSameAccountRetryStats returns the counts since the process started. Each is read on its own: under load the
// four are not one snapshot.
func ProvimuxSameAccountRetryStats() ProvimuxSameAccountRetryCounts {
	return ProvimuxSameAccountRetryCounts{
		Since:                   provimuxRetrySince,
		SecondCalls:             provimuxSecondCalls.Load(),
		SecondCallsWithoutError: provimuxSecondCallsOK.Load(),
		SecondCallsWithError:    provimuxSecondCallsFailed.Load(),
		LeftDuringWait:          provimuxLeftDuringWait.Load(),
	}
}

// provimuxSameAccountOnce is upstream's executor call of one try, call(ctx, *auth, req, opts), and when the rule
// allows (see the top of this file) a second try on the same account after the wait. auth points at upstream's
// variable and sync is upstream's syncActiveAuth, run before the second try, as upstream reads the account after a
// call. The rule off, or not applying to this try, it is call(ctx, *auth, req, opts) and nothing else.
func provimuxSameAccountOnce[T any](m *Manager, attempt *context.Context, auth **Auth, exec ProviderExecutor, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, routeModel string, sync func(), call func(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (T, error)) (T, error) {
	ctx := m.provimuxDispatch(*attempt, *auth, exec, req.Model)
	*attempt = ctx
	if !m.provimuxRuleApplies(ctx, *auth, opts) {
		return call(ctx, *auth, req, opts)
	}
	selected := *auth
	observed := &provimuxObservation{}
	first, errFirst := call(provimuxObserve(ctx, observed), *auth, req, opts)
	if errFirst == nil {
		return first, nil
	}
	wait, refusal, ok := m.provimuxSecondTryAllowed(ctx, *auth, errFirst, observed)
	if !ok || !provimuxTakeSecondTry(ctx) {
		return first, errFirst
	}
	if result, isStream := any(first).(*cliproxyexecutor.StreamResult); isStream && result != nil {
		discardStreamChunks(result.Chunks)
	}
	entry := logEntryWithRequestID(ctx)
	account := formatAuthIdentity(*auth, provimuxAuthProvider(*auth))
	if errWait := provimuxRetrySleep(ctx, wait); errWait != nil {
		provimuxLeftDuringWait.Add(1)
		entry.Infof("same-account retry: %s on %s; the client left during the wait, the executor was not called again", refusal, account)
		var zero T
		return zero, errFirst
	}
	// The second try is stated by what it does itself: nothing the first try left on the attempt's tracker or in its
	// recorded response headers carries over.
	ctx = cliproxyexecutor.ProvimuxResetUpstreamAttempt(ctx)
	internallogging.SetResponseHeaders(ctx, nil)
	if sync != nil {
		sync()
	}
	if errBind := m.bindRegisteredAttempt(&req, selected, *auth, routeModel); errBind != nil {
		var zero T
		return zero, errBind
	}
	ctx = m.provimuxDispatch(ctx, *auth, exec, req.Model)
	*attempt = ctx
	provimuxSecondCalls.Add(1)
	second, errSecond := call(ctx, *auth, req, opts)
	if errSecond == nil {
		provimuxSecondCallsOK.Add(1)
		entry.Infof("same-account retry: %s on %s; called the executor a second time after %v: it returned without an error", refusal, account, wait.Round(time.Millisecond))
		return second, nil
	}
	provimuxSecondCallsFailed.Add(1)
	entry.Infof("same-account retry: %s on %s; called the executor a second time after %v: it returned an error (%s), going on as without the rule", refusal, account, wait.Round(time.Millisecond), provimuxStatusText(errSecond))
	return second, errSecond
}

// provimuxRuleApplies is what can be known before the first try: the rule is on, the gateway is not in Home mode, the
// account's executor has an entry in the allow-list, the client call still has its second try, the request may be
// sent twice and is not a WebSocket turn.
func (m *Manager) provimuxRuleApplies(ctx context.Context, auth *Auth, opts cliproxyexecutor.Options) bool {
	if m == nil || auth == nil || ctx == nil {
		return false
	}
	if on, _ := m.runtimeConfigSnapshot().ProvimuxSameAccountRetry(); !on || m.HomeEnabled() {
		return false
	}
	if _, listed := provimuxOverloadAllowList[provimuxAuthProvider(auth)]; !listed {
		return false
	}
	if cliproxyexecutor.DownstreamWebsocket(ctx) || cliproxyexecutor.RequiredUpstreamWebsocket(ctx) {
		return false
	}
	return provimuxRepeatable(opts) && provimuxSecondTryAvailable(ctx)
}

// provimuxSecondTryAllowed decides, after a failed first try, whether the vendor refused it as overloaded, and the wait.
func (m *Manager) provimuxSecondTryAllowed(ctx context.Context, auth *Auth, err error, observed *provimuxObservation) (time.Duration, string, bool) {
	if ctx.Err() != nil || cliproxyexecutor.IsUpstreamWebsocketTurnError(err) {
		return 0, "", false
	}
	// A request-scoped-errors rule the owner wrote for this failure decides it, as without the rule.
	if _, matched := matchRequestScopedErrorAction(auth, err, m.requestScopedErrorConfig(ctx)); matched {
		return 0, "", false
	}
	response, ok := observed.refusal()
	if !ok {
		return 0, "", false
	}
	provider := provimuxAuthProvider(auth)
	if !provimuxVendorHost(provider, response.scheme, response.host, response.port) {
		return 0, "", false // the source of the allow-list entry is about the vendor's own API only
	}
	if strings.EqualFold(strings.TrimSpace(response.shouldRetry), "false") {
		return 0, "", false // the vendor says not to retry (x-should-retry: false)
	}
	if !ProvimuxOverloadRefusal(provider, response.status, response.body) {
		return 0, "", false
	}
	wait := provimuxRetryWait + provimuxRetryJitterOf()
	if strings.TrimSpace(response.retryAfter) != "" {
		retryAfter, valid := provimuxParseRetryAfter(response.retryAfter, time.Now())
		if !valid || retryAfter > ProvimuxRetryAfterMax {
			return 0, "", false // the vendor says it will be longer, or says something this cannot read
		}
		if retryAfter > 0 {
			wait = retryAfter
		}
	}
	return wait, "status " + strconv.Itoa(response.status) + " overloaded refusal", true
}

// provimuxRepeatable reports whether the request may be sent twice at all: not a job whose sending creates something
// (an image, a video, speech, a Gemini interaction), nor a client request that offers the image tool at all, however
// tool_choice is spelt. Only overload refusals are ever sent twice now, so this is a second guard.
func provimuxRepeatable(opts cliproxyexecutor.Options) bool {
	switch strings.ToLower(strings.TrimSpace(opts.SourceFormat.String())) {
	case "openai-image", "openai-video", "openai-speech", "interactions":
		return false
	}
	if len(opts.OriginalRequest) > 0 {
		if ojson.GetBytesNoCopy(opts.OriginalRequest, "tool_choice.type").String() == "image_generation" {
			return false
		}
		for _, tool := range ojson.GetBytesNoCopy(opts.OriginalRequest, "tools").Array() {
			if tool.Get("type").String() == "image_generation" {
				return false
			}
		}
	}
	return true
}

// One second try per client call. A client HTTP request carries its gin context ("gin" on the context, set by the
// handlers for the whole request, upstream's own retries of it included); a call through the SDK without one uses the
// call's own request-scoped map that Manager.Execute, ExecuteStream and ExecuteCount put on the context. Without either
// there is no second try.
const provimuxSecondTryKey = "\x00provimux:same-account-retry"

type provimuxKeyStore interface {
	Get(key string) (any, bool)
	Set(key string, value any)
}

var provimuxSecondTryMu sync.Mutex

func provimuxSecondTryAvailable(ctx context.Context) bool {
	return provimuxSecondTry(ctx, false)
}

func provimuxTakeSecondTry(ctx context.Context) bool {
	return provimuxSecondTry(ctx, true)
}

func provimuxSecondTry(ctx context.Context, take bool) bool {
	provimuxSecondTryMu.Lock()
	defer provimuxSecondTryMu.Unlock()
	if store, ok := ctx.Value("gin").(provimuxKeyStore); ok && store != nil {
		if _, used := store.Get(provimuxSecondTryKey); used {
			return false
		}
		if take {
			store.Set(provimuxSecondTryKey, true)
		}
		return true
	}
	if calls := requestRefusedAuthsFromContext(ctx); calls != nil {
		if _, used := calls[provimuxSecondTryKey]; used {
			return false
		}
		if take {
			calls[provimuxSecondTryKey] = struct{}{} // no account has this id: it never excludes one
		}
		return true
	}
	return false
}
