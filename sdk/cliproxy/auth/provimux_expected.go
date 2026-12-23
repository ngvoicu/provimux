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
// that selects a published value, and for an account whether a payload rule can choose OpenRouter's route.
// sdk/cliproxy sets them while the program initialises.
type provimuxExpectedHooks struct {
	expected func(m *Manager, auth *Auth, model string) string
	adds     func(m *Manager, auth *Auth, model string) map[string]string
	reroutes func(m *Manager, auth *Auth) bool
}

var provimuxExpected atomic.Pointer[provimuxExpectedHooks]

// SetProvimuxExpected sets the three functions. The first call holds.
func SetProvimuxExpected(expected func(m *Manager, auth *Auth, model string) string, adds func(m *Manager, auth *Auth, model string) map[string]string, reroutes func(m *Manager, auth *Auth) bool) {
	if expected == nil || adds == nil || reroutes == nil {
		return
	}
	provimuxExpected.CompareAndSwap(nil, &provimuxExpectedHooks{expected: expected, adds: adds, reroutes: reroutes})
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
// request auth answers). Written as {} and null. The statement is the same on every model of auth.
func (m *Manager) ProvimuxAdds(auth *Auth, model string) map[string]string {
	hooks := provimuxExpected.Load()
	if hooks == nil || auth == nil {
		return map[string]string{}
	}
	return hooks.adds(m, auth, model)
}

// provimuxReroutes reports whether a payload rule of the configuration can write one of OpenRouter's routing fields
// (keeperpin.OpenRouterRouting) on a request auth answers.
func (m *Manager) provimuxReroutes(auth *Auth) bool {
	hooks := provimuxExpected.Load()
	return hooks != nil && hooks.reroutes(m, auth)
}

// ProvimuxServingExecutor returns the executor in place for auth, looked up as the conductor picks it; nil where none
// is, or where an executor not the gateway's own ever took part for its provider.
func (m *Manager) ProvimuxServingExecutor(auth *Auth) ProviderExecutor {
	if m == nil || auth == nil {
		return nil
	}
	exec := m.provimuxServingExecutor(auth)
	if exec != nil && m.provimuxForeignTookPart(auth, exec) {
		return nil
	}
	return exec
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
	return hooks.entry(provimuxCatalogFromAttempt(ctx), auth, sent)
}
