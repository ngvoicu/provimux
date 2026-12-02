package auth

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
)

// Provimux: the entry the gateway expects for a model on an account, before any answer (decision D2 of providers.dev's
// "Clients read providers.dev as is"; prices-and-cache.md 5, contract 2). It is stated only where the gateway's own
// routing leaves no doubt; an answer still names its own entry, from what was sent (answered-by.md 4), and that is
// what counts once there is one.

// ProvimuxSoleUpstream returns the one model id the gateway sends for routeModel on auth, and the closed-list kind of
// the built-in executor that sends it, where nothing in the gateway's own routing leaves a choice: the gateway is the
// one Provimux's main started, with answers named (models.answered-by), no plugin made or changed the credential or
// put an executor in place for its provider, and the name resolves to exactly one upstream model (no pool, no model
// mapping forced by Home). ok is false otherwise. What the executor then does with the host is the caller's to judge.
func (m *Manager) ProvimuxSoleUpstream(auth *Auth, routeModel string) (model, kind string, ok bool) {
	routeModel = strings.TrimSpace(routeModel)
	if m == nil || auth == nil || routeModel == "" || !origin.ShippedGateway() || !logging.ProvimuxAnsweredBy() {
		return "", "", false
	}
	hooks := provimuxAnswerEntry.Load()
	if hooks == nil || !hooks.vouch(auth) {
		return "", "", false
	}
	exec := m.provimuxServingExecutor(auth)
	if exec == nil || m.provimuxForeignTookPart(auth, exec) {
		return "", "", false
	}
	if kind = hooks.kind(exec); kind == "" {
		return "", "", false
	}
	// A read of the list: the pool's rotation is not moved.
	candidates, pooled, alias, _ := m.executionModelCandidatesWithAliasAt(auth, routeModel, false)
	if pooled || len(candidates) != 1 || alias.ForceMapping || strings.TrimSpace(candidates[0]) == "" {
		return "", "", false
	}
	return candidates[0], kind, true
}

// provimuxExpectedHooks state, for a model on an account, the entry the gateway expects and what it adds to a request
// that selects a published value. sdk/cliproxy sets them while the program initialises.
type provimuxExpectedHooks struct {
	expected func(m *Manager, auth *Auth, model string) string
	adds     func(m *Manager, auth *Auth, model string) map[string]string
}

var provimuxExpected atomic.Pointer[provimuxExpectedHooks]

// SetProvimuxExpected sets the two functions. The first call holds.
func SetProvimuxExpected(expected func(m *Manager, auth *Auth, model string) string, adds func(m *Manager, auth *Auth, model string) map[string]string) {
	if expected == nil || adds == nil {
		return
	}
	provimuxExpected.CompareAndSwap(nil, &provimuxExpectedHooks{expected: expected, adds: adds})
}

// ProvimuxExpectedEntry is the entry the gateway expects for model on auth, or "" where its routing leaves any doubt.
func (m *Manager) ProvimuxExpectedEntry(auth *Auth, model string) string {
	hooks := provimuxExpected.Load()
	if hooks == nil || m == nil || auth == nil {
		return ""
	}
	return hooks.expected(m, auth, model)
}

// ProvimuxAdds is what the gateway adds to a request for model on auth that selects a published value, by the
// providers.dev control it selects (today "cache.retention": "1h" on a Claude login): empty where it adds nothing, nil
// where that is unknown (a payload rule of the configuration that can reach the request's cache fields can apply to a
// request for model that auth answers). Written as {} and null.
func (m *Manager) ProvimuxAdds(auth *Auth, model string) map[string]string {
	hooks := provimuxExpected.Load()
	if hooks == nil || auth == nil {
		return map[string]string{}
	}
	return hooks.adds(m, auth, model)
}

// ProvimuxPayloadRoute returns what a request for routeModel on auth can present to the executors' payload rules as
// its model, before any request: the name asked, that name without the account's prefix, the alias it resolves from,
// and every upstream model the conductor can send it as (each model of a pool; Home's model; a published route's
// source), read the way the conductor resolves them, the pool's rotation not moved. exec is the executor in place for
// auth, looked up as the conductor picks it; nil where none is, or where an executor not the gateway's own ever took
// part for its provider.
func (m *Manager) ProvimuxPayloadRoute(auth *Auth, routeModel string) (names []string, exec ProviderExecutor) {
	routeModel = strings.TrimSpace(routeModel)
	if auth == nil || routeModel == "" {
		return nil, nil
	}
	names = append(names, routeModel, rewriteModelForAuth(routeModel, auth))
	if m == nil {
		return names, nil
	}
	candidates, _, alias, _ := m.executionModelCandidatesWithAliasAt(auth, routeModel, false)
	names = append(names, alias.OriginalAlias, alias.UpstreamModel)
	names = append(names, candidates...)
	if exec = m.provimuxServingExecutor(auth); exec != nil && m.provimuxForeignTookPart(auth, exec) {
		exec = nil
	}
	return names, exec
}

// ProvimuxEntryOfAttempt is the entry an answer of auth names when the attempt ctx belongs to sent it (answered-by.md
// 4: the same rules and the same map), or "" where it names none. Savings reads it on the attempt's usage record, so
// each row stands under the entry of the answers it counts.
func ProvimuxEntryOfAttempt(ctx context.Context, auth *Auth) string {
	if ctx == nil || auth == nil {
		return ""
	}
	sent, ok := provimuxSentByBuiltin(ctx, auth)
	if !ok {
		return ""
	}
	hooks := provimuxAnswerEntry.Load()
	if hooks == nil {
		return ""
	}
	return hooks.entry(auth, sent)
}
