package usage

import "context"

type executionObserverKey struct{}

// WithExecutionObserver attaches a synchronous observer to this execution only.
func WithExecutionObserver(ctx context.Context, observe func(context.Context, Record)) context.Context {
	return context.WithValue(ctx, executionObserverKey{}, observe)
}

// HasExecutionObserver reports whether the record took the synchronous handoff.
func HasExecutionObserver(ctx context.Context) bool {
	return executionObserver(ctx) != nil
}

func executionObserver(ctx context.Context) func(context.Context, Record) {
	if ctx == nil {
		return nil
	}
	observe, _ := ctx.Value(executionObserverKey{}).(func(context.Context, Record))
	return observe
}
