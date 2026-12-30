package executor

import (
	"context"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// ProvimuxResetUpstreamAttempt seals the previous attempt and returns a fresh
// tracker, sent log and dispatch binding for a same-account retry.
func ProvimuxResetUpstreamAttempt(ctx context.Context) context.Context {
	ProvimuxFinishDispatch(ctx, false)
	ctx = WithUpstreamAttemptTracker(ctx)
	ctx = context.WithValue(ctx, provimuxDispatchKey{}, (*provimuxDispatch)(nil))
	return usage.WithExecutionObserver(ctx, nil)
}
