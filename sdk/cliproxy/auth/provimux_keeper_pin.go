package auth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	executor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

// KeeperResult is one prepared native execution. Finish records confirmed
// delivery and touches only the exact live row reserved by this request.
type KeeperResult struct {
	Response  executor.Response
	Stream    *executor.StreamResult
	Statement logging.AuthStatement
	Winner    *KeeperWinner
	Billing   *string // the billing_mode the answer's own headers state, nil when they state none
	Finish    func()
}

// keeperBillingChanged reports whether the account now bills differently than it
// did for the row's answer: a credits flip already observed on another answer.
// Unknown on either side is no evidence of a change.
func (m *Manager) keeperBillingChanged(row *keeperRow, latest *Auth, model string) bool {
	if row.billing == "" {
		return false
	}
	now := m.provimuxBillingLatest(latest, provimuxBillingName(latest.ID, model))
	return now != "" && now != row.billing
}

// keeperAnswerBilling reads the billing_mode a keeper answer's headers state and
// records it as the account's latest. A flip that happened upstream during idle
// shows first here, and the next keeper send compares against it. The headers
// arrive with the answer's status, so a refresh capped at max_tokens counts too.
func (m *Manager) keeperAnswerBilling(auth *Auth, headers http.Header, model string) *string {
	hooks := m.provimuxUsage.Load()
	if hooks == nil || hooks.BillingMode == nil || auth == nil {
		return nil
	}
	mode, known := hooks.BillingMode(auth, headers.Get("Anthropic-Ratelimit-Unified-Status"), headers.Get("Anthropic-Ratelimit-Unified-Overage-Status"))
	if !known || !validProvimuxBillingMode(mode) {
		return nil
	}
	m.recordProvimuxBillingMode(provimuxBillingGeneration(auth), provimuxBillingName(auth.ID, model), mode)
	return &mode
}

// keeperCandidate reads the current authority and selector view under
// Manager.mu: credential id, still of provider, and that provider's executor.
func (m *Manager) keeperCandidate(ctx context.Context, protocol keeperProtocol, provider string, authority keeperAuthority, id, model string, opts executor.Options) (*Auth, ProviderExecutor, bool) {
	if !logging.ProvimuxAnsweredBy() || m.keeperAuthorityLocked() != authority || m.HomeEnabled() {
		return nil, nil, false
	}
	a := m.auths[id]
	exec, found := m.executorLocked(provider)
	hooks := provimuxAnswerEntry.Load()
	if !found || hooks == nil || hooks.kind(exec) != keeperKind(provider) || !keeperPinnable(hooks, protocol, provider, a) ||
		m.provimuxForeignTookPart(a, exec) || isAuthDisabled(a) ||
		!authSelectionEligibilityForRequest(ctx, opts).allows(a, model) || authWeight(a) <= 0 ||
		slices.Contains(homeExcludedAuthIDsFromMetadata(opts.Metadata), id) ||
		!m.authSupportsRouteModel(registry.GetGlobalRegistry(), a, model) {
		return nil, nil, false
	}
	_, available, err := m.availableAuthsForSelector(ctx, m.selector, []*Auth{a}, provider, model, time.Now(), false, opts.Headers)
	if err != nil || len(available) != 1 || hasLiveQuotaCooldown(a, m.selectionModelKeyForAuth(a, model), time.Now()) {
		return nil, nil, false
	}
	return a, exec, true
}

func keeperCredentialMatches(a *Auth, row *keeperRow) bool {
	return a != nil && a.ID == row.winner.AuthID && a.RegistrationEpoch == row.winner.Epoch &&
		a.ProvimuxAccountMarker() == row.winner.Marker &&
		(!strings.HasPrefix(row.winner.Marker, "s.") || a.CredentialVersion == row.winner.Version)
}

