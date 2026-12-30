// Package walkcases holds one executor per pattern the Provimux drift walk must catch, and one it must pass
// (TestProvimuxDriftWalkCatchesEachPattern in sdk/cliproxy). Each executor is a kind of its own whose protocol set is
// {"meta"}; a comment "walk:<name>" marks the line where the walk must report it. It lives under testdata, so only
// that test builds it; it is never part of the gateway.
package walkcases

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// apply is the shape of a function that applies payload rules to a body.
type apply func(cfg *config.Config, body []byte) []byte

// OtherExecutor is another executor: any value of it in a kind's code is a delegation.
type OtherExecutor struct{ cfg *config.Config }

func NewOtherExecutor(cfg *config.Config) *OtherExecutor { return &OtherExecutor{cfg: cfg} }

func (e *OtherExecutor) Run(body []byte) []byte {
	return helps.ApplyPayloadConfigWithRoot(e.cfg, "provimux-test", "gemini", "", body, nil, "provimux-test", "")
}

// policy is a helper that applies the rules with a protocol outside the set.
type policy struct{}

func (policy) apply(cfg *config.Config, body []byte) []byte {
	return helps.ApplyPayloadConfigWithRoot(cfg, "provimux-test", "gemini", "", body, nil, "provimux-test", "") // walk:helper
}

// A direct call with a protocol outside the set.
type DirectOutsideExecutor struct{ cfg *config.Config }

func (e *DirectOutsideExecutor) Run(body []byte) []byte {
	return helps.ApplyPayloadConfigWithRoot(e.cfg, "provimux-test", "gemini", "", body, nil, "provimux-test", "") // walk:direct
}

// A call whose protocol the source does not tell.
type UnreadableExecutor struct{ cfg *config.Config }

func (e *UnreadableExecutor) Run(body []byte, protocol string) []byte {
	return helps.ApplyPayloadConfigWithRoot(e.cfg, "provimux-test", protocol, "", body, nil, "provimux-test", "") // walk:unreadable
}

// A helper method.
type HelperMethodExecutor struct{ cfg *config.Config }

func (e *HelperMethodExecutor) Run(body []byte) []byte { return policy{}.apply(e.cfg, body) }

// The same helper, behind a condition.
type ConditionalHelperExecutor struct {
	cfg      *config.Config
	fallback bool
}

func (e *ConditionalHelperExecutor) Run(body []byte) []byte {
	if e.fallback {
		return policy{}.apply(e.cfg, body)
	}
	return body
}

// A helper that delegates to another executor.
type fallback struct{}

func (fallback) run(cfg *config.Config, body []byte) []byte {
	return NewOtherExecutor(cfg).Run(body) // walk:delegate
}

type DelegatingHelperExecutor struct{ cfg *config.Config }

func (e *DelegatingHelperExecutor) Run(body []byte) []byte { return fallback{}.run(e.cfg, body) }

// A direct construction of another executor.
type ConstructingExecutor struct{ cfg *config.Config }

func (e *ConstructingExecutor) Run(body []byte) []byte {
	_ = NewOtherExecutor(e.cfg) // walk:construct
	return body
}

// A function taken from a package-level slice in a range loop (the review's third mutation).
var policies = []apply{policy{}.apply}

type RangeSliceExecutor struct{ cfg *config.Config }

func (e *RangeSliceExecutor) Run(body []byte) []byte {
	for _, each := range policies {
		body = each(e.cfg, body) // walk:range
	}
	return body
}

// A function from a map.
var policyByName = map[string]apply{"gemini": policy{}.apply}

type MapExecutor struct{ cfg *config.Config }

func (e *MapExecutor) Run(body []byte) []byte {
	return policyByName["gemini"](e.cfg, body) // walk:map
}

// A function from a struct field.
type FieldExecutor struct {
	cfg   *config.Config
	apply apply
}

func NewFieldExecutor(cfg *config.Config) *FieldExecutor {
	return &FieldExecutor{cfg: cfg, apply: policy{}.apply}
}

func (e *FieldExecutor) Run(body []byte) []byte {
	return e.apply(e.cfg, body) // walk:field
}

// A function returned by a call.
func pick() apply { return policy{}.apply }

type ReturnedExecutor struct{ cfg *config.Config }

func (e *ReturnedExecutor) Run(body []byte) []byte {
	return pick()(e.cfg, body) // walk:returned
}

// A function passed as a parameter.
func applyWith(fn apply, cfg *config.Config, body []byte) []byte {
	return fn(cfg, body) // walk:parameter
}

type ParameterExecutor struct{ cfg *config.Config }

func (e *ParameterExecutor) Run(body []byte) []byte { return applyWith(policy{}.apply, e.cfg, body) }

// Must pass: a plain call inside the set, and a function value with plain evidence of where it comes from.
type PlainExecutor struct{ cfg *config.Config }

func (e *PlainExecutor) Run(body []byte) []byte {
	local := func(b []byte) []byte {
		return helps.ApplyPayloadConfigWithRoot(e.cfg, "provimux-test", "meta", "", b, nil, "provimux-test", "")
	}
	return local(helps.ApplyPayloadConfigWithRoot(e.cfg, "provimux-test", "meta", "", body, nil, "provimux-test", ""))
}