func keeperQuoteMatches(protocol keeperProtocol, row *keeperRow, quote keeperpin.Quote, terms keeperpin.Terms) bool {
	if row.winner.Marker != quote.Marker || row.winner.Entry != quote.Entry {
		return false
	}
	ordinary := row.terms
	if ordinary.Retention != terms.Retention || ordinary.Tier != terms.Tier || ordinary.Scope != terms.Scope || ordinary.Key != terms.Key {
		return false
	}
	if quote.Cache == "" && protocol.defaultRetention != "" {
		return terms.Retention == protocol.defaultRetention && !terms.Explicit && !ordinary.Explicit
	}
	return terms.Retention == quote.Cache
}

// keeperOwnersMatch resolves each continuation source separately before
// introducing any pin and verifies none points to a different credential.
func (m *Manager) keeperOwnersMatch(ctx context.Context, providers []string, original executor.Request, opts executor.Options, originalPin, previous, authID string) bool {
	lookup := opts
	lookup.Metadata = cloneRequestMetadata(opts.Metadata)
	delete(lookup.Metadata, executor.PinnedAuthMetadataKey)
	unverified := false
	generic, errGeneric := m.withContinuationAuthUsing(ctx, providers, original, lookup, func(provider string) (ProviderExecutor, bool) {
		native, ok := m.Executor(provider)
		switch native.(type) {
		case interface {
			ContinuationAuth(context.Context, executor.Request, executor.Options) (string, error)
		}, interface {
			ContinuationAuth(executor.Request, executor.Options) string
		}:
			hooks := provimuxAnswerEntry.Load()
			if hooks == nil || !hooks.own(native) {
				unverified = true
				return nil, false
			}
		}
		return native, ok
	})
	thread, found, errThread := withClaudeThreadAuth(ctx, providers, original, lookup)
	for _, owner := range []string{originalPin, pinnedAuthIDFromMetadata(generic.Metadata), pinnedAuthIDFromMetadata(thread.Metadata)} {
		if owner != "" && owner != authID {
			return false
		}
	}
	if unverified || errGeneric != nil || errThread != nil || (previous != "" && !found) {
		return false
	}
	_, continuation, errContinuation := m.withAntigravityContinuationAuth(ctx, providers, original, thread)
	owner := pinnedAuthIDFromMetadata(continuation.Metadata)
	return errContinuation == nil && (owner == "" || owner == authID)
}

// ExecuteKeeper has no selector, router, plugin, Home or retry branch. The
// native executor of the turn's protocol prepares the real request and commits
// admission only at the private transport boundary.
func (m *Manager) ExecuteKeeper(ctx context.Context, turn *KeeperTurn, providers []string, req executor.Request, opts executor.Options, quote keeperpin.Quote, released func()) (out KeeperResult, err error) {
	if m == nil || turn == nil || turn.key.Identity.Session == "" || m.HomeEnabled() {
		return out, keeperpin.ErrRefused
	}
	protocol := keeperProtocols[turn.key.Protocol]
	row := m.keeperAnswers.liveRow(turn, m.runtimeConfigSnapshot, func(row *keeperRow) bool {
		return keeperQuoteMatches(protocol, row, quote, row.terms)
	})
	if row == nil {
		return out, keeperpin.ErrRefused
	}
	// The pin goes to the provider that answered, while the route still has it.
	provider := row.winner.Provider
	if !slices.Contains(m.normalizeProviders(providers), provider) {
		return out, keeperpin.ErrRefused
	}

	original := req
	previous, followable := protocol.previous(original.Payload)
	if !followable {
		return out, keeperpin.ErrRefused
	}
	originalPin := pinnedAuthIDFromMetadata(opts.Metadata)
	if !m.keeperOwnersMatch(ctx, providers, original, opts, originalPin, previous, row.winner.AuthID) {
		return out, keeperpin.ErrRefused
	}
	routeModel := req.Model
	m.mu.RLock()
	current, native, ok := m.keeperCandidate(ctx, protocol, provider, turn.authority, row.winner.AuthID, routeModel, opts)
	if ok {
		current = current.Clone()
	}
	m.mu.RUnlock()
	if !ok || !keeperCredentialMatches(current, row) {
		return out, keeperpin.ErrRefused
	}
	// A compat quote must also match the one unambiguous entry the model
	// list could have named before the answer, with known cache additions.
	if keeperKind(provider) == "openai-compatibility" && (quote.Entry != "moonshotai/"+row.winner.Model ||
		m.ProvimuxExpectedEntry(current, routeModel) != quote.Entry || m.ProvimuxAdds(current, routeModel) == nil) {
		return out, keeperpin.ErrRefused
	}
	execCtx := m.WithAuthTransport(ctx, current)
	execCtx = contextWithRequestedModelAlias(execCtx, opts, routeModel)
	prepared, errPrepare := m.prepareRequestAuthAtVersion(execCtx, native, current, current.RegistrationEpoch, current.CredentialVersion)
	if errPrepare != nil || !keeperCredentialMatches(prepared, row) {
		return out, keeperpin.ErrRefused
	}
	models, pooled, alias, routing := m.executionModelCandidatesWithAliasAt(prepared, routeModel, false)
	if pooled || len(models) != 1 || len(m.filterExecutionModelsForRequest(execCtx, prepared, routeModel, models, false, opts.Headers)) != 1 {
		return out, keeperpin.ErrRefused
	}
	model := models[0]
	req.Model = model
	req = attachResolvedExecutionModelInfo(routing, req, prepared, routeModel, model, false)
	opts.Metadata = ensureCanonicalSessionMetadata(opts.Metadata, opts.Headers, opts.OriginalRequest)
	opts.Metadata[executor.PinnedAuthMetadataKey] = prepared.ID
	publishSelectedAuthMetadata(opts.Metadata, prepared)
	resultModel := m.stateModelForExecution(prepared, routeModel, model, false)
	attempt := &keeperpin.Attempt{}
	execCtx = keeperpin.WithAttempt(execCtx, attempt)
	execCtx = m.newUpstreamAttemptContext(execCtx)
	execCtx = context.WithValue(execCtx, keeperAttemptAuthorityKey{}, turn.authority)
	execCtx = withUpstreamAttemptProvider(syncMetadataSessionToContext(execCtx, opts.Metadata), provider)

	var admitted bool
	var sequence uint64
	attempt.Admit = func(wire *keeperpin.Wire) bool {
		if admitted || wire.Previous != previous || wire.Model != row.winner.Model || wire.Signer != row.signer || wire.Workspace != row.workspace ||
			!keeperQuoteMatches(protocol, row, quote, wire.Terms) || !m.keeperOwnersMatch(ctx, providers, original, opts, originalPin, previous, row.winner.AuthID) {
			return false
		}
		entry := provimuxAnswerEntry.Load().entry(m.ProvimuxCatalog(), prepared, executor.ProvimuxSentRequest{
			Scheme: "https", Host: wire.Host, Signer: wire.Signer, Model: wire.Model,
		})
		if entry != quote.Entry {
			return false
		}
		m.configCooldownMu.Lock()
		defer m.configCooldownMu.Unlock()
		m.mu.RLock()
		defer m.mu.RUnlock()
		latest, _, eligible := m.keeperCandidate(execCtx, protocol, provider, turn.authority, prepared.ID, routeModel, opts)
		if !eligible || !keeperCredentialMatches(latest, row) || latest.CredentialVersion != prepared.CredentialVersion ||
			latest.Generation != prepared.Generation || m.keeperBillingChanged(row, latest, turn.key.Model) {
			return false
		}
		nowModels, nowPooled, _, nowRouting := m.executionModelCandidatesWithAliasAt(latest, routeModel, false)
		if nowPooled || !slices.Equal(nowModels, models) || nowRouting != routing ||
			len(m.filterExecutionModelsForRequest(execCtx, latest, routeModel, models, false, opts.Headers)) != 1 {
			return false
		}
		return session.ProvimuxWithClaudeThreadOwner(turn.key.Caller, previous, prepared.ID, func() bool {
			return m.keeperAnswers.admitRow(turn, row, m.runtimeConfigSnapshot, execCtx, func() {
				admitted = true
				sequence = m.nextExecutionSeq()
			})
		})
	}
	attempt.Released = released
	execCtx = m.provimuxDispatch(execCtx, prepared, native, req.Model)

	if opts.Stream {
		out.Stream, err = native.ExecuteStream(execCtx, prepared, req, opts)
	} else {
		out.Response, err = native.Execute(execCtx, prepared, req, opts)
	}
	if !admitted {
		executor.ProvimuxFinishDispatch(execCtx, false)
		return KeeperResult{}, keeperpin.ErrRefused
	}
	if err != nil || !opts.Stream {
		executor.ProvimuxFinishDispatch(execCtx, err == nil && execCtx.Err() == nil && !out.Response.Incomplete)
		err = markUpstreamExecutionAttemptFromContext(execCtx, err)
		if execCtx.Err() != nil {
			m.recordCanceledUpstreamCooldown(execCtx, prepared, provider, resultModel, routeModel, opts, err, false, sequence)
			return KeeperResult{}, execCtx.Err()
		}
		result := Result{
			AuthID:            prepared.ID,
			Provider:          provider,
			Model:             resultModel,
			RouteModel:        routeModel,
			Options:           opts,
			AccessToken:       authAccessTokenForRequest(execCtx, prepared, opts.Headers),
			RefreshToken:      authRefreshToken(prepared),
			CredentialVersion: prepared.CredentialVersion,
			RegistrationEpoch: prepared.RegistrationEpoch,
			ExecutionSeq:      sequence,
			Success:           err == nil,
			CompletedResponse: err == nil && !out.Response.Incomplete && isCompletedExecutionPayload(out.Response.Payload),
		}
		if err != nil {
			result.Error = resultErrorFromError(err)
			result.RetryAfter = retryAfterFromError(err)
			result.CredentialScope = isCredentialScopedError(err)
			action, matched := matchRequestScopedErrorAction(prepared, err, m.requestScopedErrorConfig(execCtx))
			applyRequestScopedActionToResult(err, action, matched, &result)
		}
		m.MarkResult(execCtx, result)
		if err != nil {
			if errors.Is(err, keeperpin.ErrRefused) {
				return KeeperResult{}, &Error{Code: "invalid_upstream_response", Message: "keeper execution failed after admission"}
			}
			return KeeperResult{}, annotateTrustedRetryAfterByHint(err)
		}
	}
	if protocol.statesBilling {
		headers := out.Response.Headers
		if opts.Stream && out.Stream != nil {
			headers = out.Stream.Headers
		}
		out.Billing = m.keeperAnswerBilling(prepared, headers, turn.key.Model)
	}
	if opts.Stream {
		if out.Stream == nil || out.Stream.Chunks == nil {
			executor.ProvimuxFinishDispatch(execCtx, false)
			return KeeperResult{}, &Error{Code: "invalid_upstream_stream", Message: "missing keeper stream"}
		}
		out.Stream = m.wrapStreamResultWithCancel(execCtx, prepared, provider, resultModel, routeModel, out.Stream.Headers, nil, out.Stream.Chunks, alias, false, opts, sequence, nil, execCtx)
	} else {
		rewriteForceMappedResponse(&out.Response, alias)
		// An incomplete JSON answer settles unconfirmed, so it has no receipt.
		// That includes a Codex refresh capped by max_output_tokens: only a
		// streamed one can end capped and succeed. The Gemini executor reports
		// a capped answer complete, so its JSON refresh can succeed too.
		if out.Response.Incomplete {
			return KeeperResult{}, &Error{Code: "incomplete_upstream_response", Message: "incomplete keeper response"}
		}
	}
	opts.Metadata[executor.AnsweredAuthCallbackMetadataKey] = func(string, string, string) {}
	opts.Metadata[ProvimuxAnswerCallbackMetadataKey] = func(s logging.AuthStatement) { out.Statement = s }
	publishAnsweredAuthMetadata(execCtx, opts.Metadata, prepared)
	out.Winner = keeperWinner(execCtx, prepared, out.Statement)
	if out.Winner != nil && (out.Winner.Marker != quote.Marker || out.Winner.Entry != quote.Entry || out.Winner.Model != row.winner.Model) {
		out.Winner = nil
	}
	out.Finish = func() { turn.touch(row) }
	return out, nil
}
